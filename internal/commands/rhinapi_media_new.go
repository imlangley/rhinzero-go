// rhinapi_media_new.go — R8 new explicit RhinAPI media/text ops.
//
// Registered natively (parent wires cost/actions/runtime). Every handler here
// is an explicit route: OCR/describe/translate/AI-text-detect, the non-duplicate
// ai.image-edit styles (including baby's two distinct images), server video
// compression, YouTube transcript, canvas/chat-QC/text-effect makers.
//
// No generic engine and no Threads download (separate lane). Local presets that
// are already equivalent (.removebg/.remini/.enhance/upscale, .edit/cartoon/
// ghibli, .triggered/.delete/.blur/.profile, .qc/.iqc/.brat/.ngl, .pinkgreen)
// are deliberately NOT registered here — see the CP1 audit in the handoff.
package commands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// rhinapiNewMedia embeds the existing media-tools registry so all canonical
// seams (client config check, bounded download, staging upload, media-failure
// contract, validation) are shared, not reimplemented.
type rhinapiNewMedia struct {
	*mediaToolsRegistry
}

func newRhinapiNewMedia(deps *Deps) *rhinapiNewMedia {
	return &rhinapiNewMedia{mediaToolsRegistry: newMediaToolsRegistry(deps)}
}

func ocrUsage(prefix string) string {
	return "reply/attach gambar dengan caption " + uiCommand(prefix+"ocr") + " buat baca teks di gambar"
}

func describeUsage(prefix string) string {
	return "reply/attach gambar dengan caption " + uiCommand(prefix+"deskripsikan") + " buat dapet deskripsi gambar"
}

func translateUsage(prefix string) string {
	return "cara pake: " + uiCommand(prefix+"terjemahkan <id|en|ja|ko|ar|zh|ms|es|fr|de> <teks>") +
		"\ncontoh: " + uiCommand(prefix+"terjemahkan en halo dunia")
}

func detectTextUsage(prefix string) string {
	return "cara pake: " + uiCommand(prefix+"deteksi <teks>") + " buat cek apakah teks ditulis AI"
}

func colorizeUsage(prefix string) string {
	return "reply/attach gambar dengan caption " + uiCommand(prefix+"colorize") + " buat pewarnaan otomatis"
}

func unblurUsage(prefix string) string {
	return "reply/attach gambar dengan caption " + uiCommand(prefix+"unblur") + " buat pertajam gambar"
}

func clayUsage(prefix string) string {
	return "reply/attach gambar dengan caption " + uiCommand(prefix+"clay") + " buat efek tanah liat"
}

func zombieUsage(prefix string) string {
	return "reply/attach gambar dengan caption " + uiCommand(prefix+"zombie") + " buat efek zombie"
}

func babyUsage(prefix string) string {
	return "attach gambar pertama + reply gambar kedua dengan caption " + uiCommand(prefix+"baby <boy|girl|random>") + " (dua gambar berbeda)"
}

func editFilterUsage(prefix string) string {
	return "reply/attach gambar dengan caption " + uiCommand(prefix+"editfilter <kode filter>") + " buat filter AI (prompt wajib, maks 500 karakter)"
}

func compressUsage(prefix string) string {
	return "reply/attach video dengan caption " + uiCommand(prefix+"kompresvideo") + " buat kompresi di server"
}

func subtitleUsage(prefix string) string {
	return "cara pake: " + uiCommand(prefix+"subtitleyt <link youtube>") + " buat ambil subtitle"
}

func canvasUsageFor(prefix string) string {
	return "cara pake: " + uiCommand(prefix+"canvas <style> [teks]") + " — " + uiCommand(prefix+"canvas") + " tanpa argumen buat lihat daftar style"
}

func igqcUsage(prefix string) string {
	return "cara pake: " + uiCommand(prefix+"igqc <teks>") + " buat chat QC gaya Instagram"
}

func ttqcUsage(prefix string) string {
	return "cara pake: " + uiCommand(prefix+"ttqc <teks>") + " buat chat QC gaya TikTok"
}

func textProUsage(prefix string) string {
	return "cara pake: " + uiCommand(prefix+"textpro <url-tema> <teks>") +
		" (url halaman efek https, maks 512 karakter)\ncontoh: " + uiCommand(prefix+"textpro https://textpro.me/neon-text-effect-online-879.html halo")
}

