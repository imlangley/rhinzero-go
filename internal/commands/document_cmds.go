// document_cmds.go — the PDF command family (v1 helpers/Events/tools.js
// register block: .docinfo/.fileinfo, .pdftext/.readpdf, .docask/.askpdf).
//
// Extraction runs through internal/media/document (native pdftotext/pdfinfo),
// never a Go PDF parser and never a new dependency.
//
// Wiring: RegisterDocumentCommands is the single entry point. This file does
// NOT register itself in builtin.go/RegisterAll — the parent threads it after
// handoff, so it never fights another writer for the registration line.
//
// Outcome contract (matches tts_cmds.go and the corrected dispatcher): the
// handler NEVER sends its own hint.
//   - "nothing to do / bad input" (no document, not a PDF, bad range, empty or
//     too-long question, password PDF, scan-with-no-text, Poppler missing, no
//     media adapter, AI offline) returns *dispatch.UsageError so the
//     dispatcher refunds in FULL and sends exactly ONE usage message.
//   - a real operation/send failure (provider error, send error, subprocess
//     failure) returns a plain error so the dispatcher owns the single failure
//     line and the refund.
//
// Neither path replies directly: a handler reply plus a returned error would
// double the user-visible message once the dispatcher correction lands.
package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/document"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// docCategory groups the family in .menu.
const docCategory = "utility"

// newDocumentExtractor builds the pdftotext/pdfinfo runner. It is a package
// variable only so tests can substitute the Run seam (no real binary needed);
// production always gets the native Poppler extractor.
var newDocumentExtractor = func() *document.Extractor { return &document.Extractor{} }

