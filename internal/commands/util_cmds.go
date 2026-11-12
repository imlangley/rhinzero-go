// util_cmds.go — simple utility command family ported from v1 tools.js/
// maker.js/others.js: .ssweb screenshot, .tourl/.tmpfile uploaders,
// .emojimix, .tts (gTTS), .lyrics, .getviewonce. Every HTTP-dependent handler
// keeps a func field for the fetcher so tests fake them 100% offline.
package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// httpTimeout caps every provider call (v1 fetchGuards defaults).
const httpTimeout = 30 * time.Second

// utilDeps is the per-handler fetch seam: tests override the func fields,
// production uses the default HTTP implementations.
type utilDeps struct {
	// fetchGet GETs a URL and returns the body (bounded).
	fetchGet func(ctx context.Context, url string, maxBytes int64, acceptRe *regexp.Regexp) ([]byte, error)
	// fetchPostForm POSTs a multipart form and returns the body.
	fetchPostForm func(ctx context.Context, url string, form *formBody) ([]byte, error)
}

// formBody is the transport-agnostic multipart payload (tests build it
// without net/http).
type formBody struct {
	Fields []formField
}

type formField struct {
	Name     string
	FileName string
	MimeType string
	Data     []byte
}

func newUtilDeps() *utilDeps {
	return &utilDeps{fetchGet: httpGetBounded, fetchPostForm: httpPostForm}
}

// httpGetBounded GETs url with a content-type filter + size bound
// (v1 fetchPublicBoundedBuffer).
func httpGetBounded(ctx context.Context, rawURL string, maxBytes int64, acceptRe *regexp.Regexp) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if acceptRe != nil && !acceptRe.MatchString(resp.Header.Get("Content-Type")) {
		return nil, fmt.Errorf("unexpected content-type %q", resp.Header.Get("Content-Type"))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	return data, nil
}

