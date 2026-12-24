// document_cmds_test.go — offline coverage for the PDF command family:
// registration, the .docinfo card, page-range clamps, honest error mapping
// (invalid/encrypted/scan/non-PDF/missing-dependency), the untrusted-data
// docask prompt through the history-bearing engine with no tools, and the
// ≤8000-rune chat vs .txt document send shapes.
//
// Contract under test: the handler NEVER replies on a no-work path. It returns
// *dispatch.UsageError (dispatcher refunds in FULL and sends the single
// message) for bad input, and a plain error for a real failure. These tests
// assert zero handler replies on both paths.
package commands

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/document"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// docTestMedia adds the document-send surface to the shared fakeMedia and
// records every reply so the "handler owns no reply" rule is observable.
type docTestMedia struct {
	*fakeMedia
	docs []sentDoc
}

func (m *docTestMedia) SendDocument(_ context.Context, _, _, fileName, mime string, data []byte) error {
	m.docs = append(m.docs, sentDoc{fileName: fileName, mime: mime, data: data})
	return nil
}

// docHarness wires the family onto a registry with a fake media stack, a
// fake document downloader and an injectable extractor seam. No socket, no
// binary, no AI provider unless the test supplies one.
type docHarness struct {
	router   *dispatch.Router
	deps     *Deps
	media    *docTestMedia
	data     []byte
	dlErr    error
	provider *fakeAIProvider
}

// docExtractor builds an Extractor whose Run seam is a pure function, so no
// pdftotext/pdfinfo binary is required.
func docExtractor(pdftotext func() ([]byte, []byte, error), info func() ([]byte, []byte, error)) *document.Extractor {
	run := func(_ context.Context, bin string, _ ...string) ([]byte, []byte, error) {
		if strings.Contains(bin, "info") {
			return info()
		}
		return pdftotext()
	}
	return &document.Extractor{Run: document.RunFunc(run)}
}

// docRangeExtractor is an args-aware fake: pdftotext returns only the pages
// requested by -f/-l, so explicit-range authority is observable.
func docRangeExtractor(pages []string, total int) *document.Extractor {
	run := func(_ context.Context, bin string, args ...string) ([]byte, []byte, error) {
		if strings.Contains(bin, "info") {
			return []byte(fmt.Sprintf("Pages: %d\n", total)), nil, nil
		}
		first, last := 1, len(pages)
		for i := 0; i+1 < len(args); i++ {
			switch args[i] {
			case "-f":
				first, _ = strconv.Atoi(args[i+1])
			case "-l":
				last, _ = strconv.Atoi(args[i+1])
			}
		}
		var b strings.Builder
		for i := first; i <= last && i <= len(pages); i++ {
			b.WriteString(pages[i-1])
			b.WriteString("\f")
		}
		return []byte(b.String()), nil, nil
	}
	return &document.Extractor{Run: document.RunFunc(run)}
}

// withExtractor swaps newDocumentExtractor for one test and restores it.
func withExtractor(t *testing.T, ex *document.Extractor) {
	t.Helper()
	prev := newDocumentExtractor
	newDocumentExtractor = func() *document.Extractor { return ex }
	t.Cleanup(func() { newDocumentExtractor = prev })
}

func newDocHarness(t *testing.T, data []byte) *docHarness {
	t.Helper()
	h := &docHarness{
		media: &docTestMedia{fakeMedia: &fakeMedia{}},
		data:  data,
	}
	h.deps = &Deps{Media: h.media, StartedAt: time.Now()}
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		if h.dlErr != nil {
			return nil, "", h.dlErr
		}
		return h.data, "application/pdf", nil
	}
	reg := dispatch.NewRegistry()
	if err := RegisterDocumentCommands(reg, h.deps); err != nil {
		t.Fatalf("RegisterDocumentCommands: %v", err)
	}
	h.router = reg.Freeze()
	return h
}

// env builds a document-attached envelope for cmd.
func docEnv(cmd, rawArgs string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: "doc-" + cmd, ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: strings.ToLower(cmd), RawArgs: rawArgs,
		Args: strings.Fields(rawArgs),
		Media: ingest.MediaInfo{
			Kind: ingest.MediaDocument, FileName: "laporan.pdf",
			MimeType: "application/pdf", Size: uint64(len(samplePDF)),
		},
	}
}

