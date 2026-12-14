// media_tools_cmds.go — the remaining v1 tools.js/maker.js media-tool family:
//
//	.remini/.hd                        (tools.js:218)  XTerm /api/tools/remini
//	.enhance/.upscale                  (tools.js:359)  createTask + taskStatus poll
//	.vhd/.videoenhance/.videohd/...    (tools.js:446 + services/media/videoEnhancer.js)
//	.removebg/.rbg/.rmbg               (tools.js:760)  XTerm /api/tools/image-removebg
//	.objectdetection                   (tools.js:794)  XTerm /api/tools/object-detection
//	.img2prompt/...                    (tools.js:327)  XTerm /api/img2txt/instant-describe
//	.whatmusic/...                     (tools.js:554 + services/media/musixsearch.js)
//	.transcribe/...                    (tools.js:582 + services/media/transcribe.js)
//	.iqc/.iqc-wa                       (maker.js:746)  XTerm /api/maker/iqc
//	.ngl/.fake-ngl                     (maker.js:788)  XTerm /api/maker/ngl
//	.bratv family                      (maker.js:821)  XTerm /api/maker/brat-animate
//	.pinkgreen                         (maker.js:903)  pure ffmpeg -vf, no key
//
// Every outbound call reuses the existing utility seams: the SSRF-safe GET
// (httpGetBounded), the keyed same-origin POST client (uploadClient), the
// Termai CDN uploader (utilRegistry.upload), and the XTerm base/key resolver
// (utilRegistry.xterm). Nothing here builds its own HTTP client.
//
// Outcome contract: missing/wrong media, unconfigured key, bad mode or bad text
// is a *dispatch.UsageError (one hint, full refund); a real provider, parse,
// CLI or send failure is returned wrapped with %w and marks the media failed.
package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	ffmpeg "github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/media/relay"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const (
	// maxMediaToolJSON bounds every provider JSON/text reply in this family.
	maxMediaToolJSON = 1 << 20
	// MaxInboundVideoBytes is `.vhd`'s WA input gate: attached/quoted FileLength
	// BEFORE download and, for a non-trusted source, the fetched bytes too. It is
	// the same 100 MB inline video bound the adapter enforces (mediaSizeCap), so
	// the command accepts exactly what WhatsApp delivers inline. V1 capped this
	// input at 50 MiB (tools.js:456) with an 80 MiB provider-buffer default
	// (videoEnhancer.js:119); no provider byte limit was found, so the
	// operator's 100 MB bound is the contract.
	MaxInboundVideoBytes = media.MaxInlineVideoBytes
	// maxMediaToolText caps the user text forwarded to a maker endpoint; longer
	// text is REFUSED (usage), never silently truncated.
	maxMediaToolText = 512
	// maxMediaToolReplyText caps one provider text reply before it is rendered.
	maxMediaToolReplyText = 4096
	// maxDetectionObjects / maxDetectionLabel bound the object-detection caption
	// so a hostile provider cannot inflate the outbound message.
	maxDetectionObjects = 50
	maxDetectionLabel   = 80
	// mediaToolImageDimension is the decode cap before any pixel allocation.
	mediaToolImageDimension = 4096
)

// mediaToolsUnavailableHint is the regular-member copy when the maker provider
// is not configured. It names the feature, never the env variable.
const mediaToolsUnavailableHint = "fitur ini belum aktif. hubungi owner buat mengaktifkannya."

// MediaTooLargeError is the WA adapter's typed oversize rejection: Size is the
// declared FileLength or the fetched byte count, Cap the kind's inbound bound.
// It aliases the shared media.SizeError, so Error() keeps the adapter's text and
// the dispatcher's wrap while callers classify with errors.As instead of a
// string match.
type MediaTooLargeError = media.SizeError

// hhmmRe validates an explicit `.iqc ... --timestamp=HH:MM` value.
var hhmmRe = regexp.MustCompile(`^\d{2}:\d{2}$`)

// enhanceModes is v1 tools.js:378-388 — the exact accepted `type` values.
var enhanceModes = map[string]struct{}{
	"phox2": {}, "phox4": {}, "anix2": {}, "anix4": {},
	"stdx2": {}, "stdx4": {}, "cf": {}, "text": {},
}

// enhanceInfo is the v1 locale id.js:448 help block for `.enhance list`.
const enhanceInfo = "*Enhance Image*\n\n" +
	"Photo: phox2, phox4\n" +
	"Anime: anix2, anix4\n" +
	"Standard: stdx2, stdx4\n" +
	"Face: cf\n" +
	"Text: text\n\n" +
	"Contoh: .enhance phox4"

var (
	imageAcceptRe  = regexp.MustCompile(`(?i)^image/`)
	mediaToolAnyRe = regexp.MustCompile(`(?i)^(image/|video/)`)
)

// mediaToolsRegistry is the command provider. It embeds the util registry so
// the XTerm resolver, the bounded GET seam, the CDN uploader and the POST form
// seam are the SAME instances the utility family already uses.
type mediaToolsRegistry struct {
	u    *utilRegistry
	deps *Deps

	// pollDelay / enhanceMaxChecks bound the .enhance status poll loop (v1:
	// 3s × 40 attempts). Tests shrink both so no case sleeps for minutes.
	pollDelay         time.Duration
	enhanceMaxChecks  int
	videoEnhanceLimit time.Duration

	// postDo performs one keyed POST; nil → the shared keyed client. Tests
	// replace it with a fake so the raw-body POST commands run offline.
	postDo func(req *http.Request) (*http.Response, error)
	// applyFilter runs one ffmpeg -vf pass; nil → the real relay runner. Tests
	// replace it so .pinkgreen needs no ffmpeg binary.
	applyFilter func(ctx context.Context, src []byte, vf string) ([]byte, error)
}

func newMediaToolsRegistry(deps *Deps) *mediaToolsRegistry {
	return &mediaToolsRegistry{
		u:                 &utilRegistry{deps: deps, ud: newUtilDeps(deps)},
		deps:              deps,
		pollDelay:         3 * time.Second,
		enhanceMaxChecks:  40,
		videoEnhanceLimit: 12 * time.Minute,
	}
}

// RegisterMediaToolsCommands registers the media-tool family. The parent calls
// it after RegisterAll; every name/alias here is absent from the existing
// table (proven by the focused collision test).
func RegisterMediaToolsCommands(reg *dispatch.Registry, deps *Deps) error {
	return registerMediaToolsSpecs(reg, newMediaToolsRegistry(deps))
}

// mediaToolsSpecs builds the declarative route table for one registry instance.
// Split out so tests can register the SAME handler closures they hold fake
// seams on (no duplicate table, no second registry shape).
func mediaToolsSpecs(m *mediaToolsRegistry) []dispatch.RouteSpec {
	return []dispatch.RouteSpec{
		{Name: "remini", Aliases: []string{"hd"}, Category: "media",
			Description: "Naikin kualitas gambar (remini)", Handler: m.reminiCmd()},
		{Name: "enhance", Aliases: []string{"upscale"}, Category: "media",
			Description: "Enhance gambar dengan mode pilihan", Handler: m.enhanceCmd()},
		{Name: "vhd", Aliases: []string{"videoenhance", "videohd", "enhancevideo", "vidhd", "hdvid", "hdvideo", "videoenhancer", "upscalevideo", "videoupscale", "jernihkanvideo", "jernihinvideo"}, Category: "media",
			Description: "Jernihin kualitas video", Handler: m.videoEnhanceCmd()},
		{Name: "removebg", Aliases: []string{"rbg", "rmbg"}, Category: "media",
			Description: "Hapus background gambar", Handler: m.removeBgCmd()},
		{Name: "objectdetection", Category: "media",
			Description: "Deteksi objek dari gambar", Handler: m.objectDetectionCmd()},
		{Name: "img2prompt", Aliases: []string{"tomprompt", "imgtoprompt", "imagetoprompt", "image2prompt"}, Category: "media",
			Description: "Bikin deskripsi dari gambar", Handler: m.img2PromptCmd()},
		{Name: "whatmusic", Aliases: []string{"musixsearch", "searchmusic", "searchsong", "musicrecognition"}, Category: "ai",
			Description: "Tebak lagu dari audio", Handler: m.whatMusicCmd()},
		{Name: "transcribe", Aliases: []string{"audio2text", "audio2txt"}, Category: "ai",
			Description: "Ubah audio jadi teks", Handler: m.transcribeCmd()},
		{Name: "iqc", Aliases: []string{"iqc-wa"}, Category: "media",
			Description: "Bikin fake iMessage quote", Handler: m.iqcCmd()},
		{Name: "ngl", Aliases: []string{"fake-ngl"}, Category: "media",
			Description: "Bikin fake NGL image", Handler: m.nglCmd()},
		{Name: "brat", Aliases: []string{"brathd", "bart", "bratgenerator"}, Category: "media",
			Description: "Teks brat-style jadi sticker", Handler: m.bratCmd()},
		{Name: "bratv", Aliases: []string{"bratvid", "bratvidhd", "bartvideo", "bratvideogenerator", "bratvideo", "bartv", "bartvideogenerator"}, Category: "media",
			Description: "Bikin sticker brat video", Handler: m.bratvCmd()},
		{Name: "pinkgreen", Category: "media",
			Description: "Kasih efek pink green ke gambar", Handler: m.pinkGreenCmd()},
	}
}