// httpPostForm POSTs the multipart form and returns the body (v1
// fetchWithTimeout uploaders).
func httpPostForm(ctx context.Context, rawURL string, form *formBody) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	for _, f := range form.Fields {
		if f.FileName == "" {
			if err := writer.WriteField(f.Name, string(f.Data)); err != nil {
				return nil, fmt.Errorf("form field %s: %w", f.Name, err)
			}
			continue
		}
		part, err := writer.CreateFormFile(f.Name, f.FileName)
		if err != nil {
			return nil, fmt.Errorf("form file %s: %w", f.Name, err)
		}
		if _, err := part.Write(f.Data); err != nil {
			return nil, fmt.Errorf("form file %s write: %w", f.Name, err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("form close: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, body)
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

// utilRegistry is the shared util command provider.
type utilRegistry struct {
	deps *Deps
	ud   *utilDeps
}

func registerUtilCommands(reg *dispatch.Registry, deps *Deps) error {
	u := &utilRegistry{deps: deps, ud: newUtilDeps()}
	specs := []dispatch.RouteSpec{
		{Name: "ssweb", Aliases: []string{"ss"}, Category: "download",
			Description: "Screenshot halaman web", Handler: u.ssCmd()},
		{Name: "tourl", Aliases: []string{"termaicdn"}, Category: "utility",
			Description: "Upload media jadi link (Termai CDN)", Handler: u.uploadCmd("termaicdn")},
		{Name: "catbox", Category: "utility",
			Description: "Upload media ke catbox", Handler: u.uploadCmd("catbox")},
		{Name: "tmpfile", Aliases: []string{"tmpfiles"}, Category: "utility",
			Description: "Upload media ke temporary link", Handler: u.uploadCmd("tmpfiles")},
		{Name: "emojimix", Aliases: []string{"mix"}, Category: "media",
			Description: "Gabungin dua emoji jadi sticker", Handler: u.emojiMixCmd()},
		{Name: "gtts", Aliases: []string{"tts"}, Category: "utility",
			Description: "Teks jadi suara (Google TTS)", Handler: u.ttsCmd()},
		{Name: "lyrics", Aliases: []string{"lirik", "liriksearch"}, Category: "utility",
			Description: "Cari lirik lagu", Handler: u.lyricsCmd()},
		{Name: "getviewonce", Aliases: []string{"rvo", "rvome"}, Category: "utility",
			Description: "Buka foto/video sekali lihat", Handler: u.viewOnceCmd()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// xterm resolves the XTerm/Termai API base URL + key (v1 xtermApi.js: env
// first, then config.json api.xterm, then the default URL).
func (u *utilRegistry) xterm() (baseURL, key string, ok bool) {
	baseURL, key = "https://api.termai.cc", ""
	if u.deps.Env != nil && u.deps.Env.XTermAPIKey != "" {
		key = u.deps.Env.XTermAPIKey
	}
	if key == "" && u.deps.Config != nil {
		if snap := u.deps.Config.Snapshot(); snap != nil {
			key = strings.TrimSpace(snap.API.Xterm.Key)
			if x := strings.TrimSpace(snap.API.Xterm.URL); x != "" {
				baseURL = strings.TrimRight(x, "/")
			}
		}
	}
	return baseURL, key, key != ""
}

// ── .ss / .ssweb — webpage screenshot (v1 tools.js:516). ───────────────────

func (u *utilRegistry) ssCmd() dispatch.HandlerFunc {
	const usage = "rhin bakal ambil screenshot dari link yang kamu kirim\n\ncara pake:\n• .ssweb https://contoh.com\n• .ss https://contoh.com"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		target := ""
		if len(env.Args) > 0 {
			target = strings.TrimSpace(env.Args[0])
		}
		if target == "" && len(env.URLs) > 0 {
			target = env.URLs[0]
		}
		if target == "" {
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
		if parsed, err := url.Parse(target); err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "link-nya ga valid atau ga aman buat di-screenshot")
		}
		if u.deps.Media == nil {
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "adapter media belum siap — butuh koneksi WA aktif 🤖")
		}
		// v1: https://image.thum.io/get/width/1900/crop/1000/fullpage/<url>
		screenshotURL := "https://image.thum.io/get/width/1900/crop/1000/fullpage/" + target
		data, err := u.ud.fetchGet(ctx, screenshotURL, 8<<20, regexp.MustCompile(`(?i)^image/`))
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("ssweb: %w", err)
		}
		if err := u.deps.Media.SendImage(ctx, env.ChatJID, env.MessageID, "Result ✅", data); err != nil {
			return fmt.Errorf("ssweb send: %w", err)
		}
		return nil
	}
}

// ── uploaders: .tourl (Termai CDN), .catbox, .tmpfile/.tmpfiles ─────────────

func (u *utilRegistry) uploadCmd(provider string) dispatch.HandlerFunc {
	usages := map[string]string{
		"termaicdn": "rhin bakal ubah media kamu jadi link\n\ncara pake:\n• .tourl (reply media)\n\nalternatif: .termaicdn",
		"catbox":    "rhin bakal upload media kamu ke catbox\n\ncara pake:\n• .catbox (reply media)",
		"tmpfiles":  "rhin bakal upload file kamu ke temporary link\n\ncara pake:\n• .tmpfiles (reply media)\n\nalternatif: .tmpfile",
	}
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		hasMedia := env.Media.Kind != ingest.MediaNone || (env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone)
		if !hasMedia || u.deps.DownloadMedia == nil {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usages[provider])
		}
		data, mimeType, err := u.deps.DownloadMedia(ctx, env)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("%s media download: %w", provider, err)
		}
		if len(data) == 0 {
			cc.MarkMediaFailed()
			return fmt.Errorf("%s: empty media", provider)
		}
		link, err := u.upload(provider, data, mimeType)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("%s upload: %w", provider, err)
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, link)
	}
}