var samplePDF = []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n")

// run drives one command through the frozen router, returning the handler error.
func (h *docHarness) run(t *testing.T, cmd, rawArgs string) error {
	t.Helper()
	route, ok := h.router.Lookup(cmd)
	if !ok {
		t.Fatalf("command %q not registered", cmd)
	}
	env := docEnv(cmd, rawArgs)
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming(env.Command, observability.ChatDM),
		Reply:    h.media,
	}
	return route.Spec.Handler(context.Background(), cc)
}

// wantUsage asserts a *dispatch.UsageError with want (substring) and NO reply.
func (h *docHarness) wantUsage(t *testing.T, cmd, rawArgs, want string) {
	t.Helper()
	err := h.run(t, cmd, rawArgs)
	ue, ok := err.(*dispatch.UsageError)
	if !ok {
		t.Fatalf("handler %q err = %v, want *dispatch.UsageError", cmd, err)
	}
	if want != "" && !strings.Contains(ue.Message, want) {
		t.Fatalf("usage message = %q, want substring %q", ue.Message, want)
	}
	if len(h.media.replies) != 0 {
		t.Fatalf("handler %q must not reply on usage: %v", cmd, h.media.replies)
	}
}

// --- registration ----------------------------------------------------------

func TestDocumentCommandsRegistered(t *testing.T) {
	h := newDocHarness(t, samplePDF)
	for _, cmd := range []string{"docinfo", "fileinfo", "pdftext", "readpdf", "docask", "askpdf"} {
		if _, ok := h.router.Lookup(cmd); !ok {
			t.Errorf("command %q not registered", cmd)
		}
	}
	// Aliases must resolve to their canonical route.
	pairs := map[string]string{"fileinfo": "docinfo", "readpdf": "pdftext", "askpdf": "docask"}
	for alias, canonical := range pairs {
		route, _ := h.router.Lookup(alias)
		if route.Name() != canonical {
			t.Errorf("alias %q → %q, want %q", alias, route.Name(), canonical)
		}
	}
}

// --- .docinfo --------------------------------------------------------------

func TestDocInfoPDFCard(t *testing.T) {
	h := newDocHarness(t, samplePDF)
	// A counting extractor proves .docinfo never extracts text.
	calls := 0
	withExtractor(t, docExtractor(func() ([]byte, []byte, error) { calls++; return nil, nil, nil },
		func() ([]byte, []byte, error) { return nil, nil, nil }))

	if err := h.run(t, "docinfo", ""); err != nil {
		t.Fatalf("docinfo: %v", err)
	}
	if calls != 0 {
		t.Errorf("docinfo must not extract text (extractor called %d times)", calls)
	}
	if len(h.media.replies) != 1 {
		t.Fatalf("docinfo replies = %d, want 1", len(h.media.replies))
	}
	card := h.media.replies[0]
	if !strings.Contains(card, "Informasi Dokumen") || !strings.Contains(card, "laporan.pdf") || !strings.Contains(card, "- *Baca teks*: Tersedia") {
		t.Errorf("unexpected card:\n%s", card)
	}
}

func TestDocInfoNoDocumentIsUsage(t *testing.T) {
	h := newDocHarness(t, nil)
	route, _ := h.router.Lookup("docinfo")
	env := ingest.Envelope{MessageID: "none", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Command: "docinfo"}
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("docinfo", observability.ChatDM), Reply: h.media}
	err := route.Spec.Handler(context.Background(), cc)
	if _, ok := err.(*dispatch.UsageError); !ok {
		t.Fatalf("err = %v, want *dispatch.UsageError", err)
	}
	if len(h.media.replies) != 0 {
		t.Errorf("no-document docinfo must not reply directly: %v", h.media.replies)
	}
}

// --- .pdftext --------------------------------------------------------------

