// util_cmds.go — simple utility command family ported from v1 tools.js/
// maker.js/others.js: .ssweb screenshot, .tourl/.tmpfile uploaders,
// .emojimix, .tts (gTTS), .lyrics, .getviewonce. Every HTTP-dependent handler
// keeps a func field for the fetcher so tests fake them 100% offline.
package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	ffmpeg "github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/xterm"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// uploadUnavailableHint is the regular-member copy when the upload provider
// credential is absent. It names the feature, never the env variable.
const uploadUnavailableHint = "fitur upload ini belum aktif. hubungi owner buat mengaktifkannya."

// utilDeps is the per-handler fetch seam: tests override the func fields,
// production uses the default HTTP implementations.
type utilDeps struct {
	// fetchGet GETs a URL and returns the body (bounded).
	fetchGet func(ctx context.Context, url string, maxBytes int64, acceptRe *regexp.Regexp) ([]byte, error)
	// fetchGetUA GETs a URL with a caller-supplied User-Agent (bounded,
	// same SSRF policy as fetchGet). gTTS rotates one per chunk.
	fetchGetUA func(ctx context.Context, url, ua string, maxBytes int64) ([]byte, error)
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

func newUtilDeps(deps *Deps) *utilDeps {
	ud := &utilDeps{fetchGet: httpGetBounded, fetchGetUA: httpGetUA, fetchPostForm: httpPostForm}
	if deps == nil {
		return ud
	}
	// Resolve the optional test seam per call, so a caller that installs it
	// after boot still reaches the same real seams and guards.
	ud.fetchGet = func(ctx context.Context, rawURL string, maxBytes int64, acceptRe *regexp.Regexp) ([]byte, error) {
		return httpGetBoundedVia(ctx, deps.ProviderHTTPClient, deps.ProviderLookup, rawURL, maxBytes, acceptRe)
	}
	ud.fetchGetUA = func(ctx context.Context, rawURL, ua string, maxBytes int64) ([]byte, error) {
		return httpGetUAVia(ctx, deps.ProviderHTTPClient, deps.ProviderLookup, rawURL, ua, maxBytes)
	}
	ud.fetchPostForm = func(ctx context.Context, rawURL string, form *formBody) ([]byte, error) {
		return httpPostFormVia(ctx, deps.ProviderHTTPClient, deps.ProviderLookup, rawURL, form)
	}
	return ud
}

// utilRegistry is the shared util command provider.
type utilRegistry struct {
	deps *Deps
	ud   *utilDeps
}

func registerUtilCommands(reg *dispatch.Registry, deps *Deps) error {
	u := &utilRegistry{deps: deps, ud: newUtilDeps(deps)}
	specs := []dispatch.RouteSpec{
		{Name: "ssweb", Category: "download", AllowReaction: true,
			Description: "Screenshot halaman web", Handler: u.ssCmd()},
		{Name: "tourl", Aliases: []string{"termaicdn", "upload", "cdn"}, Category: "utility", AllowReaction: true,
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
		{Name: "getviewonce", Aliases: []string{"rvo", "rvome"}, Category: "utility", AdminOnly: true,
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
// first, then config.json api.xterm, then the public defaults).
func (u *utilRegistry) xterm() (baseURL, key string, ok bool) {
	var envURL, envKey, cfgURL, cfgKey string
	if u.deps != nil && u.deps.Config != nil {
		if snap := u.deps.Config.Snapshot(); snap != nil {
			cfgURL, cfgKey = snap.API.Xterm.URL, snap.API.Xterm.Key
		}
	}
	if u.deps != nil && u.deps.Env != nil {
		envURL, envKey = u.deps.Env.XTermAPIURL, u.deps.Env.XTermAPIKey
	}
	baseURL, key = xterm.Resolve(envURL, envKey, cfgURL, cfgKey)
	return baseURL, key, key != ""
}

// ── .ssweb — webpage screenshot; .ss belongs to sound stickers. ────────────

func (u *utilRegistry) ssCmd() dispatch.HandlerFunc {
	usage := usageText("rhin bakal ambil screenshot dari link yang kamu kirim",
		[]string{".ssweb https://contoh.com"}, nil)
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
			return &dispatch.UsageError{Message: "adapter media belum siap - butuh koneksi WA aktif"}
		}
		// v1: https://image.thum.io/get/width/1900/crop/1000/fullpage/<url>
		screenshotURL := "https://image.thum.io/get/width/1900/crop/1000/fullpage/" + target
		data, err := u.ud.fetchGet(ctx, screenshotURL, 8<<20, regexp.MustCompile(`(?i)^image/`))
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("ssweb: %w", err)
		}
		if err := u.deps.Media.SendImage(ctx, env.ChatJID, env.MessageID, "Result ", data); err != nil {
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
		if provider == "termaicdn" && u.termaiCDNKey() == "" {
			return &dispatch.UsageError{Message: uploadUnavailableHint}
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
			return "", &dispatch.UsageError{Message: uploadUnavailableHint}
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
			return &dispatch.UsageError{Message: "adapter media belum siap - butuh koneksi WA aktif"}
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

const (
	gttsMaxChars = 200
	// v1 has no input cap; one command must not issue hundreds of sequential
	// provider requests. 2000 UTF-16 units ≈ 10 chunks, still a long utterance.
	gttsMaxInputUnits = 2000
	// One gTTS chunk and the assembled result are bounded here, not by the
	// shared inline/TTS caps: the chunks are concatenated in RAM before the
	// single send, so the total is the real peak this path may allocate.
	gttsPartBytes  = media.MaxGTTSPartBytes
	gttsTotalBytes = media.MaxGTTSTotalBytes
)

// gttsUAs rotates per chunk (v1 gtts.js:77 UAS.getRandom()). Small diverse
// list: the mechanism matters, not the exact 80 v1 strings.
var gttsUAs = []string{
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.1 Safari/605.1.15",
	"Mozilla/5.0 (X11; Linux x86_64; rv:121.0) Gecko/20100101 Firefox/121.0",
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/119.0 Safari/537.36 OPR/105.0",
}

// gttsLanguages is v1's allowlist (services/tts/gtts.js:6-58). An unknown code
// is a usage error instead of a provider guess.
var gttsLanguages = map[string]struct{}{
	"af": {}, "sq": {}, "ar": {}, "hy": {}, "ca": {}, "zh": {}, "zh-cn": {},
	"zh-tw": {}, "zh-yue": {}, "hr": {}, "cs": {}, "da": {}, "nl": {}, "en": {},
	"en-au": {}, "en-uk": {}, "en-us": {}, "eo": {}, "fi": {}, "fr": {}, "de": {},
	"el": {}, "ht": {}, "hi": {}, "hu": {}, "is": {}, "id": {}, "it": {}, "ja": {},
	"ko": {}, "la": {}, "lv": {}, "mk": {}, "no": {}, "pl": {}, "pt": {},
	"pt-br": {}, "ro": {}, "ru": {}, "sr": {}, "sk": {}, "es": {}, "es-es": {},
	"es-us": {}, "sw": {}, "sv": {}, "ta": {}, "th": {}, "tr": {}, "vi": {},
	"cy": {},
}

// gttsChunks splits on v1 punctuation/space tokens and joins while
// currentPart.length + part.length < 200 (v1 gtts.js:199 — the inserted space
// is deliberately NOT counted). Lengths are UTF-16 code units, matching JS.
// Overlong tokens are hard-split below 200 units without breaking a surrogate
// pair.
func gttsChunks(text string, max int) []string {
	if max <= 0 {
		return nil
	}
	parts := gttsSplitRe.Split(text, -1)
	var out []string
	cur := ""
	flush := func() {
		if cur != "" {
			out = append(out, cur)
			cur = ""
		}
	}
	for _, part := range parts {
		if part == "" {
			continue
		}
		if utf16Length(cur)+utf16Length(part) < max {
			if cur != "" {
				cur += " "
			}
			cur += part
			continue
		}
		flush()
		if utf16Length(part) >= max {
			pieces, rest := gttsHardSplit(part, max)
			out = append(out, pieces...)
			cur = rest
			continue
		}
		cur = part
	}
	flush()
	return out
}

// gttsHardSplit keeps every emitted piece strictly below max UTF-16 units and
// never splits a rune (astral runes consume two units).
func gttsHardSplit(part string, max int) ([]string, string) {
	r := []rune(part)
	var out []string
	start, units := 0, 0
	for i, rne := range r {
		w := 1
		if rne > 0xFFFF {
			w = 2
		}
		if units+w >= max {
			out = append(out, string(r[start:i]))
			start, units = i, 0
		}
		units += w
	}
	return out, string(r[start:])
}

var gttsSplitRe = regexp.MustCompile(`[¡!()\[\]¶;|°•—«»≤≥‹›\n ]+`)

func utf16Length(s string) int { return len(utf16.Encode([]rune(s))) }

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
			return &dispatch.UsageError{Message: "adapter media belum siap - butuh koneksi WA aktif"}
		}
		// v1 services/tts/gtts.js: chunk at MAX_CHARS=200 and fetch each part
		// with total/idx/textlen so long text is never silently truncated.
		lang = strings.ToLower(lang)
		if _, ok := gttsLanguages[lang]; !ok {
			return &dispatch.UsageError{Message: usage}
		}
		if utf16Length(text) > gttsMaxInputUnits {
			return &dispatch.UsageError{Message: fmt.Sprintf("teks terlalu panjang (maksimal %d karakter)", gttsMaxInputUnits)}
		}
		var audio []byte
		chunks := gttsChunks(text, gttsMaxChars)
		if len(chunks) == 0 {
			return &dispatch.UsageError{Message: usage}
		}
		family := ""
		for idx, chunk := range chunks {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("gtts: %w", err)
			}
			// v1 gtts.js:185: ie, tl, q, total, idx, client, textlen.
			api := fmt.Sprintf("https://translate.google.com/translate_tts?ie=UTF-8&tl=%s&q=%s&total=%d&idx=%d&client=tw-ob&textlen=%d",
				url.QueryEscape(lang), url.QueryEscape(chunk), len(chunks), idx, utf16Length(chunk))
			part, err := u.ud.fetchGetUA(ctx, api, gttsUAs[idx%len(gttsUAs)], gttsPartBytes)
			if err != nil {
				cc.MarkMediaFailed()
				return fmt.Errorf("gtts: %w", err)
			}
			// Google gTTS returns MP3-family audio. A provider error page or
			// a different container must never be appended to the output.
			payload, partFamily, ok := gttsMP3Payload(part)
			if !ok {
				cc.MarkMediaFailed()
				return fmt.Errorf("gtts: provider did not return MP3 audio")
			}
			if family == "" {
				family = partFamily
			} else if family != partFamily {
				cc.MarkMediaFailed()
				return fmt.Errorf("gtts: mixed audio formats across chunks")
			}
			if int64(len(audio))+int64(len(payload)) > gttsTotalBytes {
				cc.MarkMediaFailed()
				return fmt.Errorf("gtts: %w", media.TooLarge(uint64(len(audio)+len(payload)), gttsTotalBytes))
			}
			audio = append(audio, payload...)
		}
		if len(audio) == 0 {
			cc.MarkMediaFailed()
			return fmt.Errorf("gtts: empty audio")
		}
		if err := u.deps.Media.SendAudio(ctx, env.ChatJID, env.MessageID, audio, false); err != nil {
			return fmt.Errorf("gtts send: %w", err)
		}
		return nil
	}
}

// gttsMP3Payload accepts only the MP3 family gTTS emits: an ID3v2 tag
// followed by MPEG frame sync, or a bare MPEG frame sync. A later ID3 tag is
// stripped only when its syncsafe length is valid and leaves audio bytes;
// arbitrary bytes are never skipped. Full frame decoding is intentionally
// out of scope — this validates container/frame boundary only.
func gttsMP3Payload(data []byte) (payload []byte, family string, ok bool) {
	if len(data) >= 3 && string(data[:3]) == "ID3" {
		if len(data) < 10 {
			return nil, "", false
		}
		for _, b := range data[6:10] {
			if b&0x80 != 0 {
				return nil, "", false
			}
		}
		tagLen := 10 + int(uint32(data[6])<<21|uint32(data[7])<<14|uint32(data[8])<<7|uint32(data[9]))
		if data[5]&0x10 != 0 { // ID3v2.4 footer
			tagLen += 10
		}
		if tagLen >= len(data) {
			return nil, "", false
		}
		data = data[tagLen:]
	}
	if !isMPEGFrame(data) {
		return nil, "", false
	}
	return data, "mp3", true
}

func isMPEGFrame(data []byte) bool {
	return len(data) >= 4 && data[0] == 0xFF && data[1]&0xE0 == 0xE0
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

// lyricsTrack is the subset of the v1 lyrics envelope surfaced by both the
// .lyrics card and the AI search_lyrics tool.
type lyricsTrack struct {
	TrackName        string `json:"track_name"`
	ArtistName       string `json:"artist_name"`
	AlbumName        string `json:"album_name"`
	FirstReleaseDate string `json:"first_release_date"`
	TrackLength      int    `json:"track_length"`
	TrackShareURL    string `json:"track_share_url"`
	Lyrics           string `json:"lyrics"`
}

// errLyricsNotFound marks a real "no such song" answer, distinct from a
// transport/credential failure so the AI tool can stay honest.
var errLyricsNotFound = errors.New("lyrics: not found")

// errLyricsUnconfigured marks a missing xterm credential. The user-facing copy
// names the feature, not the env variable.
var errLyricsUnconfigured = errors.New("lyrics: layanan lirik belum dikonfigurasi")

// fetchLyrics is one bounded Termai lyrics lookup (v1 search.js:792). The
// envelope is {status, data}; anything without status:true and data is a miss.
func (u *utilRegistry) fetchLyrics(ctx context.Context, query string) (lyricsTrack, error) {
	base, key, ok := u.xterm()
	if !ok {
		return lyricsTrack{}, errLyricsUnconfigured
	}
	api := base + "/api/search/lyrics?query=" + url.QueryEscape(query) + "&key=" + url.QueryEscape(key)
	out, err := u.ud.fetchGet(ctx, api, 1<<20, nil)
	if err != nil {
		return lyricsTrack{}, err
	}
	var data struct {
		Status bool         `json:"status"`
		Data   *lyricsTrack `json:"data"`
	}
	if err := json.Unmarshal(out, &data); err != nil || !data.Status || data.Data == nil {
		return lyricsTrack{}, errLyricsNotFound
	}
	return *data.Data, nil
}

// LyricsLookupText is the AI tool backend for search_lyrics: the same bounded
// Termai lookup .lyrics uses, as plain attributed text for the model.
func LyricsLookupText(ctx context.Context, deps *Deps, query string) (string, error) {
	t, err := (&utilRegistry{deps: deps, ud: newUtilDeps(deps)}).fetchLyrics(ctx, query)
	if errors.Is(err, errLyricsNotFound) {
		return "", nil // search_lyrics renders its own honest NOT FOUND
	}
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Judul: %s\nPenyanyi: %s\n", t.TrackName, t.ArtistName)
	if t.AlbumName != "" {
		fmt.Fprintf(&b, "Album: %s\n", t.AlbumName)
	}
	if t.FirstReleaseDate != "" {
		fmt.Fprintf(&b, "Rilis: %s\n", t.FirstReleaseDate)
	}
	if t.TrackLength > 0 {
		fmt.Fprintf(&b, "Durasi: %d:%02d\n", t.TrackLength/60, t.TrackLength%60)
	}
	if t.TrackShareURL != "" {
		fmt.Fprintf(&b, "URL: %s\n", t.TrackShareURL)
	}
	b.WriteString("\nLirik:\n")
	b.WriteString(t.Lyrics)
	return b.String(), nil
}

func (u *utilRegistry) lyricsCmd() dispatch.HandlerFunc {
	usage := usageText("cari lirik lagu", []string{".lirik [judul lagu]"}, []string{".liriksearch", ".lyrics"})
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		query := strings.TrimSpace(env.RawArgs)
		if query == "" {
			return &dispatch.UsageError{Message: usage}
		}
		t, err := u.fetchLyrics(ctx, query)
		if err != nil {
			if errors.Is(err, errLyricsUnconfigured) {
				return &dispatch.UsageError{Message: "fitur lirik belum aktif. hubungi owner buat mengaktifkannya."}
			}
			// A cancellation/deadline is not "no lyrics found": propagate the
			// ctx error (%w at the caller) instead of masking it as a miss.
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			return &dispatch.UsageError{Message: "ga nemu liriknya. mesinnya lebih jago kalo query-nya judul + penyanyi, coba lagi sertakan nama artisnya."}
		}
		m, s := t.TrackLength/60, t.TrackLength%60
		var b strings.Builder
		card := uiCard("LIRIK",
			uiFact("Judul", orDash(t.TrackName)),
			uiFact("Penyanyi", t.ArtistName),
			uiFact("Album", t.AlbumName),
			uiFact("Rilis", t.FirstReleaseDate),
			uiFact("Durasi", fmt.Sprintf("%d:%02d", m, s)),
			uiFact("URL", t.TrackShareURL),
		)
		b.WriteString(uiJoin(card, truncate(t.Lyrics, 6000)))
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, b.String())
	}
}

// ── .getviewonce / .rvo — unwrap a quoted view-once media (v1 others.js). ───

func viewOnceWrapper(msg *waE2E.Message) bool {
	if msg == nil {
		return false
	}
	return ingest.ChainPrivacyFlags(msg).ViewOnce
}

func (u *utilRegistry) viewOnceCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		var raw *waE2E.Message
		if env.Quoted != nil {
			raw = env.Quoted.RawQuoted
		}
		fromStore := false
		// A WhatsApp reply carries only the view-once stanza id; the payload is
		// absent from ContextInfo. The runtime retains the inbound leaf durably.
		if (raw == nil || !viewOnceWrapper(raw)) && env.Quoted != nil &&
			env.Quoted.StanzaID != "" && u.deps.ViewOnceLookup != nil {
			stored, err := u.deps.ViewOnceLookup(ctx, env.ChatJID, env.Quoted.StanzaID)
			if err != nil {
				return fmt.Errorf("rvo view-once lookup: %w", err)
			}
			if stored != nil {
				raw, fromStore = stored, true
			}
		}
		if env.Quoted == nil || (!fromStore && !viewOnceWrapper(raw)) || u.deps.Media == nil || u.deps.DownloadMedia == nil {
			return &dispatch.UsageError{Message: "gua ga bisa ngintip foto/video 1x lihat bro"}
		}
		// v1 others.js:902 isMention: getMentions falls back to the quoted participant, so a reply counts.
		if len(env.MentionedJIDs) == 0 && env.Quoted.Participant == "" {
			return &dispatch.UsageError{Message: "tag atau bales pesannya, atau masukin nomornya langsung"}
		}
		kind := ingest.DetectMediaKind(raw)
		switch kind {
		case ingest.MediaImage, ingest.MediaVideo, ingest.MediaGif, ingest.MediaAudio, ingest.MediaVoiceNote:
		default:
			return &dispatch.UsageError{Message: "jenis media ini ga bisa dibuka dari sekali lihat"}
		}
		q := *env.Quoted
		q.RawQuoted = raw
		q.Media = ingest.MediaInfoOf(raw)
		env.Quoted = &q
		data, _, err := u.deps.DownloadMedia(ctx, env)
		if err != nil {
			if errors.Is(err, ErrMediaUnavailable) {
				return &dispatch.UsageError{Message: unavailableMediaHint}
			}
			cc.MarkMediaFailed()
			return fmt.Errorf("rvo download: %w", err)
		}
		if len(data) == 0 {
			cc.MarkMediaFailed()
			return fmt.Errorf("rvo: empty media")
		}
		target, quoteID := env.ChatJID, env.MessageID
		if env.Command == "rvome" {
			target, quoteID = env.SenderJID, ""
		}
		var sendErr error
		switch kind {
		case ingest.MediaVideo, ingest.MediaGif:
			sendErr = u.deps.Media.SendVideo(ctx, target, quoteID, "", data)
		case ingest.MediaAudio:
			sendErr = u.deps.Media.SendAudio(ctx, target, quoteID, data, false)
		case ingest.MediaVoiceNote:
			sendErr = u.deps.Media.SendAudio(ctx, target, quoteID, data, true)
		default:
			sendErr = u.deps.Media.SendImage(ctx, target, quoteID, "", data)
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
