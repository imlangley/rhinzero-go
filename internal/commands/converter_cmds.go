// converter_cmds.go — the v1 converter family (toimg, tomp4/togif,
// webp2jpg/webp2png, tomp3/tovn, textdoc). Every handler is a closure
// over Deps; conversion runs through internal/media/ffmpeg (bounded, discrete
// argv).
//
// Outcome contract (dispatch.UsageError seam): a no-work branch — missing or
// wrong-kind input, empty/over-bound text, or an adapter that cannot send the
// required kind — returns *dispatch.UsageError. The dispatcher then refunds in
// FULL and sends exactly ONE usage message; the handler never replies itself
// and never reports success with a burned charge. A genuine download,
// conversion or send failure returns a real error (refunded) so the user is
// never told the file went out.
package commands

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// textDocMaxChars mirrors v1 TEXTDOC_MAX_CHARS (helpers/Events/converter.js).
// v1 silently truncated here; this port rejects over-bound text instead so the
// user never receives a document that quietly lost the tail.
const textDocMaxChars = 50000

// PDF page geometry, ported from v1's textdoc writer (US Letter, 1-inch
// margins, 12pt Helvetica).
const (
	pdfPageWidth  = 612
	pdfPageHeight = 792
	pdfMarginX    = 72
	pdfMarginY    = 72
	pdfLineHeight = 14
	pdfFontSize   = 12
	// Helvetica 12pt averages ~6.5pt/char; the 468pt text column holds ~78
	// chars. v1 wrapped at 90 and spilled past the right margin.
	// shortcut: fixed char budget instead of a full Helvetica width table;
	// upgrade if exact justification is ever needed.
	pdfWrapChars = 78
)

// ── optional adapter capabilities ──────────────────────────────────────────
//
// The core MediaMessenger interface has no gif-playback or explicit-audio-mime
// verb (documents come from the shared DocumentMessenger declared in
// downloader_cmds.go). The converter family asserts these narrow interfaces on
// Deps.Media; when the adapter does not provide one the command returns a
// usage error instead of mislabelling the file.
//
// Parent wiring still required on waAdapter (exact signatures):
//
//	SendDocument  — already granted: downloader_cmds.go DocumentMessenger,
//	                backed by wa.MediaSpec{Kind: document, FileName, MimeType}.
//	SendVideoGif  — needs wa.MediaSpec.GifPlayback + VideoMessage.GifPlayback
//	                plumbed through wa.Sender.SendMedia.
//	SendAudioMime — needs only MediaSpec.MimeType (already carried for audio);
//	                thin adapter wrapper.
//
// GifVideoSender sends an MP4 with WhatsApp's gifPlayback flag set (v1
// `{ video: { url }, gifPlayback: true }`).
type GifVideoSender interface {
	SendVideoGif(ctx context.Context, chatJID, quotedID string, video []byte) error
}

// AudioMimeSender sends audio carrying an explicit MIME type (v1 mp3 sends
// declared "audio/mpeg"; MediaMessenger.SendAudio only labels voice notes).
type AudioMimeSender interface {
	SendAudioMime(ctx context.Context, chatJID, quotedID, mimeType string, audio []byte) error
}

// converterAdapterNotReady is the no-work hint when the live WhatsApp adapter is
// absent, matching the shared phrasing used across the media families.
const converterAdapterNotReady = "koneksi WhatsApp-nya belum siap nih, coba bentar lagi ya"

// ── registration ───────────────────────────────────────────────────────────

