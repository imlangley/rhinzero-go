// media_tools_cmds.go — the remaining v1 tools.js/maker.js media-tool family:
//
//	.remini/.hd                        (tools.js:218)  RhinAPI /v1/ai/image-edit style=remini
//	.enhance/.upscale                  (tools.js:359)  RhinAPI /v1/ai/image-edit style=enhance
//	.vhd/.videoenhance/.videohd/...    (tools.js:446)  RhinAPI /v1/ai/video-enhance
//	.removebg/.rbg/.rmbg               (tools.js:760)  RhinAPI /v1/ai/image-edit style=removebg
//	.objectdetection                   (tools.js:794)  RhinAPI /v1/ai/detect mode=object
//	.img2prompt/...                    (tools.js:327)  RhinAPI /v1/ai/image-text mode=prompt
//	.whatmusic/...                     (tools.js:554)  RhinAPI /v1/ai/audio mode=whatmusic
//	.transcribe/...                    (tools.js:582)  RhinAPI /v1/ai/audio mode=transcribe
//	.iqc/.iqc-wa                       (maker.js:746)  local sticker renderer
//	.ngl/.fake-ngl                     (maker.js:788)  RhinAPI /v1/maker/chat style=ngl
//	.brat/.bratv families              (maker.js:821)  RhinAPI /v1/maker/brat
//	.pinkgreen                         (maker.js:903)  pure ffmpeg -vf, no key
//
// Migrated routes call the shared RhinAPI client; image staging still uses
// utilRegistry.upload (RhinAPI tools.tourl). Legacy parser helpers remain for
// the parser/benchmark tests only.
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
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	ffmpeg "github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/media/relay"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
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
	// RhinAPI service input bounds mirrored locally so bad input is a usage miss
	// before any upload/POST. Video keeps the 100 MB WA inbound gate above and
	// rejects bytes over this service cap after download.
	rhinAPIAudioMaxInput        = 16 << 20
	rhinAPIVideoEnhanceMaxInput = 64 << 20
	rhinAPIMakerChatMaxText     = 500
	rhinAPIMakerBratMaxText     = 200
	rhinAPIMakerOptionMaxLen    = 16
)

// mediaToolsUnavailableHint is the regular-member copy when the RhinAPI or
// maker provider is not configured. It names the feature, never the env variable.
const mediaToolsUnavailableHint = "fitur ini belum aktif nih, bilang owner ya buat ngaktifinnya"

// MediaTooLargeError is the WA adapter's typed oversize rejection: Size is the
// declared FileLength or the fetched byte count, Cap the kind's inbound bound.
// It aliases the shared media.SizeError, so Error() keeps the adapter's text and
// the dispatcher's wrap while callers classify with errors.As instead of a
// string match.
type MediaTooLargeError = media.SizeError

// canonicalTextResult is the subset of RhinAPI's canonical text-shaped data
// envelope this family decodes (ai.detect, ai.image-text, ai.audio).
type canonicalTextResult struct {
	Title    string              `json:"title"`
	Artist   string              `json:"artist"`
	Text     string              `json:"text"`
	Mode     string              `json:"mode"`
	Status   string              `json:"status"`
	ImageURL string              `json:"image_url"`
	Items    []canonicalTextItem `json:"items"`
}

type canonicalTextItem struct {
	Label  string               `json:"label"`
	Score  float64              `json:"score"`
	Bounds *canonicalTextBounds `json:"bounds"`
}

// canonicalTextBounds keeps absent coordinates nil; they are never rendered as 0.
type canonicalTextBounds struct {
	X      *float64 `json:"x"`
	Y      *float64 `json:"y"`
	Width  *float64 `json:"width"`
	Height *float64 `json:"height"`
}

// hhmmRe validates an explicit `.iqc ... --timestamp=HH:MM` value.
var hhmmRe = regexp.MustCompile(`^\d{2}:\d{2}$`)

// enhanceModes is v1 tools.js:378-388 — the exact accepted `type` values.
var enhanceModes = map[string]struct{}{
	"phox2": {}, "phox4": {}, "anix2": {}, "anix4": {},
	"stdx2": {}, "stdx4": {}, "cf": {}, "text": {},
}