// registerMediaToolsSpecs registers the table for one registry instance.
func registerMediaToolsSpecs(reg *dispatch.Registry, m *mediaToolsRegistry) error {
	for _, spec := range mediaToolsSpecs(m) {
		if err := reg.Register(spec); err != nil {
			return err
		}
	}
	return nil
}

// ── shared input + transport helpers ───────────────────────────────────────

// toolInput is one command's input contract: the usage hint, the accepted media
// kinds, the byte cap and whether an XTerm provider key is required (false only
// for the local `.pinkgreen` filter). It is the minimal common boundary every
// route runs BEFORE any download, HTTP request or CLI process.
type toolInput struct {
	usage  string
	accept func(ingest.MediaKind) bool
	// maxBytes is this kind's LOCAL processing and buffer cap — image/audio use
	// media.MaxMediaToolBytes, .vhd uses media.MaxInlineVideoBytes. It is not a
	// WhatsApp limit (inline chat media is 100 MB) and no provider byte limit is
	// documented; the bytes are held once for a full decode (validateImageBytes ->
	// DecodeBounded), the ffmpeg/sticker ladder (relay filter input is
	// media.MaxDecodeBytes) and one provider round-trip. V1 forwarded the same raw
	// buffer with no size gate of its own.
	maxBytes     int64
	needProvider bool
	// validate checks the downloaded bytes for this kind (magic + bounded
	// decode) before any provider call; nil means "no extra check".
	validate func([]byte) error
	// metaMaxBytes bounds the attached/quoted WA FileLength before any download.
	// It is zero for commands with no tighter inbound cap. A trusted runtime
	// artifact overlay (dispatch.TrustedInput.Media) is exempt: its bytes come
	// from an earlier chained stage, not from WhatsApp.
	metaMaxBytes int64
	// oversizeHint and invalidHint let one command name its real miss (over a
	// cap vs unreadable bytes) instead of repeating the generic usage text;
	// nil/empty keeps the single hint every other tool already uses.
	oversizeHint func(size uint64) string
	invalidHint  string
	// downloadNote, when set, names a known typed download rejection (e.g. the
	// WA adapter's MediaTooLargeError) in the failure message. It never changes
	// the outcome: MarkMediaFailed and the real-failure refund path stay put.
	downloadNote func(err error) string
}

// oversizeMessage always names the real byte count and the cap it missed; a
// command with its own action copy (`.vhd`) supplies oversizeHint, and a command
// without one appends its usage line so the user still knows what to send.
// Outcome is unchanged: this is a *dispatch.UsageError either way.
func (in toolInput) oversizeMessage(size uint64) string {
	if in.oversizeHint != nil {
		return in.oversizeHint(size)
	}
	if in.maxBytes > 0 {
		return media.SizeHint(size, in.maxBytes) + " " + in.usage
	}
	return in.usage
}

func (in toolInput) invalidMessage() string {
	if in.invalidHint != "" {
		return in.invalidHint
	}
	return in.usage
}

// toolMedia resolves the command's input media under one ordered boundary:
//
//	reply surface → media adapter → accepted kind → WA metadata cap →
//	ctx not canceled → provider key (when required) → download → ctx again →
//	WA fetched-bytes cap → size cap → kind validation
//
// Every miss BEFORE the download, and a WA over-cap fetched body, is a
// *dispatch.UsageError (one hint, full refund, no work). A canceled context
// returns ctx.Err() (a real failure, no work). The kind is resolved
// QUOTED-FIRST, the exact same source the WA adapter's downloadMedia uses, so
// the selected kind and the downloaded bytes can never disagree.
func (m *mediaToolsRegistry) toolMedia(ctx context.Context, cc *dispatch.CommandContext, in toolInput) ([]byte, string, bool, error) {
	if cc == nil || cc.Reply == nil || m.deps.Media == nil || m.deps.DownloadMedia == nil {
		return nil, "", false, &dispatch.UsageError{Message: in.usage}
	}
	env := cc.Envelope
	info := env.Media
	if env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone {
		info = env.Quoted.Media
	}
	kind := info.Kind
	if kind == ingest.MediaNone || !in.accept(kind) {
		return nil, "", false, &dispatch.UsageError{Message: in.usage}
	}
	// A trusted chained artifact skips the WA metadata gate (its bytes came
	// from an earlier stage, not WhatsApp); the provider input cap still applies.
	trustedArtifact := false
	if ti, ok := dispatch.TrustedInputFrom(ctx); ok && ti.Media != nil {
		trustedArtifact = true
	}
	// A WA FileLength over the inbound cap is bad input: fail before the
	// download with the command's oversize hint (which names the real size and
	// the limit).
	if in.metaMaxBytes > 0 && !trustedArtifact && info.Size > uint64(in.metaMaxBytes) {
		return nil, "", false, &dispatch.UsageError{Message: in.oversizeMessage(info.Size)}
	}
	// Canceled before any work: never open a download/HTTP/CLI after cancel.
	if err := ctx.Err(); err != nil {
		return nil, "", false, err
	}
	if in.needProvider {
		if _, _, ok := m.u.xterm(); !ok {
			return nil, "", false, &dispatch.UsageError{Message: mediaToolsUnavailableHint}
		}
	}
	data, mime, err := m.deps.DownloadMedia(ctx, env)
	if err != nil {
		// A real download failure stays a real failure (MarkMediaFailed and the
		// same refund path); a command may only replace its generic prefix.
		cc.MarkMediaFailed()
		wrapped := fmt.Errorf("media download: %w", err)
		if in.downloadNote != nil {
			if note := in.downloadNote(err); note != "" {
				return nil, "", false, &dispatch.FailureNote{Note: note, Err: wrapped}
			}
		}
		return nil, "", false, wrapped
	}
	// A slow download may have outlived the caller's deadline: honor the
	// cancellation before sizing/validating the bytes.
	if err := ctx.Err(); err != nil {
		return nil, "", false, err
	}
	if len(data) == 0 {
		cc.MarkMediaFailed()
		return nil, "", false, errors.New("media download: empty response")
	}
	// The same WA inbound cap applies to the fetched bytes when the declared
	// FileLength was missing or lied. A trusted chained artifact is exempt.
	if in.metaMaxBytes > 0 && !trustedArtifact && int64(len(data)) > in.metaMaxBytes {
		return nil, "", false, &dispatch.UsageError{Message: in.oversizeMessage(uint64(len(data)))}
	}
	if in.maxBytes > 0 && int64(len(data)) > in.maxBytes {
		// A chained input is not a WA upload: name its real size and the cap it
		// missed, never the WA copy.
		if trustedArtifact && in.oversizeHint != nil {
			return nil, "", false, &dispatch.UsageError{Message: media.SizeHint(uint64(len(data)), in.maxBytes) + " coba pakai video yang lebih pendek, ya"}
		}
		return nil, "", false, &dispatch.UsageError{Message: in.oversizeMessage(uint64(len(data)))}
	}
	if in.validate != nil {
		if err := in.validate(data); err != nil {
			// Wrong kind / corrupt / truncated bytes are bad input too.
			return nil, "", false, &dispatch.UsageError{Message: in.invalidMessage()}
		}
	}
	return data, mime, true, nil
}