// registerConverterCommands registers the five v1 converter behaviors and
// their aliases. It returns an error only on an alias collision.
func registerConverterCommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		{Name: "toimage", Aliases: []string{"toimg"},
			Category: "converter", AllowReaction: true, Description: "Sticker jadi gambar (JPEG)",
			Handler: deps.toImageCmd()},
		{Name: "tomp4", Aliases: []string{"tovideo", "togif", "mp4"},
			Category: "converter", Description: "Sticker/video jadi MP4 (togif = GIF-play)",
			Handler: deps.toVideoCmd()},
		{Name: "webp2jpg", Aliases: []string{"webptojpg", "webp2png", "webptopng"},
			Category: "converter", Description: "WebP jadi JPG atau PNG",
			Handler: deps.webpRasterCmd()},
		{Name: "tomp3", Aliases: []string{"toaudio", "tovn", "mp3"},
			Category: "converter", Description: "Video/audio jadi MP3 (tovn = voice note)",
			Handler: deps.toAudioCmd()},
		{Name: "textdoc", Aliases: []string{"todoc"},
			Category: "converter", Description: "Teks jadi dokumen PDF",
			Handler: deps.textDocCmd()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// ── media resolution ───────────────────────────────────────────────────────

// converterMediaKind resolves the kind the downloader would fetch: the quoted
// target wins over the attached message (v1 + adapter.downloadMedia agree).
func converterMediaKind(env ingest.Envelope) ingest.MediaKind {
	if env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone {
		return env.Quoted.Media.Kind
	}
	return env.Media.Kind
}

// converterMedia downloads the input for a converter command. A missing or
// wrong-kind input and an absent adapter return *dispatch.UsageError; only a
// genuine download failure returns a real error (so it refunds with the media
// message).
func (d *Deps) converterMedia(ctx context.Context, cc *dispatch.CommandContext, usage string, allowed ...ingest.MediaKind) (data []byte, quotedID string, err error) {
	env := cc.Envelope
	kind := converterMediaKind(env)
	if kind == ingest.MediaNone {
		return nil, "", &dispatch.UsageError{Message: usage}
	}
	if len(allowed) > 0 {
		permitted := false
		for _, k := range allowed {
			if k == kind {
				permitted = true
				break
			}
		}
		if !permitted {
			return nil, "", &dispatch.UsageError{Message: usage}
		}
	}
	if d.Media == nil || d.DownloadMedia == nil {
		return nil, "", &dispatch.UsageError{Message: converterAdapterNotReady}
	}
	data, _, err = d.DownloadMedia(ctx, env)
	if err != nil {
		cc.MarkMediaFailed()
		return nil, "", fmt.Errorf("converter: media download: %w", err)
	}
	if len(data) == 0 {
		cc.MarkMediaFailed()
		return nil, "", fmt.Errorf("converter: media download: empty response")
	}
	return data, env.MessageID, nil
}

// ── toimage / toimg ──────────────────────────────────────────────────────

func (d *Deps) toImageCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		usage := "reply/attach sticker dengan caption " + uiCommand(menuPrefix(cc.Envelope.Prefix)+"toimg")
		data, quotedID, err := d.converterMedia(ctx, cc, usage,
			ingest.MediaSticker, ingest.MediaAnimatedSticker)
		if err != nil {
			return err
		}
		out, cerr := ffmpeg.Convert(ctx, data, ffmpeg.FormatJPEG)
		if cerr != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("toimg: %w", cerr)
		}
		if serr := d.Media.SendImage(ctx, cc.Envelope.ChatJID, quotedID, "", out); serr != nil {
			return fmt.Errorf("toimg send: %w", serr)
		}
		return nil
	}
}

// ── tomp4 / tovideo / togif / mp4 ──────────────────────────────────────

func (d *Deps) toVideoCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usage := "reply/attach sticker atau video dengan caption " + uiCommand(prefix+"tomp4") + " (" + uiCommand(prefix+"togif") + " buat mode GIF)"
		// togif is a GIF-play MP4 (v1 gifPlayback intent), never a real GIF
		// labelled as video. The verb is checked BEFORE the encode: a missing
		// capability is a cheap usage refund, never wasted CPU on a file the
		// adapter then cannot send.
		sendsGif := cc.Envelope.Command == "togif"
		var gifSender GifVideoSender
		if sendsGif {
			cap, okCap := d.Media.(GifVideoSender)
			if !okCap {
				return &dispatch.UsageError{Message: "mode GIF-nya belum bisa gua kirim nih, pakai " + uiCommand(prefix+"tomp4") + " dulu ya"}
			}
			gifSender = cap
		}
		data, quotedID, err := d.converterMedia(ctx, cc, usage,
			ingest.MediaSticker, ingest.MediaAnimatedSticker, ingest.MediaVideo, ingest.MediaGif)
		if err != nil {
			return err
		}
		out, cerr := ffmpeg.Convert(ctx, data, ffmpeg.FormatMP4)
		if cerr != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("tomp4: %w", cerr)
		}
		if sendsGif {
			if serr := gifSender.SendVideoGif(ctx, cc.Envelope.ChatJID, quotedID, out); serr != nil {
				return fmt.Errorf("togif send: %w", serr)
			}
			return nil
		}
		if serr := d.Media.SendVideo(ctx, cc.Envelope.ChatJID, quotedID, "", out); serr != nil {
			return fmt.Errorf("tomp4 send: %w", serr)
		}
		return nil
	}
}

// ── webp2jpg / webp2png (+ aliases) ──────────────────────────────────────