func photoOxyUsage(prefix string) string {
	return "cara pake: " + uiCommand(prefix+"photooxy <url-tema> <teks>") + " (url halaman efek https, maks 512 karakter)"
}

func ephoto360Usage(prefix string) string {
	return "cara pake: " + uiCommand(prefix+"ephoto360 <url-tema> <teks>") + " (url halaman efek https, maks 512 karakter)"
}

// RegisterRhinAPIMediaCommands registers the R8 new ops. The parent calls this
// alongside the other RhinAPI families before Freeze(); costs/actions are wired
// by the parent, not here.
func RegisterRhinAPIMediaCommands(reg *dispatch.Registry, deps *Deps) error {
	m := newRhinapiNewMedia(deps)
	specs := []dispatch.RouteSpec{
		{Name: "ocr", Category: "media", Description: "baca teks di gambar (OCR)", Handler: m.aiTextCmd("ocr", ocrUsage)},
		{Name: "deskripsikan", Category: "media", Description: "deskripsiin gambar", Handler: m.aiTextCmd("describe", describeUsage)},
		{Name: "terjemahkan", Aliases: []string{"translate"}, Category: "media", Description: "terjemahin teks", Handler: m.translateCmd()},
		{Name: "deteksi", Aliases: []string{"deteksaiteks"}, Category: "media", Description: "cek teks bikinan AI", Handler: m.detectTextCmd()},

		{Name: "colorize", Category: "media", Description: "warnain gambar", Handler: m.imageEditCmd("colorize", colorizeUsage)},
		{Name: "unblur", Category: "media", Description: "pertajam gambar yang blur", Handler: m.imageEditCmd("unblur", unblurUsage)},
		{Name: "clay", Category: "media", Description: "Efek tanah liat", Handler: m.imageEditCmd("clay", clayUsage)},
		{Name: "zombie", Category: "media", Description: "Efek zombie", Handler: m.imageEditCmd("zombie", zombieUsage)},
		{Name: "baby", Category: "media", Description: "Gabung dua wajah jadi bayi", Handler: m.babyCmd()},
		{Name: "editfilter", Category: "media", Description: "filter gambar pakai AI", Handler: m.imageEditCmd("filter", editFilterUsage)},

		{Name: "kompresvideo", Category: "media", Description: "Kompres video di server", Handler: m.compressVideoCmd()},
		{Name: "subtitleyt", Category: "media", Description: "Ambil subtitle YouTube", Handler: m.subtitleCmd()},

		{Name: "canvas", Category: "maker", Description: "bikin gambar dari style", FreeMenuArgs: []string{""}, Handler: m.canvasCmd()},
		{Name: "igqc", Category: "maker", Description: "Chat QC gaya Instagram", Handler: m.chatQCCmd("igqc", igqcUsage)},
		{Name: "ttqc", Category: "maker", Description: "Chat QC gaya TikTok", Handler: m.chatQCCmd("ttqc", ttqcUsage)},
		{Name: "textpro", Category: "maker", Description: "efek teks TextPro", Handler: m.textEffectCmd("textpro", textProUsage)},
		{Name: "photooxy", Category: "maker", Description: "efek teks PhotoOxy", Handler: m.textEffectCmd("photooxy", photoOxyUsage)},
		{Name: "ephoto360", Category: "maker", Description: "efek teks EPhoto360", Handler: m.textEffectCmd("ephoto360", ephoto360Usage)},
	}
	for _, spec := range specs {
		if err := reg.Register(spec); err != nil {
			return fmt.Errorf("rhinapi new media: %w", err)
		}
	}
	return nil
}

// imageInput is the one shared media input boundary for the single-image ops.
// needRhinAPI gates every route on the shared client BEFORE any download.
func (m *rhinapiNewMedia) imageInput(usage string) toolInput {
	return toolInput{
		usage:        usage,
		accept:       isImageKind,
		maxBytes:     media.MaxMediaToolBytes,
		needRhinAPI:  true,
		validate:     validateImageBytes,
		metaMaxBytes: media.MaxMediaToolBytes,
	}
}