// enhanceInfo is the v1 locale id.js:448 help block for the enhance list mode.
func enhanceInfo(prefix string) string {
	return "*mode enhance*\n\n" +
		"- foto: `phox2`, `phox4`\n" +
		"- anime: `anix2`, `anix4`\n" +
		"- standar: `stdx2`, `stdx4`\n" +
		"- wajah: `cf`\n" +
		"- teks: `text`\n\n" +
		"contoh: " + uiCommand(prefix+"enhance phox4")
}

var (
	imageAcceptRe = regexp.MustCompile(`(?i)^image/`)
)

// mediaToolsRegistry is the command provider. It embeds the util registry so
// the RhinAPI uploader and filter runner are shared with the utility family.
type mediaToolsRegistry struct {
	u    *utilRegistry
	deps *Deps

	videoEnhanceLimit time.Duration

	// applyFilter runs one ffmpeg -vf pass; nil → the real relay runner. Tests
	// replace it so .pinkgreen needs no ffmpeg binary.
	applyFilter func(ctx context.Context, src []byte, vf string) ([]byte, error)
}

func newMediaToolsRegistry(deps *Deps) *mediaToolsRegistry {
	return &mediaToolsRegistry{
		u:                 &utilRegistry{deps: deps, ud: newUtilDeps(deps)},
		deps:              deps,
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
// kinds, the byte cap and whether RhinAPI is required (false only for the local
// `.pinkgreen` filter). It is the minimal common boundary every route runs
// BEFORE any download, HTTP request or CLI process.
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
	maxBytes int64
	// needRhinAPI gates migrated routes on the shared RhinAPI client before
	// any download or provider work.
	needRhinAPI bool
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
	if in.needRhinAPI {
		if _, err := m.rhinAPIClient(); err != nil {
			return nil, "", false, err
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

// rhinAPIClient returns the shared RhinAPI client or a single usage hint when
// the service is not configured. Migrated routes call this before any download.
func (m *mediaToolsRegistry) rhinAPIClient() (*rhinapi.Client, error) {
	if m == nil || m.deps == nil || m.deps.RhinAPI == nil {
		return nil, &dispatch.UsageError{Message: mediaToolsUnavailableHint}
	}
	return m.deps.RhinAPI, nil
}

// termaiCDNURL stages media through the shared RhinAPI tools.tourl uploader
// (utilRegistry.upload) and returns the public URL the image tools need.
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

// menuPrefixFor reads the invoking prefix from an optional command context.
func menuPrefixFor(cc *dispatch.CommandContext) string {
	if cc == nil {
		return ""
	}
	return menuPrefix(cc.Envelope.Prefix)
}

// ── .remini / .hd (tools.js:218) ────────────────────────────────────────────

func reminiUsage(prefix string) string {
	return "reply/attach gambar dengan caption " + uiCommand(prefix+"remini") + " biar gua naikin kualitasnya"
}

func (m *mediaToolsRegistry) reminiCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, mime, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: reminiUsage(menuPrefixFor(cc)), accept: isImageKind, maxBytes: media.MaxMediaToolBytes,
			needRhinAPI: true, validate: validateImageBytes,
		})
		if !ok {
			return err
		}
		link, err := m.termaiCDNURL(ctx, data, mime)
		if err != nil {
			return mediaToolProviderFailed(cc, "remini", err)
		}
		cc.MarkNoRetry()
		out, meta, err := m.deps.RhinAPI.GetBinary(ctx, "/v1/ai/image-edit", url.Values{
			"image_url": {link}, "style": {"remini"},
		}, media.MaxMediaToolBytes)
		if err != nil {
			cc.MarkMediaFailed()
			return providerFailureNote(fmt.Errorf("remini: %w", err))
		}
		if err := validateImageBytes(out.Data); err != nil {
			cc.MarkMediaFailed()
			return providerFailureNote(fmt.Errorf("remini: %w", err))
		}
		caption := ""
		if meta.ProcessingTime != "" {
			caption = "Response Time: " + m.redactKey(meta.ProcessingTime)
		}
		if err := m.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, caption, out.Data); err != nil {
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

func enhanceUsage(prefix string) string {
	return "reply/attach gambar dengan caption " + uiCommand(prefix+"enhance [mode]") + " (default stdx4)"
}

func (m *mediaToolsRegistry) enhanceCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefixFor(cc)
		mode, modeErr := parseEnhanceMode(cc.Envelope.RawArgs, prefix)
		if modeErr != nil {
			return modeErr
		}
		if mode == "list" {
			return &dispatch.UsageError{Message: enhanceInfo(prefix)}
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		data, mime, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: enhanceUsage(prefix), accept: isImageKind, maxBytes: media.MaxMediaToolBytes,
			needRhinAPI: true, validate: validateImageBytes,
		})
		if !ok {
			return err
		}
		link, err := m.termaiCDNURL(ctx, data, mime)
		if err != nil {
			return mediaToolProviderFailed(cc, "enhance", err)
		}
		cc.MarkNoRetry()
		out, _, err := m.deps.RhinAPI.GetBinary(ctx, "/v1/ai/image-edit", url.Values{
			"image_url": {link}, "style": {"enhance"}, "enhance_type": {mode},
		}, media.MaxMediaToolBytes)
		if err != nil {
			cc.MarkMediaFailed()
			return providerFailureNote(fmt.Errorf("enhance: %w", err))
		}
		if err := validateImageBytes(out.Data); err != nil {
			cc.MarkMediaFailed()
			return providerFailureNote(fmt.Errorf("enhance: %w", err))
		}
		if err := m.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, "", out.Data); err != nil {
			return mediaSendFailed(cc, "enhance send", err)
		}
		return nil
	}
}