func (d *Deps) webpRasterCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usage := "reply/attach sticker/image dengan caption " + uiCommand(prefix+"webp2jpg") + " atau " + uiCommand(prefix+"webp2png")
		data, quotedID, err := d.converterMedia(ctx, cc, usage,
			ingest.MediaSticker, ingest.MediaAnimatedSticker, ingest.MediaImage)
		if err != nil {
			return err
		}
		target := ffmpeg.FormatPNG
		if strings.Contains(cc.Envelope.Command, "jpg") {
			target = ffmpeg.FormatJPEG
		}
		out, cerr := ffmpeg.Convert(ctx, data, target)
		if cerr != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("webp convert: %w", cerr)
		}
		if serr := d.Media.SendImage(ctx, cc.Envelope.ChatJID, quotedID, "", out); serr != nil {
			return fmt.Errorf("webp send: %w", serr)
		}
		return nil
	}
}

// ── tomp3 / toaudio / tovn / mp3 ───────────────────────────────────────

func (d *Deps) toAudioCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usage := "reply/attach video atau audio dengan caption " + uiCommand(prefix+"tomp3") + " (" + uiCommand(prefix+"tovn") + " buat voice note)"
		// tovn rides the core SendAudio(pctt) verb. tomp3 needs the explicit
		// audio/mpeg label, so its capability is checked BEFORE the download and
		// encode: a missing verb is a cheap full refund, never wasted CPU or a
		// burned charge on audio the adapter cannot label.
		voiceNote := cc.Envelope.Command == "tovn"
		var mimeSender AudioMimeSender
		if !voiceNote {
			cap, okCap := d.Media.(AudioMimeSender)
			if !okCap {
				return &dispatch.UsageError{Message: "mp3-nya belum bisa gua kirim nih, pakai " + uiCommand(prefix+"tovn") + " dulu ya"}
			}
			mimeSender = cap
		}
		data, quotedID, err := d.converterMedia(ctx, cc, usage,
			ingest.MediaVideo, ingest.MediaGif, ingest.MediaAudio, ingest.MediaVoiceNote)
		if err != nil {
			return err
		}
		// tovn produces a real OGG/Opus stream sent as ptt (v1 mislabeled an
		// mp3 as a voice note; WhatsApp expects Opus for ptt).
		if voiceNote {
			out, cerr := ffmpeg.Convert(ctx, data, ffmpeg.FormatOpus)
			if cerr != nil {
				cc.MarkMediaFailed()
				return fmt.Errorf("tovn: %w", cerr)
			}
			if serr := d.Media.SendAudio(ctx, cc.Envelope.ChatJID, quotedID, out, true); serr != nil {
				return fmt.Errorf("tovn send: %w", serr)
			}
			return nil
		}
		out, cerr := ffmpeg.Convert(ctx, data, ffmpeg.FormatMP3)
		if cerr != nil {
			cc.MarkMediaFailed()
			return fmt.Errorf("tomp3: %w", cerr)
		}
		if serr := mimeSender.SendAudioMime(ctx, cc.Envelope.ChatJID, quotedID, "audio/mpeg", out); serr != nil {
			return fmt.Errorf("tomp3 send: %w", serr)
		}
		return nil
	}
}

// ── textdoc / todoc ──────────────────────────────────────────────────────

func (d *Deps) textDocCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		usage := uiCommand(menuPrefix(env.Prefix)+"textdoc <teks>") + " - tulis teksnya abis command ya"
		text := strings.TrimSpace(env.RawArgs)
		// v1 also accepted the quoted message text as the source.
		if text == "" && env.Quoted != nil {
			text = strings.TrimSpace(env.Quoted.Text)
		}
		if text == "" {
			return &dispatch.UsageError{Message: usage}
		}
		if runes := []rune(text); len(runes) > textDocMaxChars {
			// Reject rather than silently truncate (v1 sliced to 50k).
			return &dispatch.UsageError{Message: fmt.Sprintf(
				"teks kepanjangan (%d karakter, maks %d). potong dulu ya", len(runes), textDocMaxChars)}
		}
		sender, okCap := d.Media.(DocumentMessenger)
		if !okCap {
			return &dispatch.UsageError{Message: "gua belum bisa kirim pdf-nya nih"}
		}
		// Helvetica (a built-in Type1 font) can only draw the Windows-1252 set
		// without embedding a font we do not ship. Refuse honestly rather than
		// silently swapping user text for '?'.
		if r, bad := unsupportedPDFRune(text); bad {
			return &dispatch.UsageError{Message: fmt.Sprintf(
				"karakter %q ga bisa gua tulis di pdf-nya nih, ganti huruf latin biasa ya atau kirim teksnya aja", string(r))}
		}
		buf := buildTextPDF(text)
		if err := sender.SendDocument(ctx, env.ChatJID, env.MessageID, "text.pdf", "application/pdf", buf); err != nil {
			return fmt.Errorf("textdoc send: %w", err)
		}
		return nil
	}
}