// upload drives one provider (v1 toolkit/uploaders/*.js).
func (u *utilRegistry) upload(provider string, data []byte, mimeType string) (string, error) {
	ext := "bin"
	if exts, err := mime.ExtensionsByType(mimeType); err == nil && len(exts) > 0 {
		ext = strings.TrimPrefix(exts[0], ".")
	}
	switch provider {
	case "catbox":
		// v1: POST https://catbox.moe/user/api.php, fields fileToUpload +
		// reqtype=fileupload; response is the plain URL.
		form := &formBody{Fields: []formField{
			{Name: "fileToUpload", FileName: fmt.Sprintf("%d.%s", time.Now().UnixMilli(), ext), MimeType: mimeType, Data: data},
			{Name: "reqtype", FileName: "", MimeType: "", Data: []byte("fileupload")},
		}}
		out, err := u.ud.fetchPostForm(context.Background(), "https://catbox.moe/user/api.php", form)
		if err != nil {
			return "", err
		}
		link := strings.TrimSpace(string(out))
		if link == "" || link == "failed" {
			return "", fmt.Errorf("catbox returned no url")
		}
		return link, nil
	case "tmpfiles":
		// v1: POST https://tmpfiles.org/api/v1/upload, field file; the
		// response JSON data.url gets s.org/ → s.org/dl/.
		form := &formBody{Fields: []formField{
			{Name: "file", FileName: fmt.Sprintf("%d.%s", time.Now().UnixMilli(), ext), MimeType: mimeType, Data: data},
		}}
		out, err := u.ud.fetchPostForm(context.Background(), "https://tmpfiles.org/api/v1/upload", form)
		if err != nil {
			return "", err
		}
		var payload struct {
			Data struct {
				URL string `json:"url"`
			} `json:"data"`
		}
		if err := json.Unmarshal(out, &payload); err != nil {
			return "", fmt.Errorf("tmpfiles response: %w", err)
		}
		if payload.Data.URL == "" {
			return "", fmt.Errorf("tmpfiles returned no url")
		}
		return strings.Replace(payload.Data.URL, "s.org/", "s.org/dl/", 1), nil
	default: // termaicdn
		// v1: POST https://c.termai.cc/api/upload?key=<key>, field file;
		// response JSON has a path field (the URL).
		_, key, ok := u.xterm()
		if !ok {
			return "", fmt.Errorf("TERMAI_CDN_KEY belum dikonfigurasi")
		}
		cdnKey := key
		if u.deps.Env != nil && u.deps.Env.TermauCDNKey != "" {
			cdnKey = u.deps.Env.TermauCDNKey
		}
		form := &formBody{Fields: []formField{
			{Name: "file", FileName: "file." + ext, MimeType: mimeType, Data: data},
		}}
		out, err := u.ud.fetchPostForm(context.Background(), "https://c.termai.cc/api/upload?key="+url.QueryEscape(cdnKey), form)
		if err != nil {
			return "", err
		}
		var payload struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(out, &payload); err != nil {
			return "", fmt.Errorf("termaicdn response: %w", err)
		}
		if payload.Path == "" {
			return "", fmt.Errorf("termaicdn returned no path")
		}
		return payload.Path, nil
	}
}

// ── .emojimix / .mix — tenor emoji kitchen (v1 maker.js:870). ───────────────

func (u *utilRegistry) emojiMixCmd() dispatch.HandlerFunc {
	const usage = "gabungin dua emoji jadi sticker\n\ncara pake:\n• .emojimix emoji+emoji"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		parts := strings.SplitN(strings.TrimSpace(env.RawArgs), "+", 2)
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
		key := ""
		if u.deps.Env != nil {
			key = u.deps.Env.TenorAPIKey
		}
		if key == "" {
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "emojimix belum dikonfigurasi")
		}
		if u.deps.Media == nil {
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "adapter media belum siap — butuh koneksi WA aktif 🤖")
		}
		api := fmt.Sprintf("https://tenor.googleapis.com/v2/featured?key=%s&contentfilter=high&media_filter=gif&component=proactive&collection=emoji_kitchen_v5&q=%s_%s",
			url.QueryEscape(key), url.QueryEscape(strings.TrimSpace(parts[0])), url.QueryEscape(strings.TrimSpace(parts[1])))
		out, err := u.ud.fetchGet(ctx, api, 1<<20, nil)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("emojimix: %w", err)
		}
		var payload struct {
			Results []struct {
				MediaFormats map[string]struct {
					URL string `json:"url"`
				} `json:"media_formats"`
			} `json:"results"`
		}
		if err := json.Unmarshal(out, &payload); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("emojimix response: %w", err)
		}
		if len(payload.Results) < 1 {
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "emoji ga support")
		}
		gifURL := payload.Results[0].MediaFormats["gif"].URL
		if gifURL == "" {
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "emoji ga support")
		}
		gif, err := u.ud.fetchGet(ctx, gifURL, 16<<20, nil)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("emojimix download: %w", err)
		}
		if err := u.deps.Media.SendVideo(ctx, env.ChatJID, env.MessageID, "", gif); err != nil {
			return fmt.Errorf("emojimix send: %w", err)
		}
		return nil
	}
}

// ── .gtts / .tts — Google translate TTS (v1 services/tts/gtts.js). ─────────

func (u *utilRegistry) ttsCmd() dispatch.HandlerFunc {
	const usage = "teks jadi suara\n\ncara pake:\n• .tts id|halo\n• .tts en|hello"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		lang, text, _ := strings.Cut(strings.TrimSpace(env.RawArgs), "|")
		lang, text = strings.TrimSpace(lang), strings.TrimSpace(text)
		if lang == "" || text == "" {
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
		if u.deps.Media == nil {
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "adapter media belum siap — butuh koneksi WA aktif 🤖")
		}
		// v1: GET https://translate.google.com/translate_tts?ie=UTF-8&tl=<lang>&q=<text>&client=tw-ob
		api := fmt.Sprintf("https://translate.google.com/translate_tts?ie=UTF-8&tl=%s&q=%s&client=tw-ob",
			url.QueryEscape(lang), url.QueryEscape(text))
		audio, err := u.ud.fetchGet(ctx, api, 4<<20, regexp.MustCompile(`(?i)^audio/`))
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("tts: %w", err)
		}
		if err := u.deps.Media.SendAudio(ctx, env.ChatJID, env.MessageID, audio, true); err != nil {
			return fmt.Errorf("tts send: %w", err)
		}
		return nil
	}
}