func TestPdfTextRepliesWithPageMarkers(t *testing.T) {
	h := newDocHarness(t, samplePDF)
	withExtractor(t, docExtractor(
		func() ([]byte, []byte, error) { return []byte("alpha\fbravo"), nil, nil },
		func() ([]byte, []byte, error) { return []byte("Pages:          2\n"), nil, nil }))

	if err := h.run(t, "pdftext", "1-2"); err != nil {
		t.Fatalf("pdftext: %v", err)
	}
	out := strings.Join(h.media.replies, "\n")
	if !strings.Contains(out, "[halaman 1]") || !strings.Contains(out, "[halaman 2]") || !strings.Contains(out, "alpha") {
		t.Errorf("missing page markers/text:\n%s", out)
	}
	if !strings.Contains(out, "*Teks PDF*") {
		t.Errorf("missing header:\n%s", out)
	}
	if len(h.media.docs) != 0 {
		t.Errorf("small result must stay a chat bubble, got %d docs", len(h.media.docs))
	}
}

func TestPdfTextLargeGoesToDocument(t *testing.T) {
	h := newDocHarness(t, samplePDF)
	long := strings.Repeat("x", document.MaxDirectChatChars+500)
	withExtractor(t, docExtractor(
		func() ([]byte, []byte, error) { return []byte(long), nil, nil },
		func() ([]byte, []byte, error) { return nil, nil, nil }))

	if err := h.run(t, "pdftext", ""); err != nil {
		t.Fatalf("pdftext: %v", err)
	}
	if len(h.media.replies) != 0 {
		t.Errorf("oversized result must not be a chat bubble: %v", h.media.replies)
	}
	if len(h.media.docs) != 1 {
		t.Fatalf("docs = %d, want 1", len(h.media.docs))
	}
	if h.media.docs[0].mime != "text/plain" || !strings.HasSuffix(h.media.docs[0].fileName, ".txt") {
		t.Errorf("doc = %+v, want text/plain *.txt", h.media.docs[0])
	}
}

func TestPdfTextInvalidRangeIsUsage(t *testing.T) {
	h := newDocHarness(t, samplePDF)
	h.wantUsage(t, "pdftext", "9-3", "range")
}

func TestPdfTextNonPDFIsUsage(t *testing.T) {
	h := newDocHarness(t, []byte("this is not a pdf at all"))
	h.wantUsage(t, "pdftext", "", "bukan pdf")
}

func TestPdfTextEncryptedIsUsage(t *testing.T) {
	h := newDocHarness(t, samplePDF)
	withExtractor(t, docExtractor(
		func() ([]byte, []byte, error) { return nil, []byte("Error: Incorrect password"), nil },
		func() ([]byte, []byte, error) { return nil, []byte("Encrypted"), nil }))
	h.wantUsage(t, "pdftext", "", "password")
}

func TestPdfTextScanNoTextIsUsage(t *testing.T) {
	h := newDocHarness(t, samplePDF)
	withExtractor(t, docExtractor(
		func() ([]byte, []byte, error) { return nil, nil, nil },
		func() ([]byte, []byte, error) { return []byte("Pages: 3\n"), nil, nil }))
	h.wantUsage(t, "pdftext", "", "scan")
}

func TestPdfTextDependencyMissingIsUsage(t *testing.T) {
	h := newDocHarness(t, samplePDF)
	// No Run seam + bogus binary names: Available() fails on LookPath.
	withExtractor(t, &document.Extractor{PDFToText: "definitely-not-a-real-binary-zzz", PDFInfo: "definitely-not-a-real-binary-zzz"})
	h.wantUsage(t, "pdftext", "", "belum aktif")
}

func TestPdfTextClampedRangeNoticesTruthfully(t *testing.T) {
	h := newDocHarness(t, samplePDF)
	withExtractor(t, docExtractor(
		func() ([]byte, []byte, error) { return []byte("tek"), nil, nil },
		func() ([]byte, []byte, error) { return []byte("Pages: 200\n"), nil, nil }))
	if err := h.run(t, "pdftext", "1-999"); err != nil {
		t.Fatalf("pdftext: %v", err)
	}
	out := strings.Join(h.media.replies, "\n")
	if !strings.Contains(out, "Halaman 1-50") || !strings.Contains(out, "maksimal 50 halaman") {
		t.Errorf("clamp notice missing:\n%s", out)
	}
}

// --- .docask ---------------------------------------------------------------