// isImageKind / isAudioKind / isVideoKind are the v1 media.type gates.
func isImageKind(k ingest.MediaKind) bool { return k == ingest.MediaImage }
func isAudioKind(k ingest.MediaKind) bool {
	return k == ingest.MediaAudio || k == ingest.MediaVoiceNote
}
func isVideoKind(k ingest.MediaKind) bool {
	return k == ingest.MediaVideo || k == ingest.MediaGif
}

// validateAudioInput accepts the container signatures a WhatsApp audio/voice
// note can carry (reuses the gTTS byte check).
func validateAudioInput(data []byte) error {
	if !isAudioBytes(data) {
		return errors.New("bukan audio yang valid")
	}
	return nil
}

// validateVideoInput accepts the container signatures ffmpeg/WhatsApp produce:
// ISO-BMFF (ftyp: mp4/mov/3gp), Matroska/WebM (EBML), RIFF/AVI, and MPEG-TS/PS
// sync. Anything else is refused before the provider sees it.
func validateVideoInput(data []byte) error {
	if len(data) < 12 {
		return errors.New("video terlalu pendek")
	}
	// ISO base media: size(4) 'ftyp'
	if string(data[4:8]) == "ftyp" {
		return nil
	}
	if data[0] == 0x1A && data[1] == 0x45 && data[2] == 0xDF && data[3] == 0xA3 { // EBML
		return nil
	}
	if string(data[0:4]) == "RIFF" && string(data[8:12]) == "AVI " {
		return nil
	}
	if data[0] == 0x47 { // MPEG-TS sync byte
		return nil
	}
	if data[0] == 0x00 && data[1] == 0x00 && data[2] == 0x01 { // MPEG-PS start code
		return nil
	}
	return errors.New("bukan video yang valid")
}

// xtermGet calls one XTerm endpoint (key appended once by url.Values) through
// the shared bounded GET seam, and returns the body.
func (m *mediaToolsRegistry) xtermGet(ctx context.Context, path string, params url.Values, maxBytes int64) ([]byte, error) {
	base, key, ok := m.u.xterm()
	if !ok {
		return nil, errXtermUnconfigured
	}
	q := url.Values{}
	for k, vs := range params {
		q[k] = append([]string(nil), vs...)
	}
	q.Set("key", key)
	body, err := m.u.ud.fetchGet(ctx, base+path+"?"+q.Encode(), maxBytes, nil)
	if err != nil {
		return nil, sanitizeFetchError(err)
	}
	return body, nil
}

// errXtermUnconfigured is the "no provider key" sentinel; callers turn it into
// a single usage hint.
var errXtermUnconfigured = errors.New("xterm api key belum dikonfigurasi")

// termaiCDNURL uploads media to the Termai CDN and returns the public URL. The
// image tools need a URL the provider can fetch, exactly like v1's
// `TermaiCdn(minimized)` step.
func (m *mediaToolsRegistry) termaiCDNURL(ctx context.Context, data []byte, mime string) (string, error) {
	link, err := m.u.upload(ctx, "termaicdn", data, mime)
	if err != nil {
		return "", fmt.Errorf("upload: %w", err)
	}
	if !isPublicHTTPURL(link) {
		return "", errors.New("upload: provider tidak mengembalikan URL http(s)")
	}
	return link, nil
}

// downloadProviderImage fetches a provider-supplied image URL through the
// SSRF-safe seam and validates BOTH the content type and the decoded
// dimensions, so a JSON/HTML error body can never be sent as an image.
func (m *mediaToolsRegistry) downloadProviderImage(ctx context.Context, rawURL string) ([]byte, error) {
	if !isPublicHTTPURL(rawURL) {
		return nil, errors.New("provider image url bukan http(s)")
	}
	data, err := m.u.ud.fetchGet(ctx, rawURL, media.MaxMediaToolBytes, imageAcceptRe)
	if err != nil {
		return nil, sanitizeFetchError(err)
	}
	if err := validateImageBytes(data); err != nil {
		return nil, err
	}
	return data, nil
}

// validateImageBytes rejects anything that is not a decodable image, checking
// the dimensions from the header before any pixel buffer is allocated.
func validateImageBytes(data []byte) error {
	if len(data) == 0 {
		return errors.New("gambar kosong")
	}
	if ct := http.DetectContentType(data); !strings.HasPrefix(ct, "image/") {
		return fmt.Errorf("bukan gambar (content-type %q)", ct)
	}
	if _, _, err := mediaimage.DecodeBounded(bytes.NewReader(data), int64(len(data)), mediaToolImageDimension); err != nil {
		return fmt.Errorf("gambar tidak valid: %w", err)
	}
	return nil
}

// postRaw sends one raw octet-stream POST through the shared keyed client
// (tools.NewPublicHTTPClient transport + the same-origin redirect policy from
// util_http.go) and returns the bounded reply body.
func (m *mediaToolsRegistry) postRaw(ctx context.Context, rawURL string, body []byte, maxResp int64) ([]byte, error) {
	resp, err := m.openPost(ctx, rawURL, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16)) //nolint:errcheck // drain for reuse
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxResp+1))
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	if int64(len(out)) > maxResp {
		return nil, fmt.Errorf("respons provider: %w", media.AtLeast(uint64(len(out)), maxResp))
	}
	return out, nil
}

// providerHTTPClient is the optional per-instance provider client
// (Deps.ProviderHTTPClient). nil keeps the process-wide production client.
func (m *mediaToolsRegistry) providerHTTPClient() *http.Client {
	if m == nil || m.deps == nil {
		return nil
	}
	return m.deps.ProviderHTTPClient
}

// providerLookup is the optional per-instance provider resolver
// (Deps.ProviderLookup). nil keeps the system resolver.
func (m *mediaToolsRegistry) providerLookup() tools.LookupFunc {
	if m == nil || m.deps == nil {
		return nil
	}
	return m.deps.ProviderLookup
}

