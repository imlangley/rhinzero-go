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
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	ffmpeg "github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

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
		{Name: "tourl", Aliases: []string{"termaicdn", "upload", "cdn"}, Category: "utility",
			Description: "Upload media jadi link (Termai CDN)", Handler: u.uploadCmd("termaicdn")},
		{Name: "catbox", Category: "utility",
			Description: "Upload media ke catbox", Handler: u.uploadCmd("catbox")},
		{Name: "tmpfile", Aliases: []string{"tmpfiles"}, Category: "utility",
			Description: "Upload media ke temporary link", Handler: u.uploadCmd("tmpfiles")},
		{Name: "emojimix", Category: "media",
			Description: "Gabungin dua emoji jadi sticker", Handler: u.emojiMixCmd()},
		{Name: "gtts", Category: "utility",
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
	usage := usageText("rhin bakal ambil screenshot dari link yang kamu kirim",
		[]string{".ssweb https://contoh.com"}, []string{".ss https://contoh.com"})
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
			return &dispatch.UsageError{Message: usage}
		}
		if parsed, err := url.Parse(target); err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return &dispatch.UsageError{Message: "link-nya ga valid atau ga aman buat di-screenshot"}
		}
		if u.deps.Media == nil {
			return &dispatch.UsageError{Message: "adapter media belum siap — butuh koneksi WA aktif 🤖"}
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
		"termaicdn": usageText("rhin bakal ubah media kamu jadi link",
			[]string{".tourl (reply media)"}, []string{".termaicdn (reply media)"}),
		"catbox": usageText("rhin bakal upload media kamu ke catbox",
			[]string{".catbox (reply media)"}, nil),
		"tmpfiles": usageText("rhin bakal upload file kamu ke temporary link",
			[]string{".tmpfiles (reply media)"}, []string{".tmpfile (reply media)"}),
	}
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		hasMedia := env.Media.Kind != ingest.MediaNone || (env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone)
		if !hasMedia || u.deps.DownloadMedia == nil {
			return &dispatch.UsageError{Message: usages[provider]}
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
		link, err := u.upload(ctx, provider, data, mimeType)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("%s upload: %w", provider, err)
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, link)
	}
}