// aiTextCmd handles ocr (mode=ocr) and deskripsikan (mode=describe) with one
// staged image URL and one bounded GET; the complete service text is sent as a
// single card, never truncated.
func (m *rhinapiNewMedia) aiTextCmd(mode string, usage func(prefix string) string) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		usageText := usage(menuPrefix(cc.Envelope.Prefix))
		if _, err := m.rhinAPIClient(); err != nil {
			return err
		}
		data, _, ok, err := m.toolMedia(ctx, cc, m.imageInput(usageText))
		if err != nil {
			return err
		}
		if !ok {
			return &dispatch.UsageError{Message: usageText}
		}
		cc.MarkNoRetry()
		u, err := rhinAPIUpload(ctx, m.deps, data)
		if err != nil {
			return err
		}
		var out struct {
			Text string `json:"text"`
			Mode string `json:"mode"`
		}
		if _, err := m.deps.RhinAPI.Get(ctx, "/v1/ai/image-text", url.Values{
			"image_url": {u.URL}, "mode": {mode},
		}, maxMediaToolJSON, &out); err != nil {
			return mediaToolProviderFailed(cc, "ai.image-text", err)
		}
		if strings.TrimSpace(out.Text) == "" {
			return &dispatch.FailureNote{Note: "gambarnya belum keproses nih, coba lagi bentar ya.", Err: errors.New("empty ai.image-text result"), ExplainNoop: true}
		}
		return m.sendResultText(ctx, cc, out.Text, "result")
	}
}

// translateCmd sends text + explicit target language (from=auto). All approved
// language variants are passed verbatim; none is silently dropped.
func (m *rhinapiNewMedia) translateCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if _, err := m.rhinAPIClient(); err != nil {
			return err
		}
		to, text, err := parseTranslateArgs(cc.Envelope.RawArgs)
		if err != nil {
			return &dispatch.UsageError{Message: translateUsage(menuPrefix(cc.Envelope.Prefix))}
		}
		cc.MarkNoRetry()
		var out struct {
			Text string `json:"text"`
			From string `json:"from"`
			To   string `json:"to"`
		}
		if _, err := m.deps.RhinAPI.Get(ctx, "/v1/ai/translate", url.Values{
			"text": {text}, "to": {to}, "from": {"auto"},
		}, maxMediaToolJSON, &out); err != nil {
			if rhinapiErrorCodeIs(err, "upstream_invalid") {
				cc.MarkMediaFailed()
				return &dispatch.FailureNote{
					Note:        "belum ada terjemahan yang pas buat teks/bahasa ini nih, coba teks lain ya.",
					Err:         fmt.Errorf("ai.translate: %w", err),
					ExplainNoop: true,
				}
			}
			var usage *dispatch.UsageError
			if errors.As(err, &usage) {
				return err
			}
			cc.MarkMediaFailed()
			wrapped := fmt.Errorf("ai.translate: %w", err)
			var note *dispatch.FailureNote
			if errors.As(err, &note) {
				return wrapped
			}
			return providerFailureNote(wrapped)
		}
		if strings.TrimSpace(out.Text) == "" {
			return &dispatch.FailureNote{Note: "terjemahannya kosong nih, coba lagi bentar ya.", Err: errors.New("empty ai.translate result"), ExplainNoop: true}
		}
		return m.sendResultText(ctx, cc, out.Text, "result")
	}
}