// RegisterDocumentCommands registers .docinfo/.fileinfo, .pdftext/.readpdf and
// .docask/.askpdf. Cost is sourced from credits (docinfo 0, pdftext 1,
// docask 5) — this file invents no cost.
func RegisterDocumentCommands(reg *dispatch.Registry, deps *Deps) error {
	d := &documentCommands{deps: deps}
	specs := []dispatch.RouteSpec{
		{Name: "docinfo", Aliases: []string{"fileinfo"}, Category: docCategory,
			Description: "Metadata dokumen (reply dokumen)", Handler: d.docInfo()},
		{Name: "pdftext", Aliases: []string{"readpdf"}, Category: docCategory,
			Description: "Ekstrak teks dari PDF (reply PDF)", Handler: d.pdfText()},
		{Name: "docask", Aliases: []string{"askpdf"}, Category: docCategory,
			Description: "Tanya isi dokumen PDF (AI)", Handler: d.docAsk()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// documentCommands is the handler set: Deps only, so a non-nil Deps is the
// sole wiring the parent must supply.
type documentCommands struct {
	deps *Deps
}

// documentPresent reports whether the envelope carries (or quotes) a document,
// mirroring v1 getQuotedDocumentBuffer's structural gate (is.document ||
// is.quoted?.document) before any download is attempted.
func documentPresent(env ingest.Envelope) bool {
	if env.Media.Kind == ingest.MediaDocument {
		return true
	}
	return env.Quoted != nil && env.Quoted.Media.Kind == ingest.MediaDocument
}

// documentMeta resolves name/mime/size from the attached document, falling
// back to the quoted one (v1 getQuotedDocumentMeta picks the same source).
func documentMeta(env ingest.Envelope) (name, mime string, size int) {
	mi := env.Media
	if env.Media.Kind != ingest.MediaDocument && env.Quoted != nil && env.Quoted.Media.Kind == ingest.MediaDocument {
		mi = env.Quoted.Media
	}
	return mi.FileName, mi.MimeType, int(mi.Size)
}

// resolveDocBytes downloads the envelope's document. A nil adapter or a failed
// download returns (nil, err): callers decide whether that is a usage hint
// (no adapter) or a real failure (download error).
func (d *documentCommands) resolveDocBytes(ctx context.Context, env ingest.Envelope) ([]byte, error) {
	if d.deps == nil || d.deps.DownloadMedia == nil {
		return nil, errors.New("document: media adapter belum siap")
	}
	data, _, err := d.deps.DownloadMedia(ctx, env)
	if err != nil {
		return nil, fmt.Errorf("document: download media: %w", err)
	}
	return data, nil
}

// classifyExtractErr maps an extraction failure onto the one honest
// user-facing usage hint; a plain read failure stays a real error so the
// dispatcher owns the failure line. size is the real buffer length, so the
// too-large hint can name the actual bytes and the limit instead of guessing.
func classifyExtractErr(err error, size int) error {
	switch {
	case errors.Is(err, document.ErrEncrypted):
		return &dispatch.UsageError{Message: "pdf-nya kekunci password nih, buka kuncinya dulu terus kirim ulang ya"}
	case errors.Is(err, document.ErrNoText):
		return &dispatch.UsageError{Message: "pdf ini ga ada teks yang kebaca nih, kemungkinan scan/gambar bukan pdf teks"}
	case errors.Is(err, document.ErrNotPDF):
		return &dispatch.UsageError{Message: "ini bukan pdf yang bener ya"}
	case errors.Is(err, document.ErrEmpty):
		return &dispatch.UsageError{Message: "file pdf-nya kosong atau ga kebaca nih"}
	case errors.Is(err, document.ErrTooLarge):
		return &dispatch.UsageError{Message: "pdf-nya kegedean nih. " +
			media.SizeHint(uint64(size), document.MaxPDFBytes)}
	case errors.Is(err, document.ErrDependencyMissing):
		return &dispatch.UsageError{Message: "baca pdf-nya belum aktif nih, bilang owner ya buat ngaktifinnya"}
	case errors.Is(err, document.ErrRange):
		return &dispatch.UsageError{Message: "range halamannya ga bener nih, cek angkanya ya"}
	default:
		return fmt.Errorf("document: %w", err)
	}
}

// runExtract validates PDF magic BEFORE extraction (never a fake OCR: a scan
// returns ErrNoText) and maps every failure through classifyExtractErr. An
// explicit range stays authoritative; only an empty range + question uses the
// automatic docask scan/rank path.
func (d *documentCommands) runExtract(ctx context.Context, env ingest.Envelope, data []byte, name, mime string, rng *document.PageRange, question string) (document.Result, error) {
	if !document.IsPDFDocument(mime, name, data) {
		return document.Result{}, &dispatch.UsageError{Message: "file ini bukan pdf yang bisa gua baca ya"}
	}
	// Magic-check the real bytes too: a .pdf name with non-PDF bytes must not
	// reach the extractor (task: InputPDF must magic validate before extract).
	if err := document.ValidatePDF(data); err != nil {
		return document.Result{}, classifyExtractErr(err, len(data))
	}
	ex := d.extractor()
	if err := ex.Available(); err != nil {
		return document.Result{}, classifyExtractErr(err, len(data))
	}
	var res document.Result
	var err error
	if rng == nil && question != "" {
		res, err = ex.ExtractForQuestion(ctx, data, question)
	} else {
		res, err = ex.Extract(ctx, data, rng)
	}
	if err != nil {
		return document.Result{}, classifyExtractErr(err, len(data))
	}
	return res, nil
}

// extractor returns the per-instance seam when wired, else the native
// package-default extractor. Production leaves the seam nil.
func (d *documentCommands) extractor() *document.Extractor {
	if d != nil && d.deps != nil && d.deps.DocExtractor != nil {
		return d.deps.DocExtractor
	}
	return newDocumentExtractor()
}

// sendText sends the result as a chat bubble when it fits the direct-chat
// budget, else as a .txt document (v1 sendTextOrDocument). A missing document
// sender degrades to a usage hint, never a mis-send.
func (d *documentCommands) sendText(ctx context.Context, cc *dispatch.CommandContext, text, baseName string) error {
	env := cc.Envelope
	if len([]rune(text)) <= document.MaxDirectChatChars {
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, text)
	}
	doc, ok := d.deps.Media.(DocumentMessenger)
	if !ok {
		return &dispatch.UsageError{Message: "hasilnya kepanjangan buat jadi pesan nih, dan kirim dokumennya belum bisa di chat ini"}
	}
	fileName := document.SanitizeMeta(baseName, "pdf") + ".txt"
	if err := doc.SendDocument(ctx, env.ChatJID, env.MessageID, fileName, "text/plain", []byte(text)); err != nil {
		return fmt.Errorf("document: send text document: %w", err)
	}
	dispatch.RecordEffect(ctx)
	return nil
}

// ── .docinfo / .fileinfo (zero-cost) ───────────────────────────────────────

func (d *documentCommands) docInfo() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if !documentPresent(env) {
			prefix := menuPrefix(env.Prefix)
			return &dispatch.UsageError{Message: "gua bakal cek info dokumen dari reply lu ya\n\ncara pake:\n" + uiItem(uiCommand(prefix+"docinfo")+" (reply dokumen)") + "\n" + uiItem(uiCommand(prefix+"fileinfo")+" (reply dokumen)")}
		}
		name, mime, size := documentMeta(env)
		// isPdf prefers the real bytes; when the download is unavailable the
		// mime/name check still answers truthfully (v1 isPdfDocument order).
		data, err := d.resolveDocBytes(ctx, env)
		if err != nil {
			data = nil
		}
		if len(data) > 0 && size == 0 {
			size = len(data)
		}
		isPDF := document.IsPDFDocument(mime, name, data)
		card := document.FormatDocumentInfo(name, mime, size, isPDF)
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, card)
	}
}

// ── .pdftext / .readpdf (cost 1) ───────────────────────────────────────────