// upload drives one provider (v1 toolkit/uploaders/*.js). The extension comes
// from the bytes themselves (http.DetectContentType), never the caller's MIME
// claim, and the uploaded filename is bounded — v1 file-type also sniffs the
// buffer rather than trusting the message metadata.
func (u *utilRegistry) upload(ctx context.Context, provider string, data []byte, mimeType string) (string, error) {
	ext, sniffed := uploadExt(data)
	if ext == "" {
		ext = "bin"
	}
	// Prefer the sniffed MIME for the blob part; fall back to the envelope's.
	partMime := sniffed
	if partMime == "" {
		partMime = mimeType
	}
	// v1 filenames: catbox/tmpFiles use "<unix-ms>.<ext>" (new Date()*1), the
	// Termai CDN uses "file.<ext>". No caller text is ever part of the name.
	stampedName := boundedUploadName(fmt.Sprintf("%d", time.Now().UnixMilli()), ext)
	filetName := boundedUploadName("file", ext)
	switch provider {
	case "catbox":
		// v1: POST https://catbox.moe/user/api.php, fields fileToUpload +
		// reqtype=fileupload; response is the plain URL.
		form := &formBody{Fields: []formField{
			{Name: "fileToUpload", FileName: stampedName, MimeType: partMime, Data: data},
			{Name: "reqtype", FileName: "", MimeType: "", Data: []byte("fileupload")},
		}}
		out, err := u.ud.fetchPostForm(ctx, "https://catbox.moe/user/api.php", form)
		if err != nil {
			return "", fmt.Errorf("catbox request: %w", err)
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
			{Name: "file", FileName: stampedName, MimeType: partMime, Data: data},
		}}
		out, err := u.ud.fetchPostForm(ctx, "https://tmpfiles.org/api/v1/upload", form)
		if err != nil {
			return "", fmt.Errorf("tmpfiles request: %w", err)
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
		// v1 toolkit/uploaders/cdnTermai.js: POST
		// https://c.termai.cc/api/upload?key=<key>, field file named
		// "file.<ext>"; the key comes ONLY from TERMAI_CDN_KEY
		// (getTermaiCdnKey throws missing_termai_cdn_key otherwise); the
		// response JSON has a path field (the URL).
		cdnKey := u.termaiCDNKey()
		if cdnKey == "" {
			return "", fmt.Errorf("TERMAI_CDN_KEY belum dikonfigurasi")
		}
		form := &formBody{Fields: []formField{
			{Name: "file", FileName: filetName, MimeType: partMime, Data: data},
		}}
		out, err := u.ud.fetchPostForm(ctx, "https://c.termai.cc/api/upload?key="+url.QueryEscape(cdnKey), form)
		if err != nil {
			return "", fmt.Errorf("termaicdn request: %w", err)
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

// termaiCDNKey resolves the Termai CDN upload key on its own (v1
// getTermaiCdnKey reads only TERMAI_CDN_KEY from the environment). It is a
// separate credential from the XTerm API key and must not be gated on XTerm
// being configured.
func (u *utilRegistry) termaiCDNKey() string {
	if u.deps.Env == nil {
		return ""
	}
	return strings.TrimSpace(u.deps.Env.TermauCDNKey)
}

// uploadExt maps sniffed bytes to an extension + MIME. Only the formats the
// uploaders actually receive map to a real extension; anything else falls back
// to a generic binary name.
func uploadExt(data []byte) (ext, mimeType string) {
	switch http.DetectContentType(data) {
	case "image/png":
		return "png", "image/png"
	case "image/jpeg":
		return "jpg", "image/jpeg"
	case "image/gif":
		return "gif", "image/gif"
	case "image/webp":
		return "webp", "image/webp"
	case "video/mp4":
		return "mp4", "video/mp4"
	case "audio/mpeg":
		return "mp3", "audio/mpeg"
	case "audio/wave", "audio/x-wav":
		return "wav", "audio/wav"
	case "application/ogg":
		return "ogg", "audio/ogg"
	case "application/pdf":
		return "pdf", "application/pdf"
	}
	return "", ""
}

// boundedUploadName caps the multipart filename so a megabyte of provider/user
// text can never become a multipart header. Trust boundary: only the extension
// (never caller text) reaches it.
func boundedUploadName(hint, ext string) string {
	if hint == "" {
		hint = "file"
	}
	const max = 64
	name := hint + "." + ext
	if len(name) > max {
		name = name[:max]
	}
	return name
}

// ── .emojimix / .mix — tenor emoji kitchen (v1 maker.js:870). ───────────────

func (u *utilRegistry) emojiMixCmd() dispatch.HandlerFunc {
	usage := usageText("gabungin dua emoji jadi sticker", []string{".emojimix emoji+emoji"}, nil)
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		parts := strings.SplitN(strings.TrimSpace(env.RawArgs), "+", 2)
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
			return &dispatch.UsageError{Message: usage}
		}
		key := ""
		if u.deps.Env != nil {
			key = u.deps.Env.TenorAPIKey
		}
		if key == "" {
			return &dispatch.UsageError{Message: "emojimix belum dikonfigurasi"}
		}
		if u.deps.Media == nil {
			return &dispatch.UsageError{Message: "adapter media belum siap — butuh koneksi WA aktif 🤖"}
		}
		// v1 maker.js:881 requests png_transparent (a still PNG) and renders a
		// sticker from it — NOT a GIF video.
		api := fmt.Sprintf("https://tenor.googleapis.com/v2/featured?key=%s&contentfilter=high&media_filter=png_transparent&component=proactive&collection=emoji_kitchen_v5&q=%s_%s",
			url.QueryEscape(key), url.QueryEscape(strings.TrimSpace(parts[0])), url.QueryEscape(strings.TrimSpace(parts[1])))
		out, err := u.ud.fetchGet(ctx, api, 1<<20, nil)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("emojimix: %w", err)
		}
		var payload struct {
			Results []struct {
				URL string `json:"url"`
			} `json:"results"`
		}
		if err := json.Unmarshal(out, &payload); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("emojimix response: %w", err)
		}
		if len(payload.Results) < 1 {
			return &dispatch.UsageError{Message: "emoji ga support"}
		}
		// v1 maker.js:886 reads the result's top-level `url` (the requested
		// png_transparent media), not media_formats.
		pngURL := payload.Results[0].URL
		if pngURL == "" {
			return &dispatch.UsageError{Message: "emoji ga support"}
		}
		png, err := u.ud.fetchGet(ctx, pngURL, 10<<20, regexp.MustCompile(`(?i)^image/`))
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("emojimix download: %w", err)
		}
		// Validate dimensions BEFORE decoding: DecodeBounded checks the header
		// (max side 4096) without allocating pixels, so a crafted huge-dimension
		// PNG can't OOM the encoder. This also rejects non-image bytes, making a
		// separate signature check unnecessary.
		if _, _, err := mediaimage.DecodeBounded(bytes.NewReader(png), int64(len(png)), 4096); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("emojimix: invalid image: %w", err)
		}
		webp, _, err := ffmpeg.ConvertToSticker(ctx, png, false, u.deps.stickerMetadata())
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("emojimix sticker: %w", err)
		}
		if err := u.deps.Media.SendSticker(ctx, env.ChatJID, env.MessageID, webp); err != nil {
			return fmt.Errorf("emojimix send: %w", err)
		}
		return nil
	}
}

