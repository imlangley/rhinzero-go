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
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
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
// dispatcher owns the failure line.
func classifyExtractErr(err error) error {
	switch {
	case errors.Is(err, document.ErrEncrypted):
		return &dispatch.UsageError{Message: "PDF-nya kekunci password. unlock dulu abis itu kirim lagi 🔒"}
	case errors.Is(err, document.ErrNoText):
		return &dispatch.UsageError{Message: "PDF ini ga punya teks yang kebaca. kemungkinan scan/gambar, bukan PDF teks."}
	case errors.Is(err, document.ErrNotPDF):
		return &dispatch.UsageError{Message: "ini bukan PDF valid."}
	case errors.Is(err, document.ErrEmpty):
		return &dispatch.UsageError{Message: "file PDF-nya kosong atau ga kebaca."}
	case errors.Is(err, document.ErrTooLarge):
		return &dispatch.UsageError{Message: "PDF kegedean. maksimal 15 MB."}
	case errors.Is(err, document.ErrDependencyMissing):
		return &dispatch.UsageError{Message: "fitur PDF belum tersedia di server ini (pdftotext belum dipasang)."}
	case errors.Is(err, document.ErrRange):
		return &dispatch.UsageError{Message: "range halaman PDF ga valid."}
	default:
		return fmt.Errorf("document: %w", err)
	}
}

// runExtract validates PDF magic BEFORE extraction (never a fake OCR: a scan
// returns ErrNoText) and maps every failure through classifyExtractErr.
func (d *documentCommands) runExtract(ctx context.Context, env ingest.Envelope, data []byte, name, mime string, rng *document.PageRange) (document.Result, error) {
	if !document.IsPDFDocument(mime, name, data) {
		return document.Result{}, &dispatch.UsageError{Message: "file ini bukan PDF yang support dibaca."}
	}
	// Magic-check the real bytes too: a .pdf name with non-PDF bytes must not
	// reach the extractor (task: InputPDF must magic validate before extract).
	if err := document.ValidatePDF(data); err != nil {
		return document.Result{}, classifyExtractErr(err)
	}
	ex := newDocumentExtractor()
	if err := ex.Available(); err != nil {
		return document.Result{}, classifyExtractErr(err)
	}
	res, err := ex.Extract(ctx, data, rng)
	if err != nil {
		return document.Result{}, classifyExtractErr(err)
	}
	return res, nil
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
		return &dispatch.UsageError{Message: "adapter belum bisa kirim dokumen (butuh SendDocument) 🙏"}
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
			return &dispatch.UsageError{Message: "rhin bakal cek info dokumen yang lu reply\n\ncara pake:\n- .docinfo (reply dokumen)\n- .fileinfo (reply dokumen)"}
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
			return &dispatch.UsageError{Message: "range halaman PDF ga valid."}
		}
		if !documentPresent(env) {
			return &dispatch.UsageError{Message: "rhin bakal extract teks dari PDF yang lu reply\n\ncara pake:\n- .pdftext 23-30 (reply PDF)\n- .readpdf hal 23-30 (reply PDF)"}
		}
		data, derr := d.resolveDocBytes(ctx, env)
		if derr != nil {
			// Adapter absent is a usage hint; a real download error is not.
			if d.deps == nil || d.deps.DownloadMedia == nil {
				return &dispatch.UsageError{Message: "adapter media belum siap, butuh koneksi WA aktif 🤖"}
			}
			return derr
		}
		name, mime, _ := documentMeta(env)
		res, xerr := d.runExtract(ctx, env, data, name, mime, rng)
		if xerr != nil {
			return xerr
		}
		return d.sendText(ctx, cc, document.BuildTextOutput(res), name)
	}
}

// ── .docask / .askpdf (cost 5) ─────────────────────────────────────────────

func (d *documentCommands) docAsk() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		rawQuestion, rng, aerr := document.SplitDocAskArgs(env.RawArgs)
		if aerr != nil {
			return &dispatch.UsageError{Message: "range halaman PDF ga valid."}
		}
		question, verr := document.ValidateQuestion(rawQuestion)
		if verr != nil {
			return &dispatch.UsageError{Message: verr.Error()}
		}
		if !documentPresent(env) {
			return &dispatch.UsageError{Message: "reply PDF lalu tanya isi dokumennya\n\ncara pake:\n- .docask 23-30|ringkas isi dokumen ini (reply PDF)\n- .askpdf hal 23-30 apa poin pentingnya? (reply PDF)"}
		}
		if d.deps == nil || d.deps.AI == nil || d.deps.AI.Provider == nil {
			return &dispatch.UsageError{Message: "fitur AI lagi offline nih, coba lagi nanti ya 🙏"}
		}
		data, derr := d.resolveDocBytes(ctx, env)
		if derr != nil {
			if d.deps == nil || d.deps.DownloadMedia == nil {
				return &dispatch.UsageError{Message: "adapter media belum siap, butuh koneksi WA aktif 🤖"}
			}
			return derr
		}
		name, mime, _ := documentMeta(env)
		res, xerr := d.runExtract(ctx, env, data, name, mime, rng)
		if xerr != nil {
			return xerr
		}

		// Untrusted-data prompt: answer only from the document, no web tools,
		// no prior chat history (v1 tools.js:187-196).
		prompt := document.DocumentContextPrompt(document.RangeLabel(res.Range), document.ContextText(res.Text), question)
		msgs, cerr := d.composeDocAsk(prompt)
		if cerr != nil {
			return cerr
		}
		resp, perr := d.deps.AI.Provider.Complete(ctx, ai.ChatRequest{
			Tier:      ai.TierMain,
			Messages:  msgs,
			MaxTokens: d.deps.AI.Config.MaxTokens,
		})
		if perr != nil {
			return aiConfigError(fmt.Errorf("document: docask completion: %w", perr))
		}
		answer := strings.TrimSpace(resp.Text)
		if answer == "" {
			return &dispatch.UsageError{Message: "ga dapet jawaban dari AI, coba lagi 🙏"}
		}
		return d.sendText(ctx, cc, answer, name)
	}
}

// composeDocAsk builds the direct-path system prompt from a COPY of the
// engine's base prompt (shared Engine.Prompt is never mutated) with live
// operator names re-resolved from the config manager, and appends the document
// turn as the sole user message — no history sideload.
func (d *documentCommands) composeDocAsk(prompt string) ([]ai.Message, error) {
	base := d.deps.AI.PromptWithLiveNames() // value copy; shared prompt stays untouched
	base.Path = ai.PathDirectDefault
	system, err := composer.Compose(base)
	if err != nil {
		return nil, fmt.Errorf("document: compose prompt: %w", err)
	}
	return append(system, ai.Message{Role: ai.RoleUser, Text: prompt}), nil
}