// detectTextCmd handles ai.detect mode=ai-text over user text (no image, no
// hidden vision/OCR).
func (m *rhinapiNewMedia) detectTextCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if _, err := m.rhinAPIClient(); err != nil {
			return err
		}
		text := cc.Envelope.RawArgs
		if strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > 2000 {
			return &dispatch.UsageError{Message: detectTextUsage(menuPrefix(cc.Envelope.Prefix))}
		}
		cc.MarkNoRetry()
		var out struct {
			Mode    string `json:"mode"`
			Status  string `json:"status"`
			Verdict string `json:"verdict"`
			Text    string `json:"text"`
			Items   []struct {
				Label string  `json:"label"`
				Score float64 `json:"score"`
			} `json:"items"`
		}
		if _, err := m.deps.RhinAPI.Get(ctx, "/v1/ai/detect", url.Values{
			"text": {text}, "mode": {"ai-text"},
		}, maxMediaToolJSON, &out); err != nil {
			return mediaToolProviderFailed(cc, "ai.detect", err)
		}
		// Only copy metadata actually reported by the service.
		var lines []string
		if v := strings.TrimSpace(out.Mode); v != "" {
			lines = append(lines, "mode: "+v)
		}
		if v := strings.TrimSpace(out.Status); v != "" {
			lines = append(lines, "status: "+v)
		}
		if v := strings.TrimSpace(out.Verdict); v != "" {
			lines = append(lines, "verdict: "+v)
		}
		for _, it := range out.Items {
			label := strings.TrimSpace(it.Label)
			if label == "" {
				label = "skor"
			}
			lines = append(lines, label+": "+formatDetectScore(it.Score))
		}
		if v := strings.TrimSpace(out.Text); v != "" {
			lines = append(lines, "teks: "+v)
		}
		if len(lines) == 0 {
			return &dispatch.FailureNote{Note: "hasil deteksinya kosong nih, coba lagi ya.", Err: errors.New("empty ai.detect result")}
		}
		lines = append(lines, "catatan: hasil deteksi AI cuma indikasi, bukan bukti pasti.")
		return m.sendResultText(ctx, cc, strings.Join(lines, "\n"), "result")
	}
}

// imageEditCmd handles the single-image, non-duplicate ai.image-edit styles.
// One staged URL, one bounded GET, one send; no fallback after send. The
// "filter" style additionally requires a prompt (service rejects empty prompt).
func (m *rhinapiNewMedia) imageEditCmd(style string, usage func(prefix string) string) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		usageText := usage(menuPrefix(cc.Envelope.Prefix))
		if _, err := m.rhinAPIClient(); err != nil {
			return err
		}
		prompt := ""
		if style == "filter" {
			prompt = strings.TrimSpace(cc.Envelope.RawArgs)
			if prompt == "" || utf8.RuneCountInString(prompt) > 500 {
				return &dispatch.UsageError{Message: usageText}
			}
		}
		data, _, ok, err := m.toolMedia(ctx, cc, m.imageInput(usageText))
		if err != nil {
			return err
		}
		if !ok {
			return &dispatch.UsageError{Message: usageText}
		}
		cc.MarkNoRetry()
		u, err := rhinAPIUpload(ctx, m.deps, data)
		if err != nil {
			return err
		}
		params := url.Values{"image_url": {u.URL}, "style": {style}}
		if prompt != "" {
			params.Set("prompt", prompt)
		}
		out, _, err := m.deps.RhinAPI.GetBinary(ctx, "/v1/ai/image-edit", params, media.MaxMediaToolBytes)
		if err != nil {
			return mediaToolProviderFailed(cc, "ai.image-edit "+style, err)
		}
		cc.MarkNoRetry()
		return m.sendImage(ctx, cc, "ai.image-edit "+style, out.Data)
	}
}