// ── .gtts — Google translate TTS (v1 services/tts/gtts.js, helpers/Events/
// tts.js:138). v1 sends a normal audio file (mimetype audio/mpeg), NOT a
// voice note; .tts belongs to the separate voice family. ───────────────────

func (u *utilRegistry) ttsCmd() dispatch.HandlerFunc {
	usage := usageText("teks jadi suara", []string{".gtts id|halo", ".gtts en|hello"}, nil)
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		lang, text, _ := strings.Cut(strings.TrimSpace(env.RawArgs), "|")
		lang, text = strings.TrimSpace(lang), strings.TrimSpace(text)
		if lang == "" || text == "" {
			return &dispatch.UsageError{Message: usage}
		}
		if u.deps.Media == nil {
			return &dispatch.UsageError{Message: "adapter media belum siap — butuh koneksi WA aktif 🤖"}
		}
		// v1: GET https://translate.google.com/translate_tts?ie=UTF-8&tl=<lang>
		// &q=<text>&client=tw-ob (single request; v1 chunks at MAX_CHARS=200).
		// shortcut: no 200-char chunking yet — text longer than the provider's
		// single-request cap may be truncated; upgrade if long gtts use appears.
		api := fmt.Sprintf("https://translate.google.com/translate_tts?ie=UTF-8&tl=%s&q=%s&client=tw-ob",
			url.QueryEscape(lang), url.QueryEscape(text))
		audio, err := u.ud.fetchGet(ctx, api, 4<<20, nil)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("gtts: %w", err)
		}
		// Validate the actual audio bytes; a provider error page must never be
		// sent as audio.
		if !isAudioBytes(audio) {
			cc.MarkMediaFailed()
			return fmt.Errorf("gtts: provider did not return audio")
		}
		if err := u.deps.Media.SendAudio(ctx, env.ChatJID, env.MessageID, audio, false); err != nil {
			return fmt.Errorf("gtts send: %w", err)
		}
		return nil
	}
}