// openPost performs the request and returns the live response so the video
// enhancer can consume its body as a stream. Callers own Body.Close.
func (m *mediaToolsRegistry) openPost(ctx context.Context, rawURL string, body []byte) (*http.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	validated, err := validatePublicToolURL(ctx, m.providerLookup(), rawURL)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, validated, bytes.NewReader(body))
	if err != nil {
		// NewRequest wraps parse failures in *url.Error, which echoes the URL
		// (and its key); report a generic cause instead.
		return nil, errors.New("request provider tidak valid")
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Accept", "application/json, text/event-stream, text/plain, */*")
	if m.postDo != nil {
		return m.postDo(req)
	}
	resp, err := uploadClientFor(m.providerHTTPClient(), m.providerLookup()).Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", sanitizeFetchError(err))
	}
	return resp, nil
}

// ── .remini / .hd (tools.js:218) ────────────────────────────────────────────

const reminiUsage = "reply/attach gambar dengan caption `.remini` biar gua naikin kualitasnya"

func (m *mediaToolsRegistry) reminiCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, mime, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: reminiUsage, accept: isImageKind, maxBytes: media.MaxMediaToolBytes,
			needProvider: true, validate: validateImageBytes,
		})
		if !ok {
			return err
		}
		link, err := m.termaiCDNURL(ctx, data, mime)
		if err != nil {
			return mediaToolProviderFailed(cc, "remini", err)
		}
		body, err := m.xtermGet(ctx, "/api/tools/remini", url.Values{"url": {link}}, maxMediaToolJSON)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("remini: %w", err)
		}
		resultURL, runTime, err := parseRemini(body)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("remini: %w", err)
		}
		img, err := m.downloadProviderImage(ctx, resultURL)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("remini download: %w", err)
		}
		caption := ""
		if runTime != "" {
			caption = "Response Time: " + m.redactKey(runTime)
		}
		if err := m.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, caption, img); err != nil {
			return mediaSendFailed(cc, "remini send", err)
		}
		return nil
	}
}

// parseRemini reads v1's `{data:{url, run_Time}}` envelope.
func parseRemini(body []byte) (imageURL, runTime string, err error) {
	var payload struct {
		Data *struct {
			URL     string `json:"url"`
			RunTime string `json:"run_Time"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", "", fmt.Errorf("respons provider tidak valid: %w", err)
	}
	if payload.Data == nil || strings.TrimSpace(payload.Data.URL) == "" {
		return "", "", errors.New("provider tidak mengembalikan gambar")
	}
	return strings.TrimSpace(payload.Data.URL), strings.TrimSpace(payload.Data.RunTime), nil
}

// ── .enhance / .upscale (tools.js:359) ─────────────────────────────────────

const enhanceUsage = "reply/attach gambar dengan caption `.enhance [mode]` (default stdx4)"

func (m *mediaToolsRegistry) enhanceCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		mode, modeErr := parseEnhanceMode(cc.Envelope.RawArgs)
		if modeErr != nil {
			return modeErr
		}
		if mode == "list" {
			return &dispatch.UsageError{Message: enhanceInfo}
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		data, mime, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: enhanceUsage, accept: isImageKind, maxBytes: media.MaxMediaToolBytes,
			needProvider: true, validate: validateImageBytes,
		})
		if !ok {
			return err
		}
		link, err := m.termaiCDNURL(ctx, data, mime)
		if err != nil {
			return mediaToolProviderFailed(cc, "enhance", err)
		}
		createBody, err := m.xtermGet(ctx, "/api/tools/enhance/createTask",
			url.Values{"url": {link}, "type": {mode}}, maxMediaToolJSON)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("enhance create: %w", err)
		}
		task, err := parseEnhanceCreate(createBody)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("enhance create: %w", err)
		}
		output, err := m.pollEnhanceTask(ctx, task)
		if err != nil {
			cc.MarkMediaFailed()
			return err
		}
		img, err := m.downloadProviderImage(ctx, output)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("enhance download: %w", err)
		}
		if err := m.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, "", img); err != nil {
			return mediaSendFailed(cc, "enhance send", err)
		}
		return nil
	}
}

// parseEnhanceMode validates the optional mode word (v1 tools.js:374-391).
// "list" is a help request; an unknown word is a usage error carrying the mode
// list, exactly like v1's "Type tidak ada!" reply.
func parseEnhanceMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	if mode == "" {
		return "stdx4", nil
	}
	if mode == "list" {
		return "list", nil
	}
	if _, ok := enhanceModes[mode]; !ok {
		return "", &dispatch.UsageError{Message: "Type tidak ada! mungkin salah ketik!\n\n" + enhanceInfo}
	}
	return mode, nil
}

// enhanceTask is the v1 createTask reply: `{status, id, cht}`.
type enhanceTask struct {
	ID string
}

func parseEnhanceCreate(body []byte) (enhanceTask, error) {
	var payload struct {
		Status bool   `json:"status"`
		ID     string `json:"id"`
		CHT    string `json:"cht"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return enhanceTask{}, fmt.Errorf("respons provider tidak valid: %w", err)
	}
	if !payload.Status {
		// The provider's own message (often in `cht`) is NOT surfaced raw: it
		// can echo the key. Return a safe label; the caller wraps it with %w.
		return enhanceTask{}, errors.New("provider menolak task enhance")
	}
	if strings.TrimSpace(payload.ID) == "" {
		return enhanceTask{}, errors.New("provider tidak mengembalikan id task")
	}
	return enhanceTask{ID: strings.TrimSpace(payload.ID)}, nil
}

// enhanceStatus is the v1 taskStatus reply.
type enhanceStatus struct {
	OK         bool
	TaskStatus string
	Output     string
	Progress   float64
}

func parseEnhanceStatus(body []byte) (enhanceStatus, error) {
	var payload struct {
		Status     bool    `json:"status"`
		TaskStatus string  `json:"task_status"`
		Output     string  `json:"output"`
		Progress   float64 `json:"progress"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return enhanceStatus{}, fmt.Errorf("respons provider tidak valid: %w", err)
	}
	return enhanceStatus{
		OK:         payload.Status,
		TaskStatus: strings.ToLower(strings.TrimSpace(payload.TaskStatus)),
		Output:     strings.TrimSpace(payload.Output),
		Progress:   payload.Progress,
	}, nil
}

// pollEnhanceTask mirrors v1's bounded poll loop: up to enhanceMaxChecks status
// reads with a cancellable delay between them, returning the first output URL.
// The delay is a timer in the calling goroutine — never a detached sleep — so a
// canceled ctx stops the loop immediately.
func (m *mediaToolsRegistry) pollEnhanceTask(ctx context.Context, task enhanceTask) (string, error) {
	for attempt := 1; attempt <= m.enhanceMaxChecks; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		body, err := m.xtermGet(ctx, "/api/tools/enhance/taskStatus", url.Values{"id": {task.ID}}, maxMediaToolJSON)
		if err != nil {
			return "", fmt.Errorf("enhance status: %w", err)
		}
		st, err := parseEnhanceStatus(body)
		if err != nil {
			return "", fmt.Errorf("enhance status: %w", err)
		}
		if !st.OK {
			return "", errors.New("enhance status: provider melaporkan gagal")
		}
		switch st.TaskStatus {
		case "failed":
			return "", errors.New("enhance gagal; coba type lain atau gambar lain")
		case "done":
			if st.Output == "" {
				return "", errors.New("enhance selesai tanpa URL output")
			}
			return st.Output, nil
		}
		if attempt == m.enhanceMaxChecks {
			break
		}
		delay := m.pollDelay
		if delay <= 0 {
			delay = time.Millisecond
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
	return "", errors.New("enhance belum selesai setelah batas waktu; coba lagi nanti")
}

// ── .vhd / .videoenhance / .videohd / .enhancevideo (tools.js:446) ─────────

// videoEnhanceUsage is the "no video" hint: only what the user must do next.
// No byte cap appears here; a size miss gets its own hint.
func videoEnhanceUsage(prefix, cmd string) string {
	return "reply videonya pakai " + uiCommand(menuPrefix(prefix)+cmd) + " atau tulis di caption, ya"
}

// videoEnhanceOversizeHint renders one over-cap input: the exact byte count, the
// cap it missed and the next action.
func videoEnhanceOversizeHint(prefix, cmd string, size uint64) string {
	return media.SizeHint(size, MaxInboundVideoBytes) + videoEnhanceOversizeTail(prefix, cmd)
}

// videoEnhanceOversizeNote renders the adapter's typed rejection. A bounded read
// can only know a floor (it stopped at cap+1), so Hint() keeps "setidaknya"
// instead of pretending to know the total.
func videoEnhanceOversizeNote(prefix, cmd string, e *MediaTooLargeError) string {
	return e.Hint() + videoEnhanceOversizeTail(prefix, cmd)
}

func videoEnhanceOversizeTail(prefix, cmd string) string {
	return " kompres atau potong dulu, lalu kirim/reply ulang pakai " + uiCommand(menuPrefix(prefix)+cmd) + "."
}

// videoEnhanceInvalidHint mirrors v1's "videonya ga kebaca" for bytes that
// downloaded but are not a usable video container.
func videoEnhanceInvalidHint(prefix, cmd string) string {
	return "videonya ga kebaca. kirim/reply video yang masih valid, atau tulis di caption pakai " + uiCommand(menuPrefix(prefix)+cmd)
}

func (m *mediaToolsRegistry) videoEnhanceCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		// toolMedia's nil-cc guard must stay reachable, so build the hints
		// only after that check has passed on a non-nil context.
		var usage, invalid string
		var oversize func(uint64) string
		var downloadNote func(error) string
		if cc != nil {
			prefix, cmd := cc.Envelope.Prefix, cc.Envelope.Command
			usage = videoEnhanceUsage(prefix, cmd)
			invalid = videoEnhanceInvalidHint(prefix, cmd)
			oversize = func(size uint64) string { return videoEnhanceOversizeHint(prefix, cmd, size) }
			// The adapter's typed oversize rejection (unknown/lying FileLength)
			// still fails and refunds as before; only its generic prefix is
			// replaced with the real size, keeping the adapter's Minimum floor.
			downloadNote = func(err error) string {
				var tooLarge *MediaTooLargeError
				if errors.As(err, &tooLarge) {
					return videoEnhanceOversizeNote(prefix, cmd, tooLarge)
				}
				return ""
			}
		}
		data, _, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: usage, accept: isVideoKind, maxBytes: MaxInboundVideoBytes,
			needProvider: true, validate: validateVideoInput, metaMaxBytes: MaxInboundVideoBytes,
			oversizeHint: oversize, invalidHint: invalid, downloadNote: downloadNote,
		})
		if !ok {
			return err
		}
		base, key, _ := m.u.xterm()
		endpoint := base + "/api/tools/video-enhancer?key=" + url.QueryEscape(key)

		// One bounded stream: the ctx deadline caps the whole job, and the
		// scanner caps the event bytes and stops at the first terminal event.
		streamCtx, cancel := context.WithTimeout(ctx, m.videoEnhanceLimit)
		defer cancel()
		resultURL, postErr := m.postVideoEnhance(streamCtx, endpoint, data)
		if postErr != nil {
			cc.MarkMediaFailed()
			if streamCtx.Err() != nil {
				cause := fmt.Errorf("video enhance: %w", streamCtx.Err())
				if errors.Is(streamCtx.Err(), context.DeadlineExceeded) {
					return videoEnhanceFailureNote(videoEnhanceTimeoutNote, cause)
				}
				return cause
			}
			if errors.Is(postErr, context.DeadlineExceeded) {
				return videoEnhanceFailureNote(videoEnhanceTimeoutNote, fmt.Errorf("video enhance: %w", postErr))
			}
			if errors.Is(postErr, context.Canceled) {
				return fmt.Errorf("video enhance: %w", postErr)
			}
			return videoEnhancePostFailure(postErr)
		}
		if !isPublicHTTPURL(resultURL) {
			cc.MarkMediaFailed()
			return videoEnhanceFailureNote(
				"provider mengembalikan URL video yang tidak valid. coba lagi nanti.",
				errors.New("video enhance: provider mengembalikan URL tidak valid"))
		}
		// The input buffer is unreachable once postVideoEnhance returned, so the
		// result is fetched with only one payload live. Delivery is the adapter's
		// call: an inline video up to the inline cap, a document above it, and a
		// refusal over the shared 200 MB cap instead of a truncation.
		video, err := m.u.ud.fetchGet(ctx, resultURL, media.MaxDownloadBytes, mediaToolAnyRe)
		if err != nil {
			cc.MarkMediaFailed()
			return videoEnhanceFailureNote(
				"video hasil enhance gagal diunduh dari provider. coba lagi nanti.",
				fmt.Errorf("video enhance download: %w", sanitizeFetchError(err)))
		}
		if ct := http.DetectContentType(video); !strings.HasPrefix(ct, "video/") {
			cc.MarkMediaFailed()
			return videoEnhanceFailureNote(
				"hasil enhance dari provider bukan video. coba lagi nanti.",
				fmt.Errorf("video enhance: hasil bukan video (content-type %q)", ct))
		}
		if err := m.deps.Media.SendVideo(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, "nih, coba bandingin sama yang tadi 👀", video); err != nil {
			return mediaSendFailed(cc, "video enhance send", err)
		}
		return nil
	}
}

// postVideoEnhance streams one video to the provider and returns the result
// URL. It is a method so the request/response (and the input buffer they keep
// reachable) are gone before the result is fetched. The stream bound is
// media.MaxProviderStreamBytes: it caps provider EVENT bytes, never the video.
func (m *mediaToolsRegistry) postVideoEnhance(ctx context.Context, endpoint string, video []byte) (string, error) {
	resp, err := m.openPost(ctx, endpoint, video)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", videoEnhanceHTTPError(resp)
	}
	return relay.ScanEnhanceStream(ctx, resp.Body, media.MaxProviderStreamBytes)
}

const videoEnhanceTimeoutNote = "provider belum selesai memproses video sampai batas waktu. coba video lebih pendek / lagi nanti."

// videoEnhanceFailureNote builds the safe FailureNote while preserving a typed
// SizeError as a plain wrapped error so the dispatcher's size.Hint() precedence
// stays identical to before the FailureNote seam.
func videoEnhanceFailureNote(note string, err error) error {
	var size *media.SizeError
	if errors.As(err, &size) {
		return err
	}
	return &dispatch.FailureNote{Note: note, Err: err, ExplainNoop: true}
}

func videoEnhancePostFailure(postErr error) error {
	wrapped := fmt.Errorf("video enhance: %w", postErr)
	note := relay.HumanizeEnhanceError("")
	var provider *relay.EnhanceFailure
	if errors.As(postErr, &provider) && strings.TrimSpace(provider.Note) != "" {
		note = provider.Note
	}
	return videoEnhanceFailureNote(note, wrapped)
}

// videoEnhanceHTTPError rejects every non-2xx status (3xx included) without
// echoing provider text: only the known Cloudflare 524 timeout is named; other
// statuses state the safe HTTP code. The body is read bounded solely to spot
// JSON 524 fields when needed.
func videoEnhanceHTTPError(resp *http.Response) error {
	status := resp.StatusCode
	if status == 524 {
		return &relay.EnhanceFailure{
			Note: relay.HumanizeEnhanceError("cloudflare 524"),
			Err:  fmt.Errorf("HTTP %d: cloudflare 524", status),
		}
	}
	if status >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
		var parsed map[string]any
		if json.Unmarshal(body, &parsed) == nil &&
			(enhanceStatusIs524(parsed["status"]) || enhanceStatusIs524(parsed["error_code"])) {
			return &relay.EnhanceFailure{
				Note: relay.HumanizeEnhanceError("cloudflare 524"),
				Err:  fmt.Errorf("HTTP %d: cloudflare 524", status),
			}
		}
	}
	return &relay.EnhanceFailure{
		Note: fmt.Sprintf("provider membalas HTTP %d (detail disembunyikan). coba lagi nanti.", status),
		Err:  fmt.Errorf("HTTP %d", status),
	}
}

func enhanceStatusIs524(v any) bool {
	switch n := v.(type) {
	case float64:
		return n == 524
	case string:
		return strings.TrimSpace(n) == "524"
	default:
		return false
	}
}

// ── .removebg / .rbg / .rmbg (tools.js:760) ────────────────────────────────

const removeBgUsage = "reply/attach gambar dengan caption `.removebg` biar background-nya gua hapus"

func (m *mediaToolsRegistry) removeBgCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, mime, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: removeBgUsage, accept: isImageKind, maxBytes: media.MaxMediaToolBytes,
			needProvider: true, validate: validateImageBytes,
		})
		if !ok {
			return err
		}
		link, err := m.termaiCDNURL(ctx, data, mime)
		if err != nil {
			return mediaToolProviderFailed(cc, "removebg", err)
		}
		body, err := m.xtermGet(ctx, "/api/tools/image-removebg", url.Values{"url": {link}}, maxMediaToolJSON)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("removebg: %w", err)
		}
		resultURL, err := parseDataURLEnvelope(body)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("removebg: %w", err)
		}
		img, err := m.downloadProviderImage(ctx, resultURL)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("removebg download: %w", err)
		}
		if err := m.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, "", img); err != nil {
			return mediaSendFailed(cc, "removebg send", err)
		}
		return nil
	}
}

// parseDataURLEnvelope reads the shared `{data:{url}}` provider envelope.
func parseDataURLEnvelope(body []byte) (string, error) {
	var payload struct {
		Data *struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("respons provider tidak valid: %w", err)
	}
	if payload.Data == nil || strings.TrimSpace(payload.Data.URL) == "" {
		return "", errors.New("provider tidak mengembalikan gambar")
	}
	return strings.TrimSpace(payload.Data.URL), nil
}

// ── .objectdetection (tools.js:794) ────────────────────────────────────────

const objectDetectionUsage = "reply/attach gambar dengan caption `.objectdetection` biar gua deteksi objeknya"

func (m *mediaToolsRegistry) objectDetectionCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, mime, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: objectDetectionUsage, accept: isImageKind, maxBytes: media.MaxMediaToolBytes,
			needProvider: true, validate: validateImageBytes,
		})
		if !ok {
			return err
		}
		link, err := m.termaiCDNURL(ctx, data, mime)
		if err != nil {
			return mediaToolProviderFailed(cc, "objectdetection", err)
		}
		body, err := m.xtermGet(ctx, "/api/tools/object-detection", url.Values{"url": {link}}, maxMediaToolJSON)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("objectdetection: %w", err)
		}
		det, err := parseObjectDetection(body)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("objectdetection: %w", err)
		}
		img, err := m.downloadProviderImage(ctx, det.URL)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("objectdetection download: %w", err)
		}
		caption := m.redactKey(det.Caption())
		ctx = resultRefContext(ctx, "image", caption, "")
		if err := m.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, caption, img); err != nil {
			return mediaSendFailed(cc, "objectdetection send", err)
		}
		return nil
	}
}

// detectionResult mirrors v1's `{status, url, DetectedObjects[]}` body. The
// provider image URL is kept ONLY for the download; it is never echoed in the
// caption (it can carry the key), so Caption replaces it with a static label.
type detectionResult struct {
	Status  string
	URL     string
	Objects []detectedObject
	// Truncated reports that the provider sent more objects than
	// maxDetectionObjects; the caption says so instead of silently dropping them.
	Truncated bool
}

type detectedObject struct {
	Label  string
	Score  float64
	Bounds detectionBounds
}

type detectionBounds struct {
	X, Y, Width, Height float64
}

func parseObjectDetection(body []byte) (detectionResult, error) {
	var payload struct {
		Status  string `json:"status"`
		URL     string `json:"url"`
		Objects []struct {
			Label  string  `json:"Label"`
			Score  float64 `json:"Score"`
			Bounds struct {
				X      float64 `json:"X"`
				Y      float64 `json:"Y"`
				Width  float64 `json:"Width"`
				Height float64 `json:"Height"`
			} `json:"Bounds"`
		} `json:"DetectedObjects"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return detectionResult{}, fmt.Errorf("respons provider tidak valid: %w", err)
	}
	out := detectionResult{Status: boundLabel(payload.Status), URL: strings.TrimSpace(payload.URL)}
	if out.URL == "" {
		return detectionResult{}, errors.New("provider tidak mengembalikan URL gambar")
	}
	if len(payload.Objects) > maxDetectionObjects {
		out.Truncated = true
		payload.Objects = payload.Objects[:maxDetectionObjects]
	}
	for _, o := range payload.Objects {
		out.Objects = append(out.Objects, detectedObject{
			Label: boundLabel(o.Label),
			Score: o.Score,
			Bounds: detectionBounds{
				X: o.Bounds.X, Y: o.Bounds.Y, Width: o.Bounds.Width, Height: o.Bounds.Height,
			},
		})
	}
	return out, nil
}

// boundLabel caps a provider-provided label (v1 tools.js:829 rendered it raw).
func boundLabel(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxDetectionLabel {
		s = s[:maxDetectionLabel]
	}
	return s
}

// Caption renders v1 tools.js:824-836's status/object blocks. The provider image
// URL is deliberately omitted (it may carry the key); a static label stands in.
func (d detectionResult) Caption() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Status: %s\n", d.Status)
	b.WriteString("Image: (hasil deteksi)\n\n")
	for i, o := range d.Objects {
		fmt.Fprintf(&b, "Object %d:\n", i+1)
		fmt.Fprintf(&b, "  Label  : %s\n", o.Label)
		fmt.Fprintf(&b, "  Score  : %.2f%%\n", o.Score*100)
		b.WriteString("  Bounds :\n")
		fmt.Fprintf(&b, "    X     : %g\n", o.Bounds.X)
		fmt.Fprintf(&b, "    Y     : %g\n", o.Bounds.Y)
		fmt.Fprintf(&b, "    Width : %g\n", o.Bounds.Width)
		fmt.Fprintf(&b, "    Height: %g\n\n", o.Bounds.Height)
	}
	if d.Truncated {
		fmt.Fprintf(&b, "(objek lain dipotong, maks %d)\n", maxDetectionObjects)
	}
	return b.String()
}

// ── .img2prompt family (tools.js:327) ──────────────────────────────────────

const img2PromptUsage = "reply/attach gambar dengan caption `.img2prompt` biar gua bikin deskripsinya"

func (m *mediaToolsRegistry) img2PromptCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, mime, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: img2PromptUsage, accept: isImageKind, maxBytes: media.MaxMediaToolBytes,
			needProvider: true, validate: validateImageBytes,
		})
		if !ok {
			return err
		}
		link, err := m.termaiCDNURL(ctx, data, mime)
		if err != nil {
			return mediaToolProviderFailed(cc, "img2prompt", err)
		}
		body, err := m.xtermGet(ctx, "/api/img2txt/instant-describe", url.Values{"url": {link}}, maxMediaToolJSON)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("img2prompt: %w", err)
		}
		prompt, err := parseImg2Prompt(body)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("img2prompt: %w", err)
		}
		prompt = m.redactKey(prompt)
		if _, ok := boundReply(prompt); !ok {
			cc.MarkMediaFailed()
			return fmt.Errorf("img2prompt: deskripsi provider terlalu panjang (%d byte)", len(prompt))
		}
		ctx = resultRefContext(ctx, "vision_analysis", prompt, "")
		if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, prompt); err != nil {
			return mediaSendFailed(cc, "img2prompt reply", err)
		}
		cc.MarkEffect()
		return nil
	}
}

// parseImg2Prompt reads v1's top-level `{prompt}` field.
func parseImg2Prompt(body []byte) (string, error) {
	var payload struct {
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("respons provider tidak valid: %w", err)
	}
	prompt := strings.TrimSpace(payload.Prompt)
	if prompt == "" {
		return "", errors.New("provider tidak mengembalikan deskripsi")
	}
	return prompt, nil
}

// ── .whatmusic family (tools.js:554 + services/media/musixsearch.js) ───────

const whatMusicUsage = "reply/attach audio dengan caption `.whatmusic` biar gua tebak lagunya"

func (m *mediaToolsRegistry) whatMusicCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, _, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: whatMusicUsage, accept: isAudioKind, maxBytes: media.MaxMediaToolBytes,
			needProvider: true, validate: validateAudioInput,
		})
		if !ok {
			return err
		}
		base, key, _ := m.u.xterm()
		body, err := m.postRaw(ctx, base+"/api/audioProcessing/whatmusic?key="+url.QueryEscape(key), data, maxMediaToolJSON)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("whatmusic: %w", err)
		}
		title, err := parseWhatMusic(body)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("whatmusic: %w", err)
		}
		title = m.redactKey(title)
		if _, ok := boundReply(title); !ok {
			cc.MarkMediaFailed()
			return fmt.Errorf("whatmusic: judul provider terlalu panjang (%d byte)", len(title))
		}
		ctx = resultRefContext(ctx, "audio_analysis", title, "")
		if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, title); err != nil {
			return mediaSendFailed(cc, "whatmusic reply", err)
		}
		cc.MarkEffect()
		return nil
	}
}

// parseWhatMusic reads v1's `{data:{artists,title}}` body. A present `data`
// without either field is v1's "Gatau deh" outcome, not an error.
func parseWhatMusic(body []byte) (string, error) {
	var payload struct {
		Data *struct {
			Artists string `json:"artists"`
			Title   string `json:"title"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("respons provider tidak valid: %w", err)
	}
	if payload.Data == nil {
		return "Gatau deh", nil
	}
	var parts []string
	if a := strings.TrimSpace(payload.Data.Artists); a != "" {
		parts = append(parts, a)
	}
	if t := strings.TrimSpace(payload.Data.Title); t != "" {
		parts = append(parts, t)
	}
	if len(parts) == 0 {
		return "Gatau deh", nil
	}
	return strings.Join(parts, ", "), nil
}

// ── .transcribe family (tools.js:582 + services/media/transcribe.js) ───────

const transcribeUsage = "reply/attach audio dengan caption `.transcribe` biar gua ubah jadi teks"

func (m *mediaToolsRegistry) transcribeCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, _, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: transcribeUsage, accept: isAudioKind, maxBytes: media.MaxMediaToolBytes,
			needProvider: true, validate: validateAudioInput,
		})
		if !ok {
			return err
		}
		base, key, _ := m.u.xterm()
		body, err := m.postRaw(ctx, base+"/api/audioProcessing/transcribe?key="+url.QueryEscape(key), data, maxMediaToolJSON)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("transcribe: %w", err)
		}
		text, err := parseTranscribe(body)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("transcribe: %w", err)
		}
		text = m.redactKey(text)
		if _, ok := boundReply(text); !ok {
			cc.MarkMediaFailed()
			return fmt.Errorf("transcribe: transkrip provider terlalu panjang (%d byte)", len(text))
		}
		ctx = resultRefContext(ctx, "audio_analysis", text, "")
		if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text); err != nil {
			return mediaSendFailed(cc, "transcribe reply", err)
		}
		cc.MarkEffect()
		return nil
	}
}

// parseTranscribe accepts v1's three shapes: a bare string, `{text}`, or
// `{result}`/`{transcript}` at the top level or inside ONE `data` object
// (services/media/transcribe.js:28-34 normalizes `result?.data ?? result`).
// Nesting is bounded to maxTranscribeDepth so a hostile body cannot drive
// unbounded recursion/allocations; past the bound it fails closed.
func parseTranscribe(body []byte) (string, error) {
	return parseTranscribeDepth(body, 0)
}

const maxTranscribeDepth = 8

func parseTranscribeDepth(body []byte, depth int) (string, error) {
	if depth > maxTranscribeDepth {
		return "", errors.New("respons provider terlalu bersarang")
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return "", errors.New("respons provider kosong")
	}
	var asString string
	if json.Unmarshal(trimmed, &asString) == nil {
		if s := strings.TrimSpace(asString); s != "" {
			return s, nil
		}
		return "", errors.New("provider tidak mengembalikan transkrip")
	}
	var envelope struct {
		Text       string          `json:"text"`
		Result     string          `json:"result"`
		Transcript string          `json:"transcript"`
		Data       json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &envelope); err != nil {
		return "", fmt.Errorf("respons provider tidak valid: %w", err)
	}
	for _, candidate := range []string{envelope.Text, envelope.Result, envelope.Transcript} {
		if s := strings.TrimSpace(candidate); s != "" {
			return s, nil
		}
	}
	if len(envelope.Data) > 0 && string(envelope.Data) != "null" {
		return parseTranscribeDepth(envelope.Data, depth+1)
	}
	return "", errors.New("provider tidak mengembalikan transkrip")
}

// ── .iqc / .iqc-wa (maker.js:746) ──────────────────────────────────────────

const iqcUsage = "`.iqc <teks>` atau `.iqc <teks> --timestamp=19:00`"

func (m *mediaToolsRegistry) iqcCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		text, timestamp, err := splitIQCArgs(cc.Envelope.RawArgs, cc.Envelope.Command)
		if err != nil {
			return err
		}
		return m.deps.iosQuoteSticker(ctx, cc, text, timestamp)
	}
}

// splitIQCArgs parses `text --timestamp=HH:MM` without requiring text: an empty
// text is allowed only so a reply can supply the content (iosQuoteSticker
// enforces text-or-reply). The timestamp must be HH:MM when given, otherwise
// the WIB clock is used.
func splitIQCArgs(raw, cmd string) (text, timestamp string, err error) {
	text = strings.TrimSpace(strings.SplitN(raw, "--", 2)[0])
	if len(text) > maxMediaToolText {
		return "", "", &dispatch.UsageError{Message: "teksnya kepanjangan, maks " + strconv.Itoa(maxMediaToolText) + " karakter"}
	}
	if idx := strings.Index(raw, "--timestamp="); idx >= 0 {
		after := raw[idx+len("--timestamp="):]
		timestamp = strings.TrimSpace(strings.SplitN(after, "--", 2)[0])
	}
	if timestamp != "" && !hhmmRe.MatchString(timestamp) {
		return "", "", &dispatch.UsageError{Message: "format timestamp harus HH:MM, contoh `." + cmd + " halo --timestamp=19:00`"}
	}
	if timestamp == "" {
		timestamp = time.Now().In(wibZone).Format("15:04")
	}
	return text, timestamp, nil
}

// parseIQCArgs keeps the non-reply contract: text is mandatory.
func parseIQCArgs(raw, cmd string) (text, timestamp string, err error) {
	text, timestamp, err = splitIQCArgs(raw, cmd)
	if err != nil {
		return "", "", err
	}
	if text == "" {
		return "", "", &dispatch.UsageError{Message: "`." + cmd + " <teks>` atau `." + cmd + " <teks> --timestamp=19:00`"}
	}
	return text, timestamp, nil
}

// wibZone is the fixed +7 offset used by v1's Asia/Jakarta formatter. WIB has
// no DST, so a fixed zone is exact and needs no tzdata.
var wibZone = time.FixedZone("WIB", 7*60*60)

// ── .ngl / .fake-ngl (maker.js:788) ────────────────────────────────────────

const nglUsage = "`.ngl <teks>` atau `.ngl <teks> --backgroundColor=dark --emoji=whatsapp`"

func (m *mediaToolsRegistry) nglCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		text, emoji, background, err := parseNGLArgs(env.RawArgs)
		if err != nil {
			return err
		}
		if cc.Reply == nil || m.deps.Media == nil {
			return &dispatch.UsageError{Message: "adapter media belum siap - butuh koneksi WA aktif"}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, _, configured := m.u.xterm(); !configured {
			return &dispatch.UsageError{Message: mediaToolsUnavailableHint}
		}
		body, err := m.xtermGet(ctx, "/api/maker/ngl", url.Values{
			"text": {text}, "emojiType": {emoji}, "backgroundColor": {background},
		}, media.MaxMediaToolBytes)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("ngl: %w", err)
		}
		if err := validateImageBytes(body); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("ngl: %w", err)
		}
		if err := m.deps.Media.SendImage(ctx, env.ChatJID, env.MessageID, "", body); err != nil {
			return mediaSendFailed(cc, "ngl send", err)
		}
		return nil
	}
}

// parseNGLArgs splits v1's `text --emoji=... --backgroundColor=...` shape. Text
// is required and bounded (refused, never truncated). v1 has no allowlist for
// the two flags, so values are passed through but byte-bounded; nothing is
// invented.
func parseNGLArgs(raw string) (text, emoji, background string, err error) {
	text = strings.TrimSpace(strings.SplitN(raw, "--", 2)[0])
	if text == "" {
		return "", "", "", &dispatch.UsageError{Message: nglUsage}
	}
	if len(text) > maxMediaToolText {
		return "", "", "", &dispatch.UsageError{Message: "teksnya kepanjangan, maks " + strconv.Itoa(maxMediaToolText) + " karakter"}
	}
	emoji = flagValue(raw, "--emoji=", "ios")
	background = flagValue(raw, "--backgroundColor=", "light")
	if len(emoji) > 64 || len(background) > 64 {
		return "", "", "", &dispatch.UsageError{Message: "opsi NGL terlalu panjang"}
	}
	return text, emoji, background, nil
}

// flagValue reads `--name=value` up to the next `--` (v1's split shape).
func flagValue(raw, prefix, def string) string {
	idx := strings.Index(raw, prefix)
	if idx < 0 {
		return def
	}
	after := raw[idx+len(prefix):]
	if v := strings.TrimSpace(strings.SplitN(after, "--", 2)[0]); v != "" {
		return v
	}
	return def
}

// ── .brat / .bratv families (maker.js:736,821) ─────────────────────────────

const bratUsage = "`.brat <teks>` atau `.brat <teks> --emoji=whatsapp`"
const bratvUsage = "`.bratvid <teks>` atau `.bratvid <teks> --emoji=whatsapp`"

func (m *mediaToolsRegistry) bratCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		text, emoji, hd, err := parseBratArgs(env.RawArgs, env.Command, bratUsage)
		if err != nil {
			return err
		}
		if cc.Reply == nil || m.deps.Media == nil {
			return &dispatch.UsageError{Message: "adapter media belum siap - butuh koneksi WA aktif"}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, _, configured := m.u.xterm(); !configured {
			return &dispatch.UsageError{Message: mediaToolsUnavailableHint}
		}
		body, err := m.xtermGet(ctx, "/api/maker/brat", url.Values{
			"text": {text}, "emojiType": {emoji}, "hd": {strconv.FormatBool(hd)},
		}, media.MaxMediaToolBytes)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("brat: %w", err)
		}
		if len(body) == 0 {
			cc.MarkMediaFailed()
			return errors.New("brat: provider mengembalikan body kosong")
		}
		webp, _, err := ffmpeg.ConvertToSticker(ctx, body, stickerInputIsAnimated(body), m.deps.stickerMetadata())
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("brat sticker: %w", err)
		}
		if err := m.deps.Media.SendSticker(ctx, env.ChatJID, env.MessageID, webp); err != nil {
			return mediaSendFailed(cc, "brat send", err)
		}
		return nil
	}
}

func (m *mediaToolsRegistry) bratvCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		text, emoji, hd, err := parseBratvArgs(env.RawArgs, env.Command)
		if err != nil {
			return err
		}
		if cc.Reply == nil || m.deps.Media == nil {
			return &dispatch.UsageError{Message: "adapter media belum siap - butuh koneksi WA aktif"}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, _, configured := m.u.xterm(); !configured {
			return &dispatch.UsageError{Message: mediaToolsUnavailableHint}
		}
		body, err := m.xtermGet(ctx, "/api/maker/brat-animate", url.Values{
			"text": {text}, "emojiType": {emoji}, "hd": {strconv.FormatBool(hd)},
		}, media.MaxMediaToolBytes)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("bratv: %w", err)
		}
		if len(body) == 0 {
			cc.MarkMediaFailed()
			return errors.New("bratv: provider mengembalikan body kosong")
		}
		isVideo := stickerInputIsAnimated(body)
		webp, _, err := ffmpeg.ConvertToSticker(ctx, body, isVideo, m.deps.stickerMetadata())
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("bratv sticker: %w", err)
		}
		if err := m.deps.Media.SendSticker(ctx, env.ChatJID, env.MessageID, webp); err != nil {
			return mediaSendFailed(cc, "bratv send", err)
		}
		return nil
	}
}

// parseBratvArgs splits v1's `text --emoji=...` shape; `hd` is true when the
// TYPED command contains "hd" (v1 `cht.cmd.includes("hd")`, i.e. .bratvidhd).
// Text is required and bounded (refused, never truncated).
func parseBratvArgs(raw, cmd string) (text, emoji string, hd bool, err error) {
	return parseBratArgs(raw, cmd, bratvUsage)
}

func parseBratArgs(raw, cmd, usage string) (text, emoji string, hd bool, err error) {
	text = strings.TrimSpace(strings.SplitN(raw, "--", 2)[0])
	if text == "" {
		return "", "", false, &dispatch.UsageError{Message: usage}
	}
	if len(text) > maxMediaToolText {
		return "", "", false, &dispatch.UsageError{Message: "teksnya kepanjangan, maks " + strconv.Itoa(maxMediaToolText) + " karakter"}
	}
	emoji = flagValue(raw, "--emoji=", "ios")
	if len(emoji) > 64 {
		return "", "", false, &dispatch.UsageError{Message: "opsi emoji terlalu panjang"}
	}
	hd = strings.Contains(strings.ToLower(cmd), "hd")
	return text, emoji, hd, nil
}

// stickerInputIsAnimated classifies the provider body: a GIF or a video goes
// through the animated ladder, everything else (static WebP/PNG) the still one.
func stickerInputIsAnimated(data []byte) bool {
	ct := http.DetectContentType(data)
	return ct == "image/gif" || strings.HasPrefix(ct, "video/")
}

// ── .pinkgreen (maker.js:903) ──────────────────────────────────────────────

const pinkGreenUsage = "reply/attach gambar dengan caption `.pinkgreen`"

func (m *mediaToolsRegistry) pinkGreenCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, _, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: pinkGreenUsage, accept: isImageKind, maxBytes: media.MaxMediaToolBytes,
			needProvider: false, validate: validateImageBytes,
		})
		if !ok {
			return err
		}
		apply := m.applyFilter
		if apply == nil {
			runner := relay.NewFilterRunner()
			if !runner.Available() {
				cc.MarkMediaFailed()
				return errors.New("pinkgreen: ffmpeg tidak tersedia di host ini")
			}
			apply = runner.ApplyFilter
		}
		out, err := apply(ctx, data, relay.PinkGreenVF)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("pinkgreen: %w", err)
		}
		// Full bounded decode, not just a 3-byte magic check: a truncated or
		// crafted JPEG must not reach the send path.
		if err := validateImageBytes(out); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("pinkgreen: %w", err)
		}
		if err := m.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, "", out); err != nil {
			return mediaSendFailed(cc, "pinkgreen send", err)
		}
		return nil
	}
}

// ── small helpers ──────────────────────────────────────────────────────────

// mediaSendFailed preserves the real outbound cause while recording the
// media-failure contract: the dispatcher refunds with the media ratio and the
// caller keeps errors.Is/As. Used after provider work has already succeeded.
func mediaSendFailed(cc *dispatch.CommandContext, op string, err error) error {
	cc.MarkMediaFailed()
	return fmt.Errorf("%s: %w", op, err)
}

// mediaToolProviderFailed keeps a no-work provider miss (an unconfigured CDN
// key) a *dispatch.UsageError — one hint, full refund, no failure bubble — and
// marks only real provider/transport failures as media failures.
func mediaToolProviderFailed(cc *dispatch.CommandContext, op string, err error) error {
	var usage *dispatch.UsageError
	if errors.As(err, &usage) {
		return err
	}
	cc.MarkMediaFailed()
	return fmt.Errorf("%s: %w", op, err)
}

// redactKey removes the configured XTerm provider key — raw and url-escaped —
// from any provider-derived text before it is rendered, so an echo of the key
// can never reach the user. It delegates to the shared redactor.
func (m *mediaToolsRegistry) redactKey(text string) string {
	if m == nil || m.u == nil || text == "" {
		return text
	}
	_, key, ok := m.u.xterm()
	if !ok {
		return text
	}
	return redactKey(text, key)
}

// boundReply reports whether one provider-derived text reply fits the outbound
// cap; an over-cap reply is refused by the caller (never silently truncated).
func boundReply(s string) (string, bool) {
	if len(s) > maxMediaToolReplyText {
		return "", false
	}
	return s, true
}

// isPublicHTTPURL is the cheap scheme/host pre-check; the fetch seam re-validates
// the host and pins every resolved address.
func isPublicHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

// validatePublicToolURL is the pre-flight SSRF guard for the POST seam: the
// same ai/tools check the GET seam performs, so a keyed POST can never reach a
// private address or a URL carrying credentials.
func validatePublicToolURL(ctx context.Context, lookup tools.LookupFunc, raw string) (string, error) {
	if !isPublicHTTPURL(raw) {
		return "", errors.New("URL provider tidak valid")
	}
	parsed, err := tools.ValidatePublicURL(ctx, raw, lookup)
	if err != nil {
		return "", sanitizeFetchError(err)
	}
	return parsed.String(), nil
}