// parseEnhanceMode validates the optional mode word (v1 tools.js:374-391).
// "list" is a help request; an unknown word is a usage error carrying the mode
// list, exactly like v1's "Type tidak ada!" reply.
func parseEnhanceMode(raw string, prefixes ...string) (string, error) {
	prefix := ""
	if len(prefixes) > 0 {
		prefix = menuPrefix(prefixes[0])
	}
	mode := strings.ToLower(strings.TrimSpace(raw))
	if mode == "" {
		return "stdx4", nil
	}
	if mode == "list" {
		return "list", nil
	}
	if _, ok := enhanceModes[mode]; !ok {
		return "", &dispatch.UsageError{Message: "mode-nya ga ada nih, cek pilihannya ya\n\n" + enhanceInfo(prefix)}
	}
	return mode, nil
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

// videoEnhanceOversizeTail renders the shared trim advice for one over-cap input.
func videoEnhanceOversizeTail(prefix, cmd string) string {
	return " kompres atau potong dulu, lalu kirim/reply ulang pakai " + uiCommand(menuPrefix(prefix)+cmd) + "."
}

// videoEnhanceServiceOversizeHint names the RhinAPI video-enhance upload cap.
func videoEnhanceServiceOversizeHint(prefix, cmd string, size uint64) string {
	return media.SizeHint(size, rhinAPIVideoEnhanceMaxInput) + videoEnhanceOversizeTail(prefix, cmd)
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
			needRhinAPI: true, validate: validateVideoInput, metaMaxBytes: MaxInboundVideoBytes,
			oversizeHint: oversize, invalidHint: invalid, downloadNote: downloadNote,
		})
		if !ok {
			return err
		}
		if int64(len(data)) > rhinAPIVideoEnhanceMaxInput {
			return &dispatch.UsageError{Message: videoEnhanceServiceOversizeHint(cc.Envelope.Prefix, cc.Envelope.Command, uint64(len(data)))}
		}
		serviceCtx, cancel := context.WithTimeout(ctx, m.videoEnhanceLimit)
		defer cancel()
		cc.MarkNoRetry()
		out, _, postErr := m.deps.RhinAPI.PostBinary(serviceCtx, "/v1/ai/video-enhance", nil,
			data, rhinAPIVideoEnhanceMaxInput, media.MaxDownloadBytes)
		if postErr != nil {
			cc.MarkMediaFailed()
			if serviceCtx.Err() != nil {
				cause := fmt.Errorf("video enhance: %w", serviceCtx.Err())
				if errors.Is(serviceCtx.Err(), context.DeadlineExceeded) {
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
		video := out.Data
		if ct := http.DetectContentType(video); !strings.HasPrefix(ct, "video/") {
			cc.MarkMediaFailed()
			return videoEnhanceFailureNote(
				"hasil enhance-nya bukan video nih, coba lagi bentar ya.",
				fmt.Errorf("video enhance: hasil bukan video (content-type %q)", ct))
		}
		if err := m.deps.Media.SendVideo(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, "nih, coba bandingin sama yang tadi 👀", video); err != nil {
			return mediaSendFailed(cc, "video enhance send", err)
		}
		return nil
	}
}

const videoEnhanceTimeoutNote = "prosesnya kelamaan nih, coba video yang lebih pendek ya."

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
	var apiErr *rhinapi.Error
	if errors.As(postErr, &apiErr) && apiErr.Status == 524 {
		note = relay.HumanizeEnhanceError("cloudflare 524")
	}
	return videoEnhanceFailureNote(note, wrapped)
}