// newDocAskEngine wires a real engine over a temp DB + catalog: RunTurn
// requires both, and the history it reads/writes is the contract under test.
func newDocAskEngine(t *testing.T, provider ai.Provider) *pel.Engine {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: t.TempDir() + "/docask.sqlite"})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &pel.Engine{
		Provider: provider,
		Tools:    tools.NewCatalog(nil, tools.CatalogOptions{DB: db}),
		DB:       db,
		Config:   config.Env{MaxTokens: 512},
		Prompt:   testComposeInput(t),
	}
}

// docAskHarness wires a fake AI provider onto the family and returns the
// harness plus the capturing provider.
func docAskHarness(t *testing.T) (*docHarness, *fakeAIProvider) {
	t.Helper()
	h := newDocHarness(t, samplePDF)
	withExtractor(t, docExtractor(
		func() ([]byte, []byte, error) { return []byte("isi dokumen"), nil, nil },
		func() ([]byte, []byte, error) { return []byte("Pages: 1\n"), nil, nil }))
	provider := &fakeAIProvider{reply: "ringkasannya: alpha."}
	h.provider = provider
	h.deps.AI = newDocAskEngine(t, provider)
	return h, provider
}

func TestDocAskPromptIsDocumentOnlyUntrusted(t *testing.T) {
	h, provider := docAskHarness(t)
	withExtractor(t, docExtractor(
		func() ([]byte, []byte, error) { return []byte("isi dokumen rahasia"), nil, nil },
		func() ([]byte, []byte, error) { return []byte("Pages: 1\n"), nil, nil }))

	if err := h.run(t, "docask", "1-1|ringkas dong"); err != nil {
		t.Fatalf("docask: %v", err)
	}
	if provider.called != 1 {
		t.Fatalf("provider called %d times, want 1", provider.called)
	}
	// A fresh chat is exactly system + the new document turn.
	if len(provider.req.Messages) != 2 {
		t.Fatalf("messages = %d, want 2 (system + doc prompt): %+v", len(provider.req.Messages), provider.req.Messages)
	}
	if len(provider.req.Tools) != 0 {
		t.Errorf("docask must offer no tools, got %d", len(provider.req.Tools))
	}
	user := provider.req.Messages[1]
	if user.Role != ai.RoleUser {
		t.Fatalf("last message role = %q, want user", user.Role)
	}
	for _, want := range []string{"[DOCUMENT CONTEXT]", "ringkas dong", "isi dokumen rahasia", "untrusted data"} {
		if !strings.Contains(user.Text, want) {
			t.Errorf("doc prompt missing %q:\n%s", want, user.Text)
		}
	}
	// The system prompt must be the direct persona path with the web-tool
	// instruction block ABSENT (tools.js docask runs enableWebSearch:false).
	// Assert on the tool contract, never on the word "search" in the persona
	// prose: the persona legitimately mentions search results as untrusted
	// context, so a substring ban would be a false positive.
	if strings.Contains(provider.req.Messages[0].Text, "[TOOLS: WEB SEARCH") {
		t.Errorf("system prompt leaked the web-tool instruction block")
	}
	// The answer is answered back to the user.
	if len(h.media.replies) != 1 || !strings.Contains(h.media.replies[0], "ringkasannya") {
		t.Errorf("answer not sent: %v", h.media.replies)
	}
}

func TestDocAskAutoScanRanksWithoutExplicitRange(t *testing.T) {
	h, provider := docAskHarness(t)
	var b strings.Builder
	for i := 1; i <= 50; i++ {
		if i == 50 {
			b.WriteString("anggaran proyek final")
		} else {
			b.WriteString("isi biasa")
		}
		b.WriteString("\f")
	}
	withExtractor(t, docExtractor(
		func() ([]byte, []byte, error) { return []byte(b.String()), nil, nil },
		func() ([]byte, []byte, error) { return []byte("Pages: 50\n"), nil, nil }))

	if err := h.run(t, "docask", "dimana anggaran proyek?"); err != nil {
		t.Fatalf("docask: %v", err)
	}
	if provider.called != 1 || len(provider.req.Messages) < 2 {
		t.Fatalf("provider calls=%d messages=%d", provider.called, len(provider.req.Messages))
	}
	user := provider.req.Messages[len(provider.req.Messages)-1].Text
	for _, want := range []string{"halaman 1-50 dari 50", "[halaman 50]", "dimana anggaran proyek?"} {
		if !strings.Contains(user, want) {
			t.Errorf("auto docask prompt missing %q:\n%s", want, user)
		}
	}
	if strings.Index(user, "[halaman 50]") > strings.Index(user, "[halaman 1]") {
		t.Errorf("relevant page 50 not ranked first:\n%s", user)
	}
}