// ── .lyrics / .lirik — Termai lyrics search (v1 search.js:792). ─────────────

func (u *utilRegistry) lyricsCmd() dispatch.HandlerFunc {
	const usage = "cari lirik lagu\n\ncara pake:\n• .lirik [judul lagu]\n\nalternatif: .liriksearch, .lyrics"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		query := strings.TrimSpace(env.RawArgs)
		if query == "" {
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
		base, key, ok := u.xterm()
		if !ok {
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "XTERM_API_KEY belum dikonfigurasi")
		}
		api := base + "/api/search/lyrics?query=" + url.QueryEscape(query) + "&key=" + url.QueryEscape(key)
		out, err := u.ud.fetchGet(ctx, api, 1<<20, nil)
		if err != nil {
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				"ga nemu liriknya 😔 mesinnya lebih jago kalo query-nya judul + penyanyi, coba lagi sertakan nama artisnya.")
		}
		var data struct {
			Status           bool   `json:"status"`
			TrackName        string `json:"track_name"`
			ArtistName       string `json:"artist_name"`
			AlbumName        string `json:"album_name"`
			FirstReleaseDate string `json:"first_release_date"`
			TrackLength      int    `json:"track_length"`
			TrackShareURL    string `json:"track_share_url"`
			Lyrics           string `json:"lyrics"`
		}
		if err := json.Unmarshal(out, &data); err != nil || !data.Status {
			cc.MarkMediaFailed()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				"ga nemu liriknya 😔 mesinnya lebih jago kalo query-nya judul + penyanyi, coba lagi sertakan nama artisnya.")
		}
		m, s := data.TrackLength/60, data.TrackLength%60
		var b strings.Builder
		b.WriteString("*!-======[ Lyrics 🎶 ]======-!*\n")
		fmt.Fprintf(&b, "\n🎵 *Judul:* %s", orDash(data.TrackName))
		if data.ArtistName != "" {
			fmt.Fprintf(&b, "\n👨‍🎤 *Penyanyi:* %s", data.ArtistName)
		}
		if data.AlbumName != "" {
			fmt.Fprintf(&b, "\n💽 *Album:* %s", data.AlbumName)
		}
		if data.FirstReleaseDate != "" {
			fmt.Fprintf(&b, "\n📅 *Rilis:* %s", data.FirstReleaseDate)
		}
		fmt.Fprintf(&b, "\n⏱️ *Durasi:* %d:%02d", m, s)
		if data.TrackShareURL != "" {
			fmt.Fprintf(&b, "\n🔗 *URL:* %s", data.TrackShareURL)
		}
		fmt.Fprintf(&b, "\n\n📝 *Lyrics:*\n%s", truncate(data.Lyrics, 6000))
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, b.String())
	}
}

// ── .getviewonce / .rvo — unwrap a quoted view-once media (v1 others.js). ───

func (u *utilRegistry) viewOnceCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		// v1 rvo deletes the quoted payload's viewOnce flag (others.js:927).
		// The quote's wrapper state lives in RawQuoted, not env.IsViewOnce
		// (which describes the invoking command message).
		quotedViewOnce := false
		if env.Quoted != nil && env.Quoted.RawQuoted != nil {
			if _, kind := ingest.UnwrapMessage(env.Quoted.RawQuoted); strings.HasPrefix(kind, "view_once") {
				quotedViewOnce = true
			}
		}
		if env.Quoted == nil || !quotedViewOnce || env.Quoted.Media.Kind == ingest.MediaNone || u.deps.Media == nil || u.deps.DownloadMedia == nil {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "gua ga bisa ngintip foto/video 1x lihat bro")
		}
		data, _, err := u.deps.DownloadMedia(ctx, env)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("rvo download: %w", err)
		}
		if len(data) == 0 {
			cc.MarkMediaFailed()
			return fmt.Errorf("rvo: empty media")
		}
		var sendErr error
		switch env.Quoted.Media.Kind {
		case ingest.MediaVideo, ingest.MediaGif:
			sendErr = u.deps.Media.SendVideo(ctx, env.ChatJID, env.MessageID, "", data)
		default:
			sendErr = u.deps.Media.SendImage(ctx, env.ChatJID, env.MessageID, "", data)
		}
		if sendErr != nil {
			return fmt.Errorf("rvo send: %w", sendErr)
		}
		return nil
	}
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "?"
	}
	return s
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}