// ── .removebg / .rbg / .rmbg (tools.js:760) ────────────────────────────────

func removeBgUsage(prefix string) string {
	return "reply/attach gambar dengan caption " + uiCommand(prefix+"removebg") + " biar background-nya gua hapus"
}

func (m *mediaToolsRegistry) removeBgCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, mime, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: removeBgUsage(menuPrefixFor(cc)), accept: isImageKind, maxBytes: media.MaxMediaToolBytes,
			needRhinAPI: true, validate: validateImageBytes,
		})
		if !ok {
			return err
		}
		link, err := m.termaiCDNURL(ctx, data, mime)
		if err != nil {
			return mediaToolProviderFailed(cc, "removebg", err)
		}
		cc.MarkNoRetry()
		out, _, err := m.deps.RhinAPI.GetBinary(ctx, "/v1/ai/image-edit", url.Values{
			"image_url": {link}, "style": {"removebg"},
		}, media.MaxMediaToolBytes)
		if err != nil {
			cc.MarkMediaFailed()
			return providerFailureNote(fmt.Errorf("removebg: %w", err))
		}
		if err := validateImageBytes(out.Data); err != nil {
			cc.MarkMediaFailed()
			return providerFailureNote(fmt.Errorf("removebg: %w", err))
		}
		if err := m.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, "", out.Data); err != nil {
			return mediaSendFailed(cc, "removebg send", err)
		}
		return nil
	}
}

// ── .objectdetection (tools.js:794) ────────────────────────────────────────

func objectDetectionUsage(prefix string) string {
	return "reply/attach gambar dengan caption " + uiCommand(prefix+"objectdetection") + " biar gua deteksi objeknya"
}

func (m *mediaToolsRegistry) objectDetectionCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, mime, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: objectDetectionUsage(menuPrefixFor(cc)), accept: isImageKind, maxBytes: media.MaxMediaToolBytes,
			needRhinAPI: true, validate: validateImageBytes,
		})
		if !ok {
			return err
		}
		link, err := m.termaiCDNURL(ctx, data, mime)
		if err != nil {
			return mediaToolProviderFailed(cc, "objectdetection", err)
		}
		cc.MarkNoRetry()
		var out canonicalTextResult
		if _, err := m.deps.RhinAPI.Get(ctx, "/v1/ai/detect", url.Values{
			"image_url": {link}, "mode": {"object"},
		}, maxMediaToolJSON, &out); err != nil {
			cc.MarkMediaFailed()
			return providerFailureNote(fmt.Errorf("objectdetection: %w", err))
		}
		det, err := detectionFromCanonical(out)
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

// detectionResult mirrors the canonical ai.detect object result plus the
// annotated image URL. The URL is kept ONLY for the guarded download; the
// caption replaces it with a static label so a provider key can never echo.
type detectionResult struct {
	Status  string
	URL     string
	Objects []detectedObject
	// Truncated reports that the service sent more objects than
	// maxDetectionObjects; the caption says so instead of silently dropping them.
	Truncated bool
}

type detectedObject struct {
	Label  string
	Score  float64
	Bounds *detectionBounds
}

// detectionBounds keeps only coordinates actually reported by the service;
// absent coordinates stay nil and are omitted from the caption (never printed as 0).
type detectionBounds struct {
	X, Y, Width, Height *float64
}

func detectionFromCanonical(out canonicalTextResult) (detectionResult, error) {
	imageURL := strings.TrimSpace(out.ImageURL)
	if imageURL == "" {
		return detectionResult{}, errors.New("provider tidak mengembalikan URL gambar")
	}
	det := detectionResult{Status: boundLabel(out.Status), URL: imageURL}
	items := out.Items
	if len(items) > maxDetectionObjects {
		det.Truncated = true
		items = items[:maxDetectionObjects]
	}
	for _, item := range items {
		det.Objects = append(det.Objects, detectedObject{
			Label:  boundLabel(item.Label),
			Score:  item.Score,
			Bounds: detectionBoundsFromCanonical(item.Bounds),
		})
	}
	return det, nil
}