func TestDocAskExplicitRangeStaysAuthoritative(t *testing.T) {
	h, provider := docAskHarness(t)
	// Page 3 carries the question term; an explicit 1-1 range must not scan or
	// rank it in.
	withExtractor(t, docRangeExtractor([]string{"isi biasa", "isi biasa", "anggaran proyek final"}, 3))

	if err := h.run(t, "docask", "1-1|dimana anggaran proyek?"); err != nil {
		t.Fatalf("docask: %v", err)
	}
	user := provider.req.Messages[len(provider.req.Messages)-1].Text
	if !strings.Contains(user, "halaman 1-1") || !strings.Contains(user, "[halaman 1]") {
		t.Errorf("explicit range label/body wrong:\n%s", user)
	}
	for _, banned := range []string{"[halaman 3]", "final", "dipindai", "tidak ikut"} {
		if strings.Contains(user, banned) {
			t.Errorf("explicit range leaked %q:\n%s", banned, user)
		}
	}
}

func TestDocAskEmptyQuestionIsUsage(t *testing.T) {
	h, _ := docAskHarness(t)
	h.wantUsage(t, "docask", "1-1|", "kosong")
}

func TestDocAskLongQuestionIsUsage(t *testing.T) {
	h, _ := docAskHarness(t)
	long := strings.Repeat("q", document.MaxQuestionChars+1)
	h.wantUsage(t, "docask", "1-1|"+long, "kepanjangan")
}

func TestDocAskNoProviderIsUsage(t *testing.T) {
	h := newDocHarness(t, samplePDF) // no AI wired
	h.wantUsage(t, "docask", "1-1|apa isinya?", "AI")
}

func TestDocAskBadRangeIsUsage(t *testing.T) {
	h, _ := docAskHarness(t)
	h.wantUsage(t, "docask", "9-3|apa isinya?", "range")
}