// ── PDF writer ─────────────────────────────────────────────────────────────
//
// A minimal PDF 1.4 writer: catalog, page tree, per-page content stream and a
// single Helvetica font. Ported from v1's textdoc algorithm but with a correct
// xref table (v1 labelled every object one slot off) and WinAnsi-encoded
// literals so non-ASCII text stays inside the byte string the font can render.
type pdfBuilder struct {
	buf     bytes.Buffer
	offsets []int
}

// addObject writes one indirect object and records its byte offset for the
// xref table.
func (p *pdfBuilder) addObject(body string) {
	p.offsets = append(p.offsets, p.buf.Len())
	fmt.Fprintf(&p.buf, "%d 0 obj\n%s\nendobj\n", len(p.offsets), body)
}

// finish appends the xref table and trailer. Object 1 is always the catalog.
func (p *pdfBuilder) finish() []byte {
	xrefStart := p.buf.Len()
	fmt.Fprintf(&p.buf, "xref\n0 %d\n", len(p.offsets)+1)
	p.buf.WriteString("0000000000 65535 f \n")
	for _, off := range p.offsets {
		fmt.Fprintf(&p.buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&p.buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n",
		len(p.offsets)+1, xrefStart)
	return p.buf.Bytes()
}

// A drawn line plus whether it is the last line of its logical paragraph. v1
// (helpers/Events/converter.js) stepped 14pt per wrapped line and an extra 7pt
// after each paragraph; a 7pt line step made 12pt text overlap.
type pdfLine struct {
	text    string
	paraEnd bool
}

const (
	pdfLineAdvance      = pdfLineHeight     // 14pt per wrapped line
	pdfParagraphAdvance = pdfLineHeight / 2 // 7pt between paragraphs
)

// buildTextPDF renders text to a valid PDF. Callers must first reject text with
// unsupportedPDFRune; every rune reaching here is WinAnsi-representable.
func buildTextPDF(text string) []byte {
	lines := wrapText(text)

	// Split the baselines into pages (v1 geometry: break before drawing when
	// the next baseline would fall below the bottom margin).
	var pages [][]pdfLine
	var current []pdfLine
	y := pdfPageHeight - pdfMarginY
	for _, line := range lines {
		if y < pdfMarginY {
			pages = append(pages, current)
			current = nil
			y = pdfPageHeight - pdfMarginY
		}
		current = append(current, line)
		y -= pdfLineAdvance
		if line.paraEnd {
			y -= pdfParagraphAdvance
		}
	}
	if len(current) > 0 {
		pages = append(pages, current)
	}
	if len(pages) == 0 {
		pages = append(pages, nil) // keep the page tree non-empty
	}

	p := &pdfBuilder{}
	p.buf.WriteString("%PDF-1.4\n")

	p.addObject("<< /Type /Catalog /Pages 2 0 R >>")

	kids := make([]string, len(pages))
	for i := range pages {
		kids[i] = fmt.Sprintf("%d 0 R", 3+i*2)
	}
	p.addObject(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>",
		strings.Join(kids, " "), len(pages)))

	fontObject := 3 + len(pages)*2
	for i, pageLines := range pages {
		pageObj := 3 + i*2
		contentObj := pageObj + 1
		p.addObject(fmt.Sprintf(
			"<< /Type /Page\n/Parent 2 0 R\n/MediaBox [0 0 %d %d]\n/Contents %d 0 R\n/Resources << /Font << /F1 %d 0 R >> >>\n>>",
			pdfPageWidth, pdfPageHeight, contentObj, fontObject))

		content := renderPageContent(pageLines)
		p.offsets = append(p.offsets, p.buf.Len())
		fmt.Fprintf(&p.buf, "%d 0 obj\n<< /Length %d >>\nstream\n", contentObj, len(content))
		p.buf.Write(content)
		p.buf.WriteString("endstream\nendobj\n")
	}

	// /Encoding /WinAnsiEncoding is required for the CP1252 0x80..0x9F glyphs
	// (é, em dash, curly quotes) to render; without it Helvetica falls back to
	// StandardEncoding and those bytes draw the wrong glyph.
	p.addObject("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")

	return p.finish()
}