func detectionBoundsFromCanonical(b *canonicalTextBounds) *detectionBounds {
	if b == nil {
		return nil
	}
	out := &detectionBounds{X: b.X, Y: b.Y, Width: b.Width, Height: b.Height}
	if out.X == nil && out.Y == nil && out.Width == nil && out.Height == nil {
		return nil
	}
	return out
}

// parseObjectDetection reads the legacy `{status, url, DetectedObjects[]}` body
// for parser coverage only; the live handler consumes the canonical ai.detect
// TextResult via detectionFromCanonical.
func parseObjectDetection(body []byte) (detectionResult, error) {
	var payload struct {
		Status  string `json:"status"`
		URL     string `json:"url"`
		Objects []struct {
			Label  string  `json:"Label"`
			Score  float64 `json:"Score"`
			Bounds *struct {
				X      *float64 `json:"X"`
				Y      *float64 `json:"Y"`
				Width  *float64 `json:"Width"`
				Height *float64 `json:"Height"`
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
		var bounds *detectionBounds
		if o.Bounds != nil {
			bounds = &detectionBounds{
				X: o.Bounds.X, Y: o.Bounds.Y, Width: o.Bounds.Width, Height: o.Bounds.Height,
			}
			if bounds.X == nil && bounds.Y == nil && bounds.Width == nil && bounds.Height == nil {
				bounds = nil
			}
		}
		out.Objects = append(out.Objects, detectedObject{
			Label: boundLabel(o.Label), Score: o.Score, Bounds: bounds,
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
// Missing bounds coordinates are omitted rather than rendered as 0.
func (d detectionResult) Caption() string {
	rows := []string{uiFact("hasil", strings.ToLower(d.Status))}
	for i, o := range d.Objects {
		rows = append(rows, uiBold(fmt.Sprintf("objek %d", i+1)),
			uiFact("nama", o.Label), uiFact("cocok", fmt.Sprintf("%.2f%%", o.Score*100)))
		if o.Bounds != nil {
			bounds := []string{}
			if o.Bounds.X != nil {
				bounds = append(bounds, fmt.Sprintf("x %g", *o.Bounds.X))
			}
			if o.Bounds.Y != nil {
				bounds = append(bounds, fmt.Sprintf("y %g", *o.Bounds.Y))
			}
			if o.Bounds.Width != nil {
				bounds = append(bounds, fmt.Sprintf("lebar %g", *o.Bounds.Width))
			}
			if o.Bounds.Height != nil {
				bounds = append(bounds, fmt.Sprintf("tinggi %g", *o.Bounds.Height))
			}
			rows = append(rows, uiFact("posisi", strings.Join(bounds, ", ")))
		}
	}
	if d.Truncated {
		rows = append(rows, uiNote(fmt.Sprintf("hasil lain ga ditampilin, maks %d objek ya", maxDetectionObjects)))
	}
	return uiCard("hasil deteksi", rows...)
}

// ── .img2prompt family (tools.js:327) ──────────────────────────────────────

func img2PromptUsage(prefix string) string {
	return "reply/attach gambar dengan caption " + uiCommand(prefix+"img2prompt") + " biar gua bikin deskripsinya"
}

func (m *mediaToolsRegistry) img2PromptCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, mime, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: img2PromptUsage(menuPrefixFor(cc)), accept: isImageKind, maxBytes: media.MaxMediaToolBytes,
			needRhinAPI: true, validate: validateImageBytes,
		})
		if !ok {
			return err
		}
		link, err := m.termaiCDNURL(ctx, data, mime)
		if err != nil {
			return mediaToolProviderFailed(cc, "img2prompt", err)
		}
		cc.MarkNoRetry()
		var out canonicalTextResult
		if _, err := m.deps.RhinAPI.Get(ctx, "/v1/ai/image-text", url.Values{
			"image_url": {link}, "mode": {"prompt"},
		}, maxMediaToolJSON, &out); err != nil {
			cc.MarkMediaFailed()
			return providerFailureNote(fmt.Errorf("img2prompt: %w", err))
		}
		prompt := strings.TrimSpace(out.Text)
		if prompt == "" {
			cc.MarkMediaFailed()
			return errors.New("img2prompt: layanan tidak mengembalikan deskripsi")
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

// ── .whatmusic family (tools.js:554 + services/media/musixsearch.js) ───────

func whatMusicUsage(prefix string) string {
	return "reply/attach audio dengan caption " + uiCommand(prefix+"whatmusic") + " biar gua tebak lagunya"
}

func (m *mediaToolsRegistry) whatMusicCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, _, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: whatMusicUsage(menuPrefixFor(cc)), accept: isAudioKind, maxBytes: rhinAPIAudioMaxInput,
			needRhinAPI: true, validate: validateAudioInput,
		})
		if !ok {
			return err
		}
		cc.MarkNoRetry()
		var out canonicalTextResult
		if _, err := m.deps.RhinAPI.Post(ctx, "/v1/ai/audio", url.Values{"mode": {"whatmusic"}},
			data, rhinAPIAudioMaxInput, maxMediaToolJSON, &out); err != nil {
			cc.MarkMediaFailed()
			return providerFailureNote(fmt.Errorf("whatmusic: %w", err))
		}
		title := whatMusicTitle(out.Artist, out.Title)
		if title == "" {
			cc.MarkMediaFailed()
			return &dispatch.FailureNote{
				Note:        "gua belum nangkep lagunya nih, kirim audio yang lebih jelas atau potongan yang lebih panjang ya",
				Err:         errors.New("whatmusic: layanan tidak mengembalikan judul"),
				ExplainNoop: true,
			}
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

// whatMusicTitle renders the canonical artist/title pair in the v1 order.
// Provider filler values ("Unknown") are dropped so an unrecognized audio
// yields an honest empty title instead of "Unknown, Unknown".
func whatMusicTitle(artist, title string) string {
	var parts []string
	if a := strings.TrimSpace(artist); a != "" && !rhinapiPlaceholderValue(a) {
		parts = append(parts, a)
	}
	if t := strings.TrimSpace(title); t != "" && !rhinapiPlaceholderValue(t) {
		parts = append(parts, t)
	}
	return strings.Join(parts, ", ")
}

// parseWhatMusic reads v1's `{data:{artists,title}}` body for the legacy parser
// test only; the live .whatmusic handler consumes the canonical RhinAPI
// TextResult and rejects an empty artist/title instead of fabricating "Gatau deh".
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
	if title := whatMusicTitle(payload.Data.Artists, payload.Data.Title); title != "" {
		return title, nil
	}
	return "Gatau deh", nil
}

// ── .transcribe family (tools.js:582 + services/media/transcribe.js) ───────

func transcribeUsage(prefix string) string {
	return "reply/attach audio dengan caption " + uiCommand(prefix+"transcribe") + " biar gua ubah jadi teks"
}

func (m *mediaToolsRegistry) transcribeCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, _, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: transcribeUsage(menuPrefixFor(cc)), accept: isAudioKind, maxBytes: rhinAPIAudioMaxInput,
			needRhinAPI: true, validate: validateAudioInput,
		})
		if !ok {
			return err
		}
		cc.MarkNoRetry()
		var out canonicalTextResult
		if _, err := m.deps.RhinAPI.Post(ctx, "/v1/ai/audio", url.Values{"mode": {"transcribe"}},
			data, rhinAPIAudioMaxInput, maxMediaToolJSON, &out); err != nil {
			cc.MarkMediaFailed()
			return providerFailureNote(fmt.Errorf("transcribe: %w", err))
		}
		text := strings.TrimSpace(out.Text)
		if text == "" {
			cc.MarkMediaFailed()
			return &dispatch.FailureNote{
				Note:        "gua belum bisa nangkep omongannya nih, coba kirim audio yang lebih jelas ya",
				Err:         errors.New("transcribe: layanan tidak mengembalikan transkrip"),
				ExplainNoop: true,
			}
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

// iqcUsageFor renders the IQC hint with the live command prefix.
func iqcUsageFor(prefix, cmd string) string {
	return uiCommand(prefix+cmd+" <teks>") + " atau " + uiCommand(prefix+cmd+" <teks> --timestamp=19:00")
}

func (m *mediaToolsRegistry) iqcCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		text, timestamp, err := splitIQCArgs(cc.Envelope.RawArgs, cc.Envelope.Command, menuPrefixFor(cc))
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
func splitIQCArgs(raw, cmd string, prefixes ...string) (text, timestamp string, err error) {
	prefix := ""
	if len(prefixes) > 0 {
		prefix = menuPrefix(prefixes[0])
	}
	text = strings.TrimSpace(strings.SplitN(raw, "--", 2)[0])
	if len(text) > maxMediaToolText {
		return "", "", &dispatch.UsageError{Message: "teksnya kepanjangan, maks " + strconv.Itoa(maxMediaToolText) + " karakter"}
	}
	if idx := strings.Index(raw, "--timestamp="); idx >= 0 {
		after := raw[idx+len("--timestamp="):]
		timestamp = strings.TrimSpace(strings.SplitN(after, "--", 2)[0])
	}
	if timestamp != "" && !hhmmRe.MatchString(timestamp) {
		return "", "", &dispatch.UsageError{Message: "format timestamp-nya harus HH:MM ya, contoh " + uiCommand(prefix+cmd+" halo --timestamp=19:00")}
	}
	if timestamp == "" {
		timestamp = time.Now().In(wibZone).Format("15:04")
	}
	return text, timestamp, nil
}

// parseIQCArgs keeps the non-reply contract: text is mandatory.
func parseIQCArgs(raw, cmd string, prefixes ...string) (text, timestamp string, err error) {
	text, timestamp, err = splitIQCArgs(raw, cmd, prefixes...)
	if err != nil {
		return "", "", err
	}
	if text == "" {
		prefix := ""
		if len(prefixes) > 0 {
			prefix = menuPrefix(prefixes[0])
		}
		return "", "", &dispatch.UsageError{Message: iqcUsageFor(prefix, cmd)}
	}
	return text, timestamp, nil
}

// wibZone is the fixed +7 offset used by v1's Asia/Jakarta formatter. WIB has
// no DST, so a fixed zone is exact and needs no tzdata.
var wibZone = time.FixedZone("WIB", 7*60*60)

// ── .ngl / .fake-ngl (maker.js:788) ────────────────────────────────────────

func nglUsage(prefix string) string {
	return uiCommand(prefix+"ngl <teks>") + " atau " + uiCommand(prefix+"ngl <teks> --backgroundColor=dark --emoji=whatsapp")
}

func (m *mediaToolsRegistry) nglCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		text, emoji, background, err := parseNGLArgs(env.RawArgs, menuPrefixFor(cc))
		if err != nil {
			return err
		}
		if cc.Reply == nil || m.deps.Media == nil {
			return &dispatch.UsageError{Message: "koneksi WhatsApp-nya belum siap nih, coba bentar lagi ya"}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		client, err := m.rhinAPIClient()
		if err != nil {
			return err
		}
		cc.MarkNoRetry()
		out, _, err := client.GetBinary(ctx, "/v1/maker/chat", url.Values{
			"text": {text}, "style": {"ngl"}, "emoji_type": {emoji}, "background": {background},
		}, media.MaxMediaToolBytes)
		if err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("ngl: %w", err)
		}
		if err := validateImageBytes(out.Data); err != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("ngl: %w", err)
		}
		if err := m.deps.Media.SendImage(ctx, env.ChatJID, env.MessageID, "", out.Data); err != nil {
			return mediaSendFailed(cc, "ngl send", err)
		}
		return nil
	}
}