// babyCmd requires TWO distinct images: the attached (current) image as
// image_url and the quoted image as image_url2, plus an explicit gender
// (boy|girl|random). Each is capped, validated and staged exactly once.
func (m *rhinapiNewMedia) babyCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		usageText := babyUsage(menuPrefix(cc.Envelope.Prefix))
		if m.deps == nil || m.deps.Media == nil || m.deps.DownloadMedia == nil {
			return &dispatch.UsageError{Message: usageText}
		}
		if _, err := m.rhinAPIClient(); err != nil {
			return err
		}
		env := cc.Envelope
		gender := strings.ToLower(strings.TrimSpace(env.RawArgs))
		if !babyGenderAllowed(gender) || env.Media.Kind != ingest.MediaImage || env.Quoted == nil || env.Quoted.Media.Kind != ingest.MediaImage {
			return &dispatch.UsageError{Message: usageText}
		}
		if size := env.Media.Size; size > uint64(media.MaxMediaToolBytes) {
			return babyTooLargeUsage("pertamanya")
		}
		if size := env.Quoted.Media.Size; size > uint64(media.MaxMediaToolBytes) {
			return babyTooLargeUsage("keduanya")
		}
		// Both image leaves must resolve to different inbound messages; do not
		// let a self-quote satisfy the two-image operation.
		if env.Quoted.StanzaID != "" && env.Quoted.StanzaID == env.MessageID {
			return &dispatch.UsageError{Message: usageText}
		}
		attached, _, err := m.deps.DownloadMedia(ctx, clearQuoted(env))
		if err != nil {
			return mediaToolProviderFailed(cc, "baby attached download", err)
		}
		if err := validateBabyInput(attached); err != nil {
			return babyInputUsage("pertamanya", err)
		}
		quotedEnv := env
		quotedEnv.Raw = nil
		quotedEnv.Media = ingest.MediaInfo{}
		quoted, _, err := m.deps.DownloadMedia(ctx, quotedEnv)
		if err != nil {
			return mediaToolProviderFailed(cc, "baby quoted download", err)
		}
		if err := validateBabyInput(quoted); err != nil {
			return babyInputUsage("keduanya", err)
		}
		cc.MarkNoRetry()
		first, err := rhinAPIUpload(ctx, m.deps, attached)
		if err != nil {
			return err
		}
		cc.MarkNoRetry()
		second, err := rhinAPIUpload(ctx, m.deps, quoted)
		if err != nil {
			return err
		}
		out, _, err := m.deps.RhinAPI.GetBinary(ctx, "/v1/ai/image-edit", url.Values{
			"image_url": {first.URL}, "image_url2": {second.URL}, "style": {"baby"}, "gender": {gender},
		}, media.MaxMediaToolBytes)
		if err != nil {
			return mediaToolProviderFailed(cc, "ai.image-edit baby", err)
		}
		cc.MarkNoRetry()
		return m.sendImage(ctx, cc, "ai.image-edit baby", out.Data)
	}
}

func babyGenderAllowed(v string) bool {
	switch v {
	case "boy", "girl", "random":
		return true
	}
	return false
}

// babyInputError keeps user-facing text free of decoder/content-type details
// while retaining the raw cause for structured logs only.
type babyInputError struct {
	msg   string
	cause error
}

func (e *babyInputError) Error() string { return e.msg }
func (e *babyInputError) Unwrap() error { return e.cause }

func babyTooLargeUsage(which string) *dispatch.UsageError {
	return &dispatch.UsageError{Message: fmt.Sprintf("gambar %s kegedean nih, maksimal %d MB.", which, media.MaxMediaToolBytes>>20)}
}

func babyInputUsage(which string, err error) *dispatch.UsageError {
	if cause := errors.Unwrap(err); cause != nil {
		slog.Warn("baby_input_invalid", "which", which, "err", cause.Error())
	}
	return &dispatch.UsageError{Message: "gambar " + which + " " + err.Error()}
}

// validateBabyInput caps one staged image at the local tool limit and checks it
// is a decodable image before any upload.
func validateBabyInput(data []byte) error {
	if len(data) == 0 {
		return &babyInputError{msg: "kosong nih, kirim ulang gambarnya ya."}
	}
	if int64(len(data)) > media.MaxMediaToolBytes {
		return &babyInputError{msg: fmt.Sprintf("kegedean nih, maksimal %d MB.", media.MaxMediaToolBytes>>20)}
	}
	if err := validateImageBytes(data); err != nil {
		return &babyInputError{msg: "ga bisa dibaca nih, coba pakai gambar lain ya.", cause: err}
	}
	return nil
}

// compressVideoCmd POSTs the raw bounded video bytes to ai.video-compress.
// The 64 MiB service cap (67108864) gates before the POST; no local ffmpeg.
func (m *rhinapiNewMedia) compressVideoCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		usageText := compressUsage(menuPrefix(cc.Envelope.Prefix))
		if _, err := m.rhinAPIClient(); err != nil {
			return err
		}
		data, _, ok, err := m.toolMedia(ctx, cc, toolInput{
			usage:        usageText,
			accept:       isVideoKind,
			maxBytes:     rhinapiCompressMaxInput,
			needRhinAPI:  true,
			validate:     validateVideoInput,
			metaMaxBytes: rhinapiCompressMaxInput,
		})
		if err != nil {
			return err
		}
		if !ok {
			return &dispatch.UsageError{Message: usageText}
		}
		cc.MarkNoRetry()
		out, _, err := m.deps.RhinAPI.PostBinary(ctx, "/v1/ai/video-compress", nil, data,
			rhinapiCompressMaxInput, media.MaxInlineVideoBytes)
		if err != nil {
			return mediaToolProviderFailed(cc, "ai.video-compress", err)
		}
		if err := validateVideoInput(out.Data); err != nil {
			return mediaToolProviderFailed(cc, "ai.video-compress", err)
		}
		cc.MarkNoRetry()
		if err := m.deps.Media.SendVideo(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, "", out.Data); err != nil {
			return mediaSendFailed(cc, "ai.video-compress send", err)
		}
		cc.MarkEffect()
		return nil
	}
}