func (d *documentCommands) pdfText() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		rng, err := document.ParsePageRange(env.RawArgs)
		if err != nil {
			return &dispatch.UsageError{Message: "range halamannya ga bener nih, cek angkanya ya"}
		}
		if !documentPresent(env) {
			prefix := menuPrefix(env.Prefix)
			return &dispatch.UsageError{Message: "gua bakal ambil teks dari pdf reply lu ya\n\ncara pake:\n" + uiItem(uiCommand(prefix+"pdftext 23-30")+" (reply pdf)") + "\n" + uiItem(uiCommand(prefix+"readpdf hal 23-30")+" (reply pdf)")}
		}
		data, derr := d.resolveDocBytes(ctx, env)
		if derr != nil {
			// Adapter absent is a usage hint; a real download error is not.
			if d.deps == nil || d.deps.DownloadMedia == nil {
				return &dispatch.UsageError{Message: "gua belum bisa ngambil dokumennya nih, bentar ya"}
			}
			return derr
		}
		name, mime, _ := documentMeta(env)
		res, xerr := d.runExtract(ctx, env, data, name, mime, rng, "")
		if xerr != nil {
			return xerr
		}
		text := document.BuildTextOutput(res)
		ctx = resultRefContext(ctx, "document_text", text, "")
		return d.sendText(ctx, cc, text, name)
	}
}

// ── .docask / .askpdf (cost 5) ─────────────────────────────────────────────

func (d *documentCommands) docAsk() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		rawQuestion, rng, aerr := document.SplitDocAskArgs(env.RawArgs)
		if aerr != nil {
			return &dispatch.UsageError{Message: "range halamannya ga bener nih, cek angkanya ya"}
		}
		question, verr := document.ValidateQuestion(rawQuestion)
		if verr != nil {
			if errors.Is(verr, document.ErrQuestionEmpty) {
				prefix := menuPrefix(env.Prefix)
				return &dispatch.UsageError{Message: "pertanyaannya kosong nih. contoh: " + uiCommand(prefix+"docask ringkas isi dokumen ini")}
			}
			return &dispatch.UsageError{Message: verr.Error()}
		}
		if !documentPresent(env) {
			prefix := menuPrefix(env.Prefix)
			return &dispatch.UsageError{Message: "reply pdf-nya dulu terus tanya isinya ya\n\ncara pake:\n" + uiItem(uiCommand(prefix+"docask 23-30|ringkas isi dokumen ini")+" (reply pdf)") + "\n" + uiItem(uiCommand(prefix+"askpdf hal 23-30 apa poin pentingnya?")+" (reply pdf)")}
		}
		if d.deps == nil || d.deps.AI == nil || d.deps.AI.Provider == nil || d.deps.AI.DB == nil || d.deps.AI.Tools == nil {
			return &dispatch.UsageError{Message: "AI-nya lagi ga bisa dipakai nih, bentar ya"}
		}
		data, derr := d.resolveDocBytes(ctx, env)
		if derr != nil {
			if d.deps == nil || d.deps.DownloadMedia == nil {
				return &dispatch.UsageError{Message: "gua belum bisa ngambil dokumennya nih, bentar ya"}
			}
			return derr
		}
		name, mime, _ := documentMeta(env)
		res, xerr := d.runExtract(ctx, env, data, name, mime, rng, question)
		if xerr != nil {
			return xerr
		}

		// v1 tools.js:174-205 calls ai() with the full document prompt, the
		// sender/chat ids and enableWebSearch:false. That is the engine turn:
		// retained chat history + summary, Main model routing, no tools. The
		// document body stays untrusted context and the question is the only
		// new instruction.
		prompt := document.DocumentContextPrompt(res.SourceLabel(), document.ContextText(res.Text), question)
		result, rerr := d.deps.AI.RunTurn(ctx, pel.TurnRequest{
			ChatJID:     env.ChatJID,
			SenderJID:   env.SenderJID,
			Text:        prompt,
			ForceDirect: true,
			ToolContext: ai.ToolContext{
				ChatJID:   env.ChatJID,
				SenderJID: env.SenderJID,
				IsGroup:   env.IsGroup,
				IsOwner:   cc.IsOwner,
				IsAdmin:   cc.IsGroupAdmin,
				HasMedia:  true,
			},
			Turn: d.deps.buildTurnContext(ctx, cc),
		})
		if rerr != nil {
			if errors.Is(rerr, pel.ErrEmptyCompletion) {
				return &dispatch.UsageError{Message: "gua belum dapet jawabannya nih, ulang pertanyaannya ya"}
			}
			return aiConfigError(fmt.Errorf("document: docask completion: %w", rerr))
		}
		answer := strings.TrimSpace(result.Text)
		if answer == "" {
			return &dispatch.UsageError{Message: "gua belum dapet jawabannya nih, ulang pertanyaannya ya"}
		}
		ctx = resultRefContext(ctx, "document_analysis", answer, "")
		return d.sendText(ctx, cc, answer, name)
	}
}