// isAudioBytes accepts the container/codec signatures gTTS can return: an ID3
// tag, a raw MPEG audio frame sync, an Ogg stream, or a RIFF/WAVE header.
func isAudioBytes(data []byte) bool {
	if len(data) >= 3 && string(data[:3]) == "ID3" {
		return true
	}
	if len(data) >= 4 && data[0] == 0xFF && data[1]&0xE0 == 0xE0 {
		return true
	}
	if len(data) >= 4 && string(data[:4]) == "OggS" {
		return true
	}
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WAVE" {
		return true
	}
	return false
}

// ── .lyrics / .lirik — Termai lyrics search (v1 search.js:792). ─────────────

func (u *utilRegistry) lyricsCmd() dispatch.HandlerFunc {
	usage := usageText("cari lirik lagu", []string{".lirik [judul lagu]"}, []string{".liriksearch", ".lyrics"})
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		query := strings.TrimSpace(env.RawArgs)
		if query == "" {
			return &dispatch.UsageError{Message: usage}
		}
		base, key, ok := u.xterm()
		if !ok {
			return &dispatch.UsageError{Message: "XTERM_API_KEY belum dikonfigurasi"}
		}
		api := base + "/api/search/lyrics?query=" + url.QueryEscape(query) + "&key=" + url.QueryEscape(key)
		out, err := u.ud.fetchGet(ctx, api, 1<<20, nil)
		if err != nil {
			// A cancellation/deadline is not "no lyrics found": propagate the
			// ctx error (%w at the caller) instead of masking it as a miss.
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			return &dispatch.UsageError{Message: "ga nemu liriknya 😔 mesinnya lebih jago kalo query-nya judul + penyanyi, coba lagi sertakan nama artisnya."}
		}
		// v1 fetchJsonWithTimeout + services/lyrics.js: the envelope is
		// {status, data}, and the handler rejects anything without status:true
		// AND a present data object.
		var data struct {
			Status bool `json:"status"`
			Data   *struct {
				TrackName        string `json:"track_name"`
				ArtistName       string `json:"artist_name"`
				AlbumName        string `json:"album_name"`
				FirstReleaseDate string `json:"first_release_date"`
				TrackLength      int    `json:"track_length"`
				TrackShareURL    string `json:"track_share_url"`
				Lyrics           string `json:"lyrics"`
			} `json:"data"`
		}
		if err := json.Unmarshal(out, &data); err != nil || !data.Status || data.Data == nil {
			return &dispatch.UsageError{Message: "ga nemu liriknya 😔 mesinnya lebih jago kalo query-nya judul + penyanyi, coba lagi sertakan nama artisnya."}
		}
		t := *data.Data
		m, s := t.TrackLength/60, t.TrackLength%60
		var b strings.Builder
		b.WriteString("*!-======[ Lyrics 🎶 ]======-!*\n")
		fmt.Fprintf(&b, "\n🎵 *Judul:* %s", orDash(t.TrackName))
		if t.ArtistName != "" {
			fmt.Fprintf(&b, "\n👨‍🎤 *Penyanyi:* %s", t.ArtistName)
		}
		if t.AlbumName != "" {
			fmt.Fprintf(&b, "\n💽 *Album:* %s", t.AlbumName)
		}
		if t.FirstReleaseDate != "" {
			fmt.Fprintf(&b, "\n📅 *Rilis:* %s", t.FirstReleaseDate)
		}
		fmt.Fprintf(&b, "\n⏱️ *Durasi:* %d:%02d", m, s)
		if t.TrackShareURL != "" {
			fmt.Fprintf(&b, "\n🔗 *URL:* %s", t.TrackShareURL)
		}
		fmt.Fprintf(&b, "\n\n📝 *Lyrics:*\n%s", truncate(t.Lyrics, 6000))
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
			return &dispatch.UsageError{Message: "gua ga bisa ngintip foto/video 1x lihat bro"}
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
		case ingest.MediaAudio:
			// v1 others.js:919 accepts audio in the view-once relay.
			sendErr = u.deps.Media.SendAudio(ctx, env.ChatJID, env.MessageID, data, false)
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