// subtitleCmd GETs tools.transcript for one explicit YouTube URL. The response
// lines[] are rendered timestamped (never called official subtitles); long text
// goes through the existing text-document helper, never a new PDF maker.
func (m *rhinapiNewMedia) subtitleCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if _, err := m.rhinAPIClient(); err != nil {
			return err
		}
		raw := strings.TrimSpace(cc.Envelope.RawArgs)
		if raw == "" || utf8.RuneCountInString(raw) > 512 {
			return &dispatch.UsageError{Message: subtitleUsage(menuPrefix(cc.Envelope.Prefix))}
		}
		link, ok := parseYouTubeURL(raw)
		if !ok {
			return &dispatch.UsageError{Message: subtitleUsage(menuPrefix(cc.Envelope.Prefix))}
		}
		cc.MarkNoRetry()
		var out struct {
			Title   string             `json:"title"`
			Channel string             `json:"channel"`
			Text    string             `json:"text"`
			Lines   []ytTranscriptLine `json:"lines"`
		}
		if _, err := m.deps.RhinAPI.Get(ctx, "/v1/tools/transcript", url.Values{
			"url": {link},
		}, maxMediaToolJSON, &out); err != nil {
			return mediaToolProviderFailed(cc, "tools.transcript", err)
		}
		rendered := renderTranscript(out.Title, out.Channel, out.Text, out.Lines)
		if rendered == "" {
			return &dispatch.FailureNote{Note: "transkripnya belum keproses nih, coba lagi bentar ya.", Err: errors.New("empty transcript result"), ExplainNoop: true}
		}
		return m.sendResultText(ctx, cc, rendered, "subtitle")
	}
}

// ytTranscriptLine mirrors the service transcript lines shape.
type ytTranscriptLine struct {
	Text     string `json:"text"`
	Start    string `json:"start"`
	Duration string `json:"duration"`
}

// transcriptStamp renders a line start as mm:ss when it is numeric seconds;
// an already-timestamped string is kept as returned by the service.
func transcriptStamp(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if f, err := strconv.ParseFloat(raw, 64); err == nil && f >= 0 {
		total := int(f)
		return fmt.Sprintf("%02d:%02d", total/60, total%60)
	}
	return raw
}

// renderTranscript builds the timestamped text from lines[]; text is only used
// when the provider returns no lines. It never claims official subtitles.
func renderTranscript(title, channel, text string, lines []ytTranscriptLine) string {
	var b strings.Builder
	titleText := strings.TrimSpace(decodeProviderText(title))
	channelText := strings.TrimSpace(decodeProviderText(channel))
	if transcriptPlaceholder(titleText, "no title", "unknown", "untitled") {
		titleText = ""
	}
	if transcriptPlaceholder(channelText, "unknown channel", "unknown") {
		channelText = ""
	}
	header := titleText
	if channelText != "" {
		if header != "" {
			header += " · " + channelText
		} else {
			header = channelText
		}
	}
	if header != "" {
		b.WriteString(header)
		b.WriteString("\n\n")
	}
	wrote := false
	for _, line := range lines {
		t := strings.TrimSpace(decodeProviderText(line.Text))
		if t == "" {
			continue
		}
		if ts := transcriptStamp(line.Start); ts != "" {
			b.WriteString("[")
			b.WriteString(ts)
			b.WriteString("] ")
		}
		b.WriteString(t)
		b.WriteString("\n")
		wrote = true
	}
	if !wrote {
		b.WriteString(strings.TrimSpace(decodeProviderText(text)))
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return ""
	}
	return out + "\n\nTranskrip YouTube (bukan subtitle resmi)."
}