// parseNGLArgs splits v1's `text --emoji=... --backgroundColor=...` shape. Text
// is required and bounded (refused, never truncated). v1 has no allowlist for
// the two flags, so values are passed through but bounded to the service cap.
func parseNGLArgs(raw string, prefixes ...string) (text, emoji, background string, err error) {
	prefix := ""
	if len(prefixes) > 0 {
		prefix = menuPrefix(prefixes[0])
	}
	text = strings.TrimSpace(strings.SplitN(raw, "--", 2)[0])
	if text == "" {
		return "", "", "", &dispatch.UsageError{Message: nglUsage(prefix)}
	}
	if utf8.RuneCountInString(text) > rhinAPIMakerChatMaxText {
		return "", "", "", &dispatch.UsageError{Message: "teksnya kepanjangan, maks " + strconv.Itoa(rhinAPIMakerChatMaxText) + " karakter"}
	}
	emoji = flagValue(raw, "--emoji=", "ios")
	background = flagValue(raw, "--backgroundColor=", "light")
	if utf8.RuneCountInString(emoji) > rhinAPIMakerOptionMaxLen ||
		utf8.RuneCountInString(background) > rhinAPIMakerOptionMaxLen {
		return "", "", "", &dispatch.UsageError{Message: "opsi NGL terlalu panjang, maks " + strconv.Itoa(rhinAPIMakerOptionMaxLen) + " karakter"}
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

func bratUsage(prefix string) string {
	return uiCommand(prefix+"brat <teks>") + " atau " + uiCommand(prefix+"brat <teks> --emoji=whatsapp")
}

func bratvUsage(prefix string) string {
	return uiCommand(prefix+"bratvid <teks>") + " atau " + uiCommand(prefix+"bratvid <teks> --emoji=whatsapp")
}

func (m *mediaToolsRegistry) bratCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		text, emoji, hd, err := parseBratArgs(env.RawArgs, env.Command, bratUsage(menuPrefixFor(cc)))
		if err != nil {
			return err
		}
		if cc.Reply == nil || m.deps.Media == nil {
			return &dispatch.UsageError{Message: "koneksi WhatsApp-nya belum siap nih, coba bentar lagi ya"}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		client, err := m.rhinAPIClient()
		if err != nil {
			return err
		}
		cc.MarkNoRetry()
		out, _, err := client.GetBinary(ctx, "/v1/maker/brat", url.Values{
			"text": {text}, "animated": {"0"}, "hd": {strconv.FormatBool(hd)}, "emoji_type": {emoji},
		}, media.MaxMediaToolBytes)
		if err != nil {
			cc.MarkMediaFailed()
			return providerFailureNote(fmt.Errorf("brat: %w", err))
		}
		if len(out.Data) == 0 {
			cc.MarkMediaFailed()
			return errors.New("brat: provider mengembalikan body kosong")
		}
		webp, _, err := ffmpeg.ConvertToSticker(ctx, out.Data, stickerInputIsAnimated(out.Data), m.deps.stickerMetadata())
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
		text, emoji, hd, err := parseBratvArgs(env.RawArgs, env.Command, menuPrefixFor(cc))
		if err != nil {
			return err
		}
		if cc.Reply == nil || m.deps.Media == nil {
			return &dispatch.UsageError{Message: "koneksi WhatsApp-nya belum siap nih, coba bentar lagi ya"}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		client, err := m.rhinAPIClient()
		if err != nil {
			return err
		}
		cc.MarkNoRetry()
		out, _, err := client.GetBinary(ctx, "/v1/maker/brat", url.Values{
			"text": {text}, "animated": {"1"}, "hd": {strconv.FormatBool(hd)}, "emoji_type": {emoji},
		}, media.MaxMediaToolBytes)
		if err != nil {
			cc.MarkMediaFailed()
			return providerFailureNote(fmt.Errorf("bratv: %w", err))
		}
		if len(out.Data) == 0 {
			cc.MarkMediaFailed()
			return errors.New("bratv: provider mengembalikan body kosong")
		}
		isVideo := stickerInputIsAnimated(out.Data)
		webp, _, err := ffmpeg.ConvertToSticker(ctx, out.Data, isVideo, m.deps.stickerMetadata())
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
func parseBratvArgs(raw, cmd string, prefixes ...string) (text, emoji string, hd bool, err error) {
	prefix := ""
	if len(prefixes) > 0 {
		prefix = menuPrefix(prefixes[0])
	}
	return parseBratArgs(raw, cmd, bratvUsage(prefix))
}

func parseBratArgs(raw, cmd, usage string) (text, emoji string, hd bool, err error) {
	text = strings.TrimSpace(strings.SplitN(raw, "--", 2)[0])
	if text == "" {
		return "", "", false, &dispatch.UsageError{Message: usage}
	}
	if utf8.RuneCountInString(text) > rhinAPIMakerBratMaxText {
		return "", "", false, &dispatch.UsageError{Message: "teksnya kepanjangan, maks " + strconv.Itoa(rhinAPIMakerBratMaxText) + " karakter"}
	}
	emoji = flagValue(raw, "--emoji=", "ios")
	if utf8.RuneCountInString(emoji) > rhinAPIMakerOptionMaxLen {
		return "", "", false, &dispatch.UsageError{Message: "opsi emoji terlalu panjang, maks " + strconv.Itoa(rhinAPIMakerOptionMaxLen) + " karakter"}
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

func pinkGreenUsage(prefix string) string {
	return "reply/attach gambar dengan caption " + uiCommand(prefix+"pinkgreen")
}

func (m *mediaToolsRegistry) pinkGreenCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		data, _, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage: pinkGreenUsage(menuPrefixFor(cc)), accept: isImageKind, maxBytes: media.MaxMediaToolBytes,
			validate: validateImageBytes,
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
	wrapped := fmt.Errorf("%s: %w", op, err)
	var note *dispatch.FailureNote
	if errors.As(err, &note) {
		return wrapped
	}
	return providerFailureNote(wrapped)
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