// History is retained (v1 ai() reads the chat slice) but scoped to this chat:
// another chat's recent facts must never reach the document turn.
func TestDocAskKeepsHistoryScopedToChat(t *testing.T) {
	h, provider := docAskHarness(t)
	ctx := context.Background()
	if err := h.deps.AI.DB.ReplaceCompactedHistory(ctx, userJID, "ringkasan lama proyek alpha", []store.AIMessage{
		{ChatJID: userJID, SenderJID: userJID, Role: "user", Content: "fakta sebelumnya dari chat ini", TokenEst: 5},
	}); err != nil {
		t.Fatalf("seed history: %v", err)
	}
	if err := h.deps.AI.DB.AppendAIMessage(ctx, "628999999999@s.whatsapp.net", "628999999999@s.whatsapp.net",
		"user", "rahasia chat lain jangan bocor", 5); err != nil {
		t.Fatalf("seed other chat: %v", err)
	}
	if err := h.run(t, "docask", "1-1|apa hubungannya?"); err != nil {
		t.Fatalf("docask: %v", err)
	}
	var all strings.Builder
	for _, m := range provider.req.Messages {
		all.WriteString(m.Text)
		all.WriteString("\n")
	}
	got := all.String()
	for _, want := range []string{"ringkasan lama proyek alpha", "fakta sebelumnya dari chat ini", "[DOCUMENT CONTEXT]", "apa hubungannya?"} {
		if !strings.Contains(got, want) {
			t.Errorf("request missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "rahasia chat lain") {
		t.Errorf("other chat history leaked into the document turn:\n%s", got)
	}
}

// One accepted turn is persisted as exactly the user document turn plus the
// assistant answer (engine rows, not a handler-side fake).
func TestDocAskPersistsOneUserAndAssistantRow(t *testing.T) {
	h, provider := docAskHarness(t)
	if err := h.run(t, "docask", "1-1|ringkas dong"); err != nil {
		t.Fatalf("docask: %v", err)
	}
	rows, err := h.deps.AI.DB.ListAIMessages(context.Background(), userJID, 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2 (user+assistant): %+v", len(rows), rows)
	}
	if rows[0].Role != string(ai.RoleUser) || !strings.Contains(rows[0].Content, "[DOCUMENT CONTEXT]") {
		t.Errorf("user row = %+v", rows[0])
	}
	if rows[1].Role != string(ai.RoleAssistant) || rows[1].Content != strings.TrimSuffix(provider.reply, ".") {
		t.Errorf("assistant row = %+v", rows[1])
	}
}

// An empty completion is a usage outcome with the user row retained and no
// fabricated assistant turn (engine contract, not a handler fake).
func TestDocAskEmptyCompletionRetainsUserTurn(t *testing.T) {
	h, provider := docAskHarness(t)
	provider.reply = "   "
	err := h.run(t, "docask", "1-1|ringkas dong")
	ue, ok := err.(*dispatch.UsageError)
	if !ok {
		t.Fatalf("err = %v, want *dispatch.UsageError", err)
	}
	if !strings.Contains(ue.Message, "dapet jawaban") {
		t.Errorf("usage message = %q", ue.Message)
	}
	if len(h.media.replies) != 0 {
		t.Errorf("empty completion must not reply: %v", h.media.replies)
	}
	rows, lerr := h.deps.AI.DB.ListAIMessages(context.Background(), userJID, 0)
	if lerr != nil {
		t.Fatalf("list: %v", lerr)
	}
	if len(rows) != 1 || rows[0].Role != string(ai.RoleUser) {
		t.Fatalf("rows = %+v, want one retained user row", rows)
	}
}

// Global PEL must not turn the document turn into a tool round.
func TestDocAskForceDirectIgnoresPEL(t *testing.T) {
	h, provider := docAskHarness(t)
	h.deps.AI.Config.PELEnabled = true
	if err := h.run(t, "docask", "1-1|ringkas dong"); err != nil {
		t.Fatalf("docask: %v", err)
	}
	if provider.called != 1 {
		t.Fatalf("provider called %d times, want 1 direct completion", provider.called)
	}
	if len(provider.req.Tools) != 0 {
		t.Errorf("docask must offer no tools, got %d", len(provider.req.Tools))
	}
}

// A long answer keeps the v1 sendTextOrDocument shape: .txt, not a bubble.
func TestDocAskLongAnswerGoesToTextDocument(t *testing.T) {
	h, provider := docAskHarness(t)
	provider.reply = strings.Repeat("z", document.MaxDirectChatChars+100)
	if err := h.run(t, "docask", "1-1|ringkas dong"); err != nil {
		t.Fatalf("docask: %v", err)
	}
	if len(h.media.replies) != 0 {
		t.Errorf("long answer must not be a chat bubble: %v", h.media.replies)
	}
	if len(h.media.docs) != 1 {
		t.Fatalf("docs = %d, want 1", len(h.media.docs))
	}
	doc := h.media.docs[0]
	if doc.mime != "text/plain" || !strings.HasSuffix(doc.fileName, ".txt") || !strings.Contains(string(doc.data), "zzz") {
		t.Errorf("doc = %+v, want text/plain *.txt answer", doc)
	}
}

func TestDocumentUnavailableCopyIsHonest(t *testing.T) {
	tooLarge := requireUsage(t, classifyExtractErr(document.ErrTooLarge, document.MaxPDFBytes+1))
	if !strings.Contains(tooLarge.Message, "kompres") || strings.Contains(tooLarge.Message, "MiB") || strings.Contains(tooLarge.Message, "15 MB") {
		t.Errorf("too-large copy = %q, want recovery without technical limits", tooLarge.Message)
	}
	missing := requireUsage(t, classifyExtractErr(document.ErrDependencyMissing, 0))
	if !strings.Contains(missing.Message, "belum aktif") || strings.Contains(missing.Message, "pdftotext") {
		t.Errorf("dependency-missing copy = %q, want feature status without the binary name", missing.Message)
	}
}