func transcriptPlaceholder(value string, names ...string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	for _, name := range names {
		if value == name {
			return true
		}
	}
	return false
}

// formatDetectScore keeps the provider's score readable instead of dumping a
// 15-digit float; two decimals preserve the signal without noise.
func formatDetectScore(score float64) string {
	return strconv.FormatFloat(score, 'f', 2, 64)
}

// canvasCmd renders a static style list (no fetch free) and calls maker.image
// for one explicit style. Local-equivalent styles are not offered.
func (m *rhinapiNewMedia) canvasCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		usageText := canvasUsageFor(menuPrefix(cc.Envelope.Prefix))
		tokens := strings.Fields(cc.Envelope.RawArgs)
		if len(tokens) == 0 {
			return m.offerCanvasStyles(ctx, cc)
		}
		style := strings.ToLower(tokens[0])
		if !canvasStyleAllowed(style) {
			return &dispatch.UsageError{Message: usageText}
		}
		text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(cc.Envelope.RawArgs), tokens[0]))
		if utf8.RuneCountInString(text) > 200 {
			return &dispatch.UsageError{Message: usageText}
		}
		if _, err := m.rhinAPIClient(); err != nil {
			return err
		}
		params := url.Values{"style": {style}}
		if text != "" {
			params.Set("text", text)
		}
		cc.MarkNoRetry()
		out, _, err := m.deps.RhinAPI.GetBinary(ctx, "/v1/maker/image", params, media.MaxMediaToolBytes)
		if err != nil {
			return mediaToolProviderFailed(cc, "maker.image", err)
		}
		cc.MarkNoRetry()
		return m.sendImage(ctx, cc, "maker.image", out.Data)
	}
}

// offerCanvasStyles paginates the 16 static styles into pages of at most
// rhinapiPickMaxChoices rows (native list limit).
func (m *rhinapiNewMedia) offerCanvasStyles(ctx context.Context, cc *dispatch.CommandContext) error {
	pages := make([]RhinAPIPage, 0, (len(canvasStyles)+rhinapiPickMaxChoices-1)/rhinapiPickMaxChoices)
	for i := 0; i < len(canvasStyles); i += rhinapiPickMaxChoices {
		end := min(i+rhinapiPickMaxChoices, len(canvasStyles))
		choices := make([]RhinAPIChoice, 0, end-i)
		for _, style := range canvasStyles[i:end] {
			choices = append(choices, RhinAPIChoice{
				Title: style, Command: "canvas", RawArgs: style,
			})
		}
		body := uiCard("CANVAS", canvasUsageFor(menuPrefix(cc.Envelope.Prefix)), strings.Join(canvasStyles[i:end], ", "))
		pages = append(pages, RhinAPIPage{Body: body, Choices: choices})
	}
	if err := m.deps.RhinAPIPicker.Show(ctx, cc, "pilih style canvas", pages); err != nil {
		return err
	}
	return &dispatch.UsageError{Message: ""}
}

// chatQCCmd handles maker.chat styles igqc/ttqc with one explicit text.
func (m *rhinapiNewMedia) chatQCCmd(style string, usage func(prefix string) string) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		usageText := usage(menuPrefix(cc.Envelope.Prefix))
		if _, err := m.rhinAPIClient(); err != nil {
			return err
		}
		text := strings.TrimSpace(cc.Envelope.RawArgs)
		if text == "" || utf8.RuneCountInString(text) > 500 {
			return &dispatch.UsageError{Message: usageText}
		}
		cc.MarkNoRetry()
		out, _, err := m.deps.RhinAPI.GetBinary(ctx, "/v1/maker/chat", url.Values{
			"text": {text}, "style": {style},
		}, media.MaxMediaToolBytes)
		if err != nil {
			return mediaToolProviderFailed(cc, "maker.chat "+style, err)
		}
		cc.MarkNoRetry()
		return m.sendImage(ctx, cc, "maker.chat "+style, out.Data)
	}
}