// renderPageContent builds one page's content stream as raw bytes, WinAnsi-
// encoding each line so the Helvetica Type1 font can render it. The baseline
// steps pdfLineAdvance per line plus pdfParagraphAdvance after a paragraph end.
func renderPageContent(lines []pdfLine) []byte {
	var b bytes.Buffer
	y := pdfPageHeight - pdfMarginY
	for _, line := range lines {
		b.WriteString("BT /F1 ")
		b.WriteString(strconv.Itoa(pdfFontSize))
		b.WriteString(" Tf ")
		b.WriteString(strconv.Itoa(pdfMarginX))
		b.WriteByte(' ')
		b.WriteString(strconv.Itoa(y))
		b.WriteString(" Td (")
		b.WriteString(escapePDFLiteral(encodeWinAnsi(line.text)))
		b.WriteString(") Tj ET\n")
		y -= pdfLineAdvance
		if line.paraEnd {
			y -= pdfParagraphAdvance
		}
	}
	return b.Bytes()
}

// wrapText splits on newlines and wraps each logical line to the column width,
// marking the last wrapped line of each source line as a paragraph end (v1's
// extra 7pt gap).
func wrapText(text string) []pdfLine {
	var out []pdfLine
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		raw = strings.TrimRight(raw, "\r")
		wrapped := wrapPDFLine(raw)
		for i, w := range wrapped {
			out = append(out, pdfLine{text: w, paraEnd: i == len(wrapped)-1})
		}
	}
	return out
}

// wrapPDFLine word-wraps one logical line to pdfWrapChars. A single word longer
// than the budget is hard-split so no text is dropped.
func wrapPDFLine(line string) []string {
	if line == "" {
		return []string{""}
	}
	if len([]rune(line)) <= pdfWrapChars {
		return []string{line}
	}
	var out []string
	current := ""
	for _, word := range strings.Fields(line) {
		// Hard-split a word that cannot fit on its own line.
		for len([]rune(word)) > pdfWrapChars {
			if current != "" {
				out = append(out, current)
				current = ""
			}
			runes := []rune(word)
			out = append(out, string(runes[:pdfWrapChars]))
			word = string(runes[pdfWrapChars:])
		}
		switch {
		case current == "":
			current = word
		case len([]rune(current))+1+len([]rune(word)) <= pdfWrapChars:
			current += " " + word
		default:
			out = append(out, current)
			current = word
		}
	}
	if current != "" {
		out = append(out, current)
	}
	if len(out) == 0 {
		out = []string{line}
	}
	return out
}

// escapePDFLiteral escapes the three characters that terminate or nest a PDF
// literal string.
func escapePDFLiteral(s []byte) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, c := range s {
		switch c {
		case '\\', '(', ')':
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	return b.String()
}

// cp1252High maps the CP1252 0x80..0x9F code points (the only single-byte
// WinAnsi positions that are not Latin-1) to their byte value.
var cp1252High = map[rune]byte{
	'\u20AC': 0x80, '\u201A': 0x82, '\u0192': 0x83, '\u201E': 0x84,
	'\u2026': 0x85, '\u2020': 0x86, '\u2021': 0x87, '\u02C6': 0x88,
	'\u2030': 0x89, '\u0160': 0x8A, '\u2039': 0x8B, '\u0152': 0x8C,
	'\u017D': 0x8E, '\u2018': 0x91, '\u2019': 0x92, '\u201C': 0x93,
	'\u201D': 0x94, '\u2022': 0x95, '\u2013': 0x96, '\u2014': 0x97,
	'\u02DC': 0x98, '\u2122': 0x99, '\u0161': 0x9A, '\u203A': 0x9B,
	'\u0153': 0x9C, '\u017E': 0x9E, '\u0178': 0x9F,
}

// unsupportedPDFRune returns the first rune the Helvetica/WinAnsi writer cannot
// represent (and true), so the caller can refuse instead of substituting '?'.
func unsupportedPDFRune(s string) (rune, bool) {
	for _, r := range s {
		if r < 0x80 || (r >= 0xA0 && r <= 0xFF) {
			continue
		}
		if _, ok := cp1252High[r]; ok {
			continue
		}
		return r, true
	}
	return 0, false
}

// encodeWinAnsi maps text to the Windows-1252 bytes a Helvetica Type1 font can
// render. Callers guarantee representability via unsupportedPDFRune.
func encodeWinAnsi(s string) []byte {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		switch {
		case r < 0x80, r >= 0xA0 && r <= 0xFF:
			out = append(out, byte(r))
		default:
			out = append(out, cp1252High[r])
		}
	}
	return out
}