// textEffectCmd handles maker.text-effect styles with an explicit user theme
// (Specs gives no theme enum, so the string is passed verbatim and bounded).
func (m *rhinapiNewMedia) textEffectCmd(style string, usage func(prefix string) string) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		usageText := usage(menuPrefix(cc.Envelope.Prefix))
		if _, err := m.rhinAPIClient(); err != nil {
			return err
		}
		theme, text, err := parseThemeTextArgs(cc.Envelope.RawArgs, 512, 100)
		if err != nil || catalogSafeURL(theme) == "" || !strings.HasPrefix(strings.ToLower(theme), "https://") {
			return &dispatch.UsageError{Message: usageText}
		}
		cc.MarkNoRetry()
		out, _, err := m.deps.RhinAPI.GetBinary(ctx, "/v1/maker/text-effect", url.Values{
			"style": {style}, "theme": {theme}, "text": {text},
		}, media.MaxMediaToolBytes)
		if err != nil {
			return mediaToolProviderFailed(cc, "maker.text-effect "+style, err)
		}
		cc.MarkNoRetry()
		return m.sendImage(ctx, cc, "maker.text-effect "+style, out.Data)
	}
}

// sendImage validates one provider image and sends it once; the accepted send
// is the effect evidence for this route.
func (m *rhinapiNewMedia) sendImage(ctx context.Context, cc *dispatch.CommandContext, op string, data []byte) error {
	if err := validateImageBytes(data); err != nil {
		return mediaToolProviderFailed(cc, op, err)
	}
	if err := m.deps.Media.SendImage(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, "", data); err != nil {
		return mediaSendFailed(cc, op+" send", err)
	}
	cc.MarkEffect()
	return nil
}

// sendResultText sends one complete text card with no truncation. Long text is
// handed to the existing text-document helper (text/plain), never a PDF maker.
func (m *rhinapiNewMedia) sendResultText(ctx context.Context, cc *dispatch.CommandContext, text, baseName string) error {
	d := &documentCommands{deps: m.deps}
	if err := d.sendText(ctx, cc, text, baseName); err != nil {
		return err
	}
	cc.MarkEffect()
	return nil
}

func parseTranslateArgs(raw string) (to, text string, err error) {
	raw = strings.TrimSpace(raw)
	tokens := strings.Fields(raw)
	if len(tokens) < 2 {
		return "", "", errors.New("translate: need target and text")
	}
	candidate := strings.ToLower(tokens[0])
	if !translateTargetAllowed(candidate) {
		return "", "", errors.New("translate: unknown target")
	}
	text = strings.TrimSpace(strings.TrimPrefix(raw, tokens[0]))
	if text == "" || utf8.RuneCountInString(text) > 2000 {
		return "", "", errors.New("translate: text out of bounds")
	}
	return candidate, text, nil
}

func translateTargetAllowed(v string) bool {
	switch v {
	case "id", "en", "ja", "ko", "ar", "zh", "ms", "es", "fr", "de":
		return true
	}
	return false
}

// parseThemeTextArgs takes the first whitespace token as the theme and the rest
// as text, both byte-bounded to the Specs max_len values.
func parseThemeTextArgs(raw string, themeMax, textMax int) (theme, text string, err error) {
	raw = strings.TrimSpace(raw)
	tokens := strings.Fields(raw)
	if len(tokens) < 2 {
		return "", "", errors.New("need theme and text")
	}
	theme, text = tokens[0], strings.TrimSpace(strings.TrimPrefix(raw, tokens[0]))
	if utf8.RuneCountInString(theme) > themeMax || text == "" || utf8.RuneCountInString(text) > textMax {
		return "", "", errors.New("theme/text out of bounds")
	}
	return theme, text, nil
}

const rhinapiCompressMaxInput = 64 << 20 // 67108864, Specs ai.video-compress upload_max_bytes

// canvasStyles lists only maker.image styles without an identical local command.
// Duplicates skipped: triggered, delete, blur, profile, qc/iqc/brat/ngl.
var canvasStyles = []string{
	"welcome", "goodbye", "level-up", "quote", "beautiful", "facepalm", "kiss",
	"batslap", "affect", "ship", "circle", "greyscale", "invert", "darkness",
	"meme", "nasa-name",
}

func canvasStyleAllowed(v string) bool {
	for _, s := range canvasStyles {
		if s == v {
			return true
		}
	}
	return false
}
