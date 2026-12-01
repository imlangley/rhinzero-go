// ai_document_download_matrix_test.go — F7 per-source runtime evidence for the
// PDF (.docinfo/.pdftext/.docask) and downloader families. It drives the real
// Boot router/dispatcher/credits/ledger and the real plan/runner/send schema,
// faking only the lowest external boundary (the Poppler subprocess bytes and the
// download CLI subprocess) with valid media. No PATH change, no network, no live
// provider, no WhatsApp socket.
package app

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media/document"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/types/events"
)

var matrixPDF = []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n")

// matrixRun fakes the Poppler subprocess boundary. It honours the requested
// -f/-l window and emits one form-feed block per selected page, so page
// numbering and range filtering are exercised exactly like real pdftotext.
type matrixRun struct {
	mu            sync.Mutex
	pages         []string // page texts, index 0 == page 1, no page separators
	pdfTextArgs   [][]string
	lastStaged    []byte
	cancelCaller  func()
	sawCancel     bool
	cancelChecked bool
}

func (r *matrixRun) extractor() *document.Extractor {
	return &document.Extractor{Run: document.RunFunc(func(ctx context.Context, bin string, args ...string) ([]byte, []byte, error) {
		if strings.Contains(bin, "info") {
			r.mu.Lock()
			total := len(r.pages)
			r.mu.Unlock()
			return []byte("Pages: " + strconv.Itoa(total) + "\n"), nil, nil
		}

		r.mu.Lock()
		r.pdfTextArgs = append(r.pdfTextArgs, append([]string{}, args...))
		cancel := r.cancelCaller
		if len(args) >= 2 {
			if b, err := os.ReadFile(args[len(args)-2]); err == nil {
				r.lastStaged = b
			}
		}
		pages := append([]string{}, r.pages...)
		r.mu.Unlock()

		// A real caller cancellation must be observed by the subprocess seam,
		// not reported on an uncancelled background context.
		if cancel != nil {
			cancel()
			<-ctx.Done()
			r.mu.Lock()
			r.sawCancel = ctx.Err() != nil
			r.cancelChecked = true
			r.mu.Unlock()
			return nil, nil, ctx.Err()
		}

		start, end := matrixRange(args)
		if start < 1 {
			start = 1
		}
		if start > len(pages) {
			start = len(pages) + 1
		}
		if end > len(pages) {
			end = len(pages)
		}
		if end < start {
			end = start - 1
		}
		selected := pages[start-1 : end]
		return []byte(strings.Join(selected, "\f")), nil, nil
	})}
}

func (r *matrixRun) staged() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastStaged
}

func (r *matrixRun) lastPDFTextArgs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.pdfTextArgs) == 0 {
		return nil
	}
	return r.pdfTextArgs[len(r.pdfTextArgs)-1]
}

func (r *matrixRun) cancelObserved() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cancelChecked && r.sawCancel
}

// matrixRange reads the requested -f/-l window (default 1..25 like the real
// default page range).
func matrixRange(args []string) (int, int) {
	start, end := 1, 25
	for i, a := range args {
		if i+1 >= len(args) {
			break
		}
		switch a {
		case "-f":
			if n, err := strconv.Atoi(args[i+1]); err == nil {
				start = n
			}
		case "-l":
			if n, err := strconv.Atoi(args[i+1]); err == nil {
				end = n
			}
		}
	}
	return start, end
}

func matrixDocEvent(id, text string) *events.Message {
	return passiveEvent(id, passiveChat, passiveUser, passiveQuoted(text, passiveDocument("application/pdf", "laporan.pdf", "")))
}

func matrixPDFDownloader() func(context.Context, ingest.Envelope) ([]byte, string, error) {
	return func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return matrixPDF, "application/pdf", nil
	}
}

func matrixArgVec(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func matrixCommandCount(t *testing.T, a *App, sender string) int64 {
	t.Helper()
	p, err := a.Store.GetProfile(context.Background(), credits.CanonicalUserJID(sender))
	if err != nil {
		return 0
	}
	return p.CommandCount
}

// TestAIParityDocumentActionMatrix proves the PDF family through the real
// dispatcher: direct canonical/alias routes and the AI bridge child, exact page
// ranges/body/question, ForceDirect, typed ledger rows, persistence and honest
// no-count cancellation/no-text.
func TestAIParityDocumentActionMatrix(t *testing.T) {
	t.Run("direct docinfo cost0 alias", func(t *testing.T) {
		a, replies, _ := bridgeApp(t)
		a.pending.cmdDeps.DocExtractor = (&matrixRun{pages: []string{"isi"}}).extractor()
		a.pending.cmdDeps.DownloadMedia = matrixPDFDownloader()
		for _, cmd := range []string{".docinfo", ".fileinfo"} {
			before := len(replies.texts)
			if got := a.HandleInboundMessage(context.Background(), matrixDocEvent("docinfo"+cmd, cmd)); got != dispatch.ResultOK {
				t.Fatalf("%s dispatch = %v", cmd, got)
			}
			if len(replies.texts) != before+1 || !strings.Contains(replies.texts[before], "*document info*") {
				t.Fatalf("%s reply = %q", cmd, replies.texts[before:])
			}
		}
		if rows := passiveLedger(t, a); len(rows) != 0 {
			t.Fatalf("cost-0 docinfo wrote ledger rows: %+v", rows)
		}
	})

	t.Run("direct pdftext cost1 alias", func(t *testing.T) {
		a, replies, _ := bridgeApp(t)
		a.pending.cmdDeps.DocExtractor = (&matrixRun{pages: []string{"halaman satu", "halaman dua"}}).extractor()
		a.pending.cmdDeps.DownloadMedia = matrixPDFDownloader()
		cases := []struct{ cmd, trigger string }{{".pdftext", "pdftext"}, {".readpdf", "readpdf"}}
		for _, c := range cases {
			before := len(replies.texts)
			if got := a.HandleInboundMessage(context.Background(), matrixDocEvent("pdftext"+c.cmd, c.cmd)); got != dispatch.ResultOK {
				t.Fatalf("%s dispatch = %v", c.cmd, got)
			}
			if len(replies.texts) != before+1 || !strings.Contains(replies.texts[before], "halaman satu") {
				t.Fatalf("%s reply = %q", c.cmd, replies.texts[before:])
			}
		}
		rows := passiveLedger(t, a)
		if len(rows) != len(cases) {
			t.Fatalf("pdftext ledger = %+v, want %d rows", rows, len(cases))
		}
		for i, c := range cases {
			if rows[i].Command != c.trigger || rows[i].Cost != 1 || rows[i].Refunded != 0 || rows[i].Status != "committed" {
				t.Fatalf("pdftext ledger row %d = %+v, want {%s,1,0,committed}", i, rows[i], c.trigger)
			}
		}
	})

	t.Run("direct docask cost5 persistence", func(t *testing.T) {
		a, replies, _ := bridgeApp(t)
		a.pending.cmdDeps.DocExtractor = (&matrixRun{pages: []string{"bab satu", "bab dua"}}).extractor()
		a.pending.cmdDeps.DownloadMedia = matrixPDFDownloader()
		p := &scriptedMemoryProvider{text: "oke jawaban dokumen"}
		wireMemoryProvider(t, a, p)
		cases := []struct{ cmd, trigger string }{{".docask", "docask"}, {".askpdf", "askpdf"}}
		for _, c := range cases {
			before := len(replies.texts)
			if got := a.HandleInboundMessage(context.Background(), matrixDocEvent("docask"+c.cmd, c.cmd+" 2|apa poin pentingnya?")); got != dispatch.ResultOK {
				t.Fatalf("%s dispatch = %v", c.cmd, got)
			}
			if len(replies.texts) != before+1 || replies.texts[before] != "oke jawaban dokumen" {
				t.Fatalf("%s reply = %q", c.cmd, replies.texts[before:])
			}
			last := p.reqs[len(p.reqs)-1]
			if len(last.Tools) != 0 {
				t.Fatalf("%s must run ForceDirect with no tools", c.cmd)
			}
			lastText := last.Messages[len(last.Messages)-1].Text
			for _, want := range []string{"Sumber: halaman 2-2", "bab dua", "Pertanyaan user: apa poin pentingnya?"} {
				if !strings.Contains(lastText, want) {
					t.Fatalf("%s prompt missing %q:\n%s", c.cmd, want, lastText)
				}
			}
		}
		rows := passiveLedger(t, a)
		if len(rows) != len(cases) {
			t.Fatalf("docask ledger = %+v, want %d rows", rows, len(cases))
		}
		for i, c := range cases {
			if rows[i].Command != c.trigger || rows[i].Cost != 5 || rows[i].Refunded != 0 || rows[i].Status != "committed" {
				t.Fatalf("docask ledger row %d = %+v, want {%s,5,0,committed}", i, rows[i], c.trigger)
			}
		}
		msgs, err := a.Store.ListAIMessages(context.Background(), passiveChat, 0)
		if err != nil {
			t.Fatalf("list ai messages: %v", err)
		}
		var userFound, assistantFound bool
		for _, m := range msgs {
			switch m.Role {
			case "user":
				if strings.Contains(m.Content, "Pertanyaan user: apa poin pentingnya?") &&
					strings.Contains(m.Content, "Sumber: halaman 2-2") && strings.Contains(m.Content, "bab dua") {
					userFound = true
				}
			case "assistant":
				if strings.Contains(m.Content, "oke jawaban dokumen") {
					assistantFound = true
				}
			}
		}
		if !userFound || !assistantFound {
			t.Fatalf("persisted roles/question missing: user=%v assistant=%v rows=%+v", userFound, assistantFound, msgs)
		}
	})

	t.Run("current document docinfo and pdftext", func(t *testing.T) {
		a, replies, _ := bridgeApp(t)
		a.pending.cmdDeps.DocExtractor = (&matrixRun{pages: []string{"dari lampiran"}}).extractor()
		a.pending.cmdDeps.DownloadMedia = matrixPDFDownloader()
		for _, cmd := range []string{"docinfo", "pdftext"} {
			evt := passiveEvent("cur-"+cmd, passiveChat, passiveUser, passiveDocument("application/pdf", "laporan.pdf", "."+cmd))
			before := len(replies.texts)
			if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
				t.Fatalf("current %s dispatch = %v", cmd, got)
			}
			if len(replies.texts) != before+1 {
				t.Fatalf("current %s produced %d replies", cmd, len(replies.texts)-before)
			}
		}
		if !strings.Contains(replies.texts[0], "*document info*") || !strings.Contains(replies.texts[1], "dari lampiran") {
			t.Fatalf("current replies = %q", replies.texts)
		}
	})

	t.Run("bridge docinfo additive outer1", func(t *testing.T) {
		a, replies, _ := bridgeApp(t)
		a.pending.cmdDeps.DocExtractor = (&matrixRun{pages: []string{"isi"}}).extractor()
		a.pending.cmdDeps.DownloadMedia = matrixPDFDownloader()
		p := bridgeWireAction(t, a, bridgeActionCall(t, "action_docinfo", `{}`))
		if got := a.HandleInboundMessage(context.Background(), matrixDocEvent("bridge-docinfo", ".rhin info dokumen")); got != dispatch.ResultOK {
			t.Fatalf("dispatch = %v", got)
		}
		if !offeredTool(p.reqs[0], "action_docinfo") {
			t.Fatal("docinfo was not offered to the model")
		}
		if !strings.Contains(strings.Join(replies.texts, "\n"), "*document info*") {
			t.Fatalf("docinfo child reply = %q", replies.texts)
		}
		rows := passiveLedger(t, a)
		if len(rows) != 1 || rows[0].Command != "rhin" || rows[0].Cost != 1 || rows[0].Status != "committed" {
			t.Fatalf("ledger = %+v, want only {rhin,1,committed}", rows)
		}
	})

	t.Run("bridge pdftext range excludes page1", func(t *testing.T) {
		a, replies, _ := bridgeApp(t)
		run := &matrixRun{pages: []string{"satu", "dua", "tiga"}}
		a.pending.cmdDeps.DocExtractor = run.extractor()
		a.pending.cmdDeps.DownloadMedia = matrixPDFDownloader()
		p := bridgeWireAction(t, a, bridgeActionCall(t, "action_pdftext", `{"args":"2-3"}`))
		if got := a.HandleInboundMessage(context.Background(), matrixDocEvent("bridge-pdftext", ".rhin baca pdf")); got != dispatch.ResultOK {
			t.Fatalf("dispatch = %v", got)
		}
		if !offeredTool(p.reqs[0], "action_pdftext") {
			t.Fatal("pdftext was not offered to the model")
		}
		body := strings.Join(replies.texts, "\n")
		if !strings.Contains(body, "[halaman 2]\ndua") || !strings.Contains(body, "[halaman 3]\ntiga") {
			t.Fatalf("pdftext body did not preserve page numbering:\n%s", body)
		}
		if strings.Contains(body, "[halaman 1]") || strings.Contains(body, "satu") {
			t.Fatalf("pdftext range 2-3 leaked page 1:\n%s", body)
		}
		args := run.lastPDFTextArgs()
		if matrixArgVec(args, "-f") != "2" || matrixArgVec(args, "-l") != "3" {
			t.Fatalf("range reached extractor as %v, want -f 2 -l 3", args)
		}
		if got := run.staged(); !bytes.Equal(got, matrixPDF) {
			t.Fatalf("staged document bytes = %q, want the exact source PDF", got)
		}
		rows := passiveLedger(t, a)
		if len(rows) != 2 || rows[0].Command != "rhin" || rows[1].Command != "pdftext" ||
			rows[0].Cost != 1 || rows[1].Cost != 1 || rows[0].Status != "committed" || rows[1].Status != "committed" {
			t.Fatalf("pdftext additive ledger = %+v, want [rhin1 committed, pdftext1 committed]", rows)
		}
	})

	t.Run("bridge docask ForceDirect + replay no-op", func(t *testing.T) {
		a, replies, _ := bridgeApp(t)
		run := &matrixRun{pages: []string{"bab satu", "bab RANGE-DUA"}}
		a.pending.cmdDeps.DocExtractor = run.extractor()
		a.pending.cmdDeps.DownloadMedia = matrixPDFDownloader()
		p := bridgeWireAction(t, a, bridgeActionCall(t, "action_docask", `{"question":"apa poin pentingnya?","pages":"2-3"}`))
		event := matrixDocEvent("bridge-docask", ".rhin tanya dokumen")
		if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultOK {
			t.Fatalf("dispatch = %v", got)
		}
		if !offeredTool(p.reqs[0], "action_docask") {
			t.Fatal("docask was not offered to the model")
		}
		child := p.reqs[len(p.reqs)-1]
		if len(child.Tools) != 0 {
			t.Fatal("docask child must run ForceDirect with no tools")
		}
		childText := child.Messages[len(child.Messages)-1].Text
		for _, want := range []string{"Sumber: halaman 2-3", "bab RANGE-DUA", "Pertanyaan user: apa poin pentingnya?"} {
			if !strings.Contains(childText, want) {
				t.Fatalf("docask child prompt missing %q:\n%s", want, childText)
			}
		}
		if strings.Contains(childText, "bab satu") {
			t.Fatalf("docask range 2-3 leaked page 1:\n%s", childText)
		}
		rows := passiveLedger(t, a)
		if len(rows) != 2 || rows[0].Command != "rhin" || rows[1].Command != "docask" ||
			rows[0].Cost != 1 || rows[1].Cost != 5 || rows[1].Status != "committed" {
			t.Fatalf("docask additive ledger = %+v, want [rhin1, docask5 committed]", rows)
		}

		reqs, extractCalls, ledgerRows, replyCount := len(p.reqs), len(run.pdfTextArgs), len(rows), len(replies.texts)
		if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
			t.Fatalf("redelivery = %v, want Duplicate", got)
		}
		if len(p.reqs) != reqs || len(run.pdfTextArgs) != extractCalls || len(passiveLedger(t, a)) != ledgerRows || len(replies.texts) != replyCount {
			t.Fatalf("duplicate docask replayed work: reqs %d->%d extract %d->%d ledger %d->%d replies %d->%d",
				reqs, len(p.reqs), extractCalls, len(run.pdfTextArgs), ledgerRows, len(passiveLedger(t, a)), replyCount, len(replies.texts))
		}
	})

	t.Run("no-text usage refunds and counts nothing", func(t *testing.T) {
		a, replies, _ := bridgeApp(t)
		a.pending.cmdDeps.DocExtractor = (&matrixRun{pages: nil}).extractor()
		a.pending.cmdDeps.DownloadMedia = matrixPDFDownloader()
		before := matrixCommandCount(t, a, passiveUser)
		if got := a.HandleInboundMessage(context.Background(), matrixDocEvent("pdftext-empty", ".pdftext")); got != dispatch.ResultOK {
			t.Fatalf("no-text dispatch = %v", got)
		}
		if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "ga punya teks") {
			t.Fatalf("no-text hint = %q, want exactly one honest hint", replies.texts)
		}
		rows := passiveLedger(t, a)
		if len(rows) != 1 || rows[0].Command != "pdftext" || rows[0].Cost != 1 || rows[0].Refunded != 1 || rows[0].Status != "refunded" {
			t.Fatalf("no-text ledger = %+v, want {pdftext,1,1,refunded}", rows)
		}
		if after := matrixCommandCount(t, a, passiveUser); after != before {
			t.Fatalf("no-text counted a command: %d -> %d", before, after)
		}
	})

	t.Run("caller cancel reaches Poppler Run", func(t *testing.T) {
		a, _, _ := bridgeApp(t)
		ctx, cancel := context.WithCancel(context.Background())
		run := &matrixRun{pages: []string{"satu"}, cancelCaller: cancel}
		a.pending.cmdDeps.DocExtractor = run.extractor()
		a.pending.cmdDeps.DownloadMedia = matrixPDFDownloader()
		before := matrixCommandCount(t, a, passiveUser)
		if got := a.HandleInboundMessage(ctx, matrixDocEvent("pdftext-cancel", ".pdftext")); got == dispatch.ResultOK {
			t.Fatal("canceled extraction reported OK")
		}
		if !run.cancelObserved() {
			t.Fatal("Poppler Run seam never observed the caller cancellation")
		}
		rows := passiveLedger(t, a)
		if len(rows) != 1 || rows[0].Command != "pdftext" || rows[0].Refunded != 1 || rows[0].Status != "refunded" {
			t.Fatalf("cancel ledger = %+v, want {pdftext,refunded}", rows)
		}
		if after := matrixCommandCount(t, a, passiveUser); after != before {
			t.Fatalf("cancel counted a command: %d -> %d", before, after)
		}
	})
}

// matrixFixture holds real encodings produced by the local ffmpeg so the send
// path never ships a synthetic header masquerading as valid media.
type matrixFixture struct {
	video, m4a, mp3, opus, png []byte
}

func matrixFixtures(t *testing.T) matrixFixture {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable; real media fixtures cannot be produced")
	}
	dir := t.TempDir()
	gen := func(name string, args ...string) []byte {
		out := filepath.Join(dir, name)
		cmd := exec.CommandContext(t.Context(), "ffmpeg", append(append([]string{"-y", "-nostdin", "-hide_banner", "-loglevel", "error"}, args...), out)...)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg fixture %s: %v (%s)", name, err, b)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("read fixture %s: %v", name, err)
		}
		return data
	}
	sine := []string{"-f", "lavfi", "-i", "sine=frequency=440:duration=1"}
	return matrixFixture{
		video: bridgeTinyVideo(t),
		m4a:   gen("a.m4a", append(sine, "-c:a", "aac")...),
		mp3:   gen("a.mp3", append(sine, "-c:a", "libmp3lame")...),
		opus:  gen("a.ogg", append(sine, "-c:a", "libopus")...),
		png:   passivePNG(t),
	}
}

// matrixSend is one captured adapter send: enough to prove bytes, shape, quote
// and chat without reaching a real WhatsApp transport.
type matrixSend struct {
	kind, chat, quote, caption, mime, name string
	ptt                                    bool
	data                                   []byte
}

// matrixMedia wraps bridgeMedia (keeping RecordEffect + counters) and captures
// every send plus standalone caption text.
type matrixMedia struct {
	*bridgeMedia
	mu    sync.Mutex
	sends []matrixSend
	texts []string
}

func (m *matrixMedia) record(s matrixSend) {
	m.mu.Lock()
	m.sends = append(m.sends, s)
	m.mu.Unlock()
}

func (m *matrixMedia) SendVideo(ctx context.Context, chat, quote, caption string, data []byte) error {
	m.record(matrixSend{kind: "video", chat: chat, quote: quote, caption: caption, data: data})
	return m.bridgeMedia.SendVideo(ctx, chat, quote, caption, data)
}

func (m *matrixMedia) SendImage(ctx context.Context, chat, quote, caption string, data []byte) error {
	m.record(matrixSend{kind: "image", chat: chat, quote: quote, caption: caption, data: data})
	return m.bridgeMedia.SendImage(ctx, chat, quote, caption, data)
}

func (m *matrixMedia) SendAudio(ctx context.Context, chat, quote string, data []byte, ptt bool) error {
	m.record(matrixSend{kind: "audio", chat: chat, quote: quote, ptt: ptt, data: data})
	return m.bridgeMedia.SendAudio(ctx, chat, quote, data, ptt)
}

func (m *matrixMedia) SendDocument(ctx context.Context, chat, quote, name, mime string, data []byte) error {
	m.record(matrixSend{kind: "document", chat: chat, quote: quote, name: name, mime: mime, data: data})
	return m.bridgeMedia.SendDocument(ctx, chat, quote, name, mime, data)
}

func (m *matrixMedia) ReplyText(_ context.Context, _ string, _ string, _ string, text string) error {
	m.mu.Lock()
	m.texts = append(m.texts, text)
	m.mu.Unlock()
	return nil
}

func (m *matrixMedia) last(kind string) (matrixSend, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.sends) - 1; i >= 0; i-- {
		if m.sends[i].kind == kind {
			return m.sends[i], true
		}
	}
	return matrixSend{}, false
}

func (m *matrixMedia) countKind(kind string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, s := range m.sends {
		if s.kind == kind {
			n++
		}
	}
	return n
}

// matrixExec fakes the download CLI boundary with real encoded media. It
// records every ExecOptions so the test can prove which resolver CLI fired.
type matrixExec struct {
	mu           sync.Mutex
	fx           matrixFixture
	calls        int
	opts         []download.ExecOptions
	cancelCaller func()
	sawCancel    bool
}

func (e *matrixExec) Run(ctx context.Context, opts download.ExecOptions) (string, string, error) {
	e.mu.Lock()
	e.calls++
	e.opts = append(e.opts, opts)
	cancel := e.cancelCaller
	e.mu.Unlock()

	if cancel != nil {
		cancel()
		<-ctx.Done()
		e.mu.Lock()
		e.sawCancel = ctx.Err() != nil
		e.mu.Unlock()
		return "", "", ctx.Err()
	}

	ext := ".mp4"
	if v := matrixArgVec(opts.Args, "--audio-format"); v != "" {
		ext = "." + v
	} else if v := matrixArgVec(opts.Args, "--merge-output-format"); v != "" {
		ext = "." + v
	}
	gallery := matrixHas(opts.Args, "--filename")
	if gallery {
		ext = ".png"
	}
	var payload []byte
	switch {
	case gallery:
		payload = e.fx.png
	case ext == ".m4a":
		payload = e.fx.m4a
	case ext == ".mp3":
		payload = e.fx.mp3
	case ext == ".opus" || ext == ".ogg":
		payload = e.fx.opus
	default:
		payload = e.fx.video
	}
	path := filepath.Join(opts.Dir, "media"+ext)
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		return "", "", err
	}
	return "__RHIN_YTDLP_FILE__:" + path + "\n", "", nil
}

func (e *matrixExec) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

func (e *matrixExec) lastOpts() download.ExecOptions {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.opts) == 0 {
		return download.ExecOptions{}
	}
	return e.opts[len(e.opts)-1]
}

func (e *matrixExec) cancelObserved() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sawCancel
}

func matrixHas(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

// matrixResolveTarget uses PlanForURL exactly (no DNS, no shortlink expansion):
// every URL in this matrix is already a direct public link, so the real
// resolver classification is exercised rather than overridden.
func matrixResolveTarget(_ context.Context, raw string) (download.Target, error) {
	plan := download.PlanForURL(raw)
	return download.Target{URL: raw, Plan: plan, Gallery: plan.Primary == download.ResolverGalleryDL}, nil
}

func matrixDownloadApp(t *testing.T, fx matrixFixture) (*App, *captureReply, *matrixMedia, *matrixExec) {
	t.Helper()
	a, replies, base := bridgeApp(t)
	media := &matrixMedia{bridgeMedia: base}
	a.pending.cmdDeps.Media = media
	exec := &matrixExec{fx: fx}
	a.pending.cmdDeps.DownloadExec = exec
	a.pending.cmdDeps.ResolveDownloadTarget = matrixResolveTarget
	return a, replies, media, exec
}

// TestAIParityDownloadActionMatrix proves the downloader family through the AI
// bridge child with the real queue/plan/runner/send schema and real media bytes.
func TestAIParityDownloadActionMatrix(t *testing.T) {
	fx := matrixFixtures(t)
	const ytURL = "https://www.youtube.com/watch?v=abc"

	assertRow := func(t *testing.T, rows []passiveLedgerRow, command string, cost int64) {
		t.Helper()
		if len(rows) != 2 {
			t.Fatalf("ledger = %+v, want exactly 2 rows", rows)
		}
		if rows[0].Command != "rhin" || rows[0].Cost != 1 || rows[0].Refunded != 0 || rows[0].Status != "committed" {
			t.Fatalf("outer ledger row = %+v, want {rhin,1,0,committed}", rows[0])
		}
		if rows[1].Command != command || rows[1].Cost != cost || rows[1].Refunded != 0 || rows[1].Status != "committed" {
			t.Fatalf("child ledger row = %+v, want {%s,%d,0,committed}", rows[1], command, cost)
		}
	}
	assertSend := func(t *testing.T, s matrixSend, id string, want []byte) {
		t.Helper()
		if s.chat != passiveChat || s.quote != id {
			t.Fatalf("send chat/quote = %q/%q, want %q/%q", s.chat, s.quote, passiveChat, id)
		}
		if !bytes.Equal(s.data, want) {
			t.Fatalf("%s bytes differ from the real fixture (got %d, want %d)", s.kind, len(s.data), len(want))
		}
	}

	t.Run("yt video real mp4 cost5", func(t *testing.T) {
		a, replies, media, exec := matrixDownloadApp(t, fx)
		bridgeWireAction(t, a, bridgeActionCall(t, "action_yt", `{"url":"`+ytURL+`","msg":"download"}`))
		if got := a.HandleInboundMessage(context.Background(), dmEvent("dl-yt", passiveChat, passiveUser, ".rhin "+ytURL)); got != dispatch.ResultOK {
			t.Fatalf("dispatch = %v", got)
		}
		if exec.lastOpts().Binary != download.YTDLPBinary {
			t.Fatalf("resolver CLI = %q, want yt-dlp", exec.lastOpts().Binary)
		}
		s, ok := media.last("video")
		if !ok {
			t.Fatal("no video send")
		}
		assertSend(t, s, "dl-yt", fx.video)
		assertRow(t, passiveLedger(t, a), "yt", 5)
		if len(replies.texts) != 0 {
			t.Fatalf("extra success text: %q", replies.texts)
		}
	})

	t.Run("ytdlp typed shapes", func(t *testing.T) {
		cases := []struct {
			name    string
			typ     string
			command string
			kind    string
			ptt     bool
			mime    string
			bytes   []byte
		}{
			{"video", "", "ytdlp", "video", false, "", fx.video},
			{"audio", "audio", "ytm4a", "audio", false, "", fx.m4a},
			{"mp3", "mp3", "ytmp3", "document", false, "audio/mpeg", fx.mp3},
			{"vn", "vn", "playvn", "audio", true, "", fx.opus},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				a, replies, media, _ := matrixDownloadApp(t, fx)
				args := `{"url":"` + ytURL + `","msg":"download"`
				if tc.typ != "" {
					args += `,"type":"` + tc.typ + `"`
				}
				args += `}`
				id := "dl-type-" + tc.name
				bridgeWireAction(t, a, bridgeActionCall(t, "action_ytdlp", args))
				if got := a.HandleInboundMessage(context.Background(), dmEvent(id, passiveChat, passiveUser, ".rhin "+ytURL)); got != dispatch.ResultOK {
					t.Fatalf("dispatch = %v", got)
				}
				s, ok := media.last(tc.kind)
				if !ok {
					t.Fatalf("no %s send", tc.kind)
				}
				assertSend(t, s, id, tc.bytes)
				if s.ptt != tc.ptt {
					t.Fatalf("%s ptt = %v, want %v", tc.name, s.ptt, tc.ptt)
				}
				if tc.mime != "" && s.mime != tc.mime {
					t.Fatalf("%s mime = %q, want %q", tc.name, s.mime, tc.mime)
				}
				assertRow(t, passiveLedger(t, a), tc.command, 4)
				if len(replies.texts) != 0 {
					t.Fatalf("extra success text: %q", replies.texts)
				}
			})
		}
	})

	t.Run("pinterest gallery real png cost2", func(t *testing.T) {
		a, replies, media, exec := matrixDownloadApp(t, fx)
		const pin = "https://www.pinterest.com/pin/123"
		bridgeWireAction(t, a, bridgeActionCall(t, "action_pinterestdl", `{"url":"`+pin+`","msg":"download"}`))
		if got := a.HandleInboundMessage(context.Background(), dmEvent("dl-pin", passiveChat, passiveUser, ".rhin "+pin)); got != dispatch.ResultOK {
			t.Fatalf("dispatch = %v", got)
		}
		if exec.lastOpts().Binary != download.GalleryDLBinary {
			t.Fatalf("resolver CLI = %q, want gallery-dl", exec.lastOpts().Binary)
		}
		s, ok := media.last("image")
		if !ok {
			t.Fatal("no image send")
		}
		assertSend(t, s, "dl-pin", fx.png)
		assertRow(t, passiveLedger(t, a), "pinterestdl", 2)
		if len(replies.texts) != 0 {
			t.Fatalf("extra success text: %q", replies.texts)
		}
	})

	t.Run("url10 real plan and typed cost", func(t *testing.T) {
		cases := []struct {
			source, url, command, cli, kind string
			cost                            int64
			bytes                           []byte
		}{
			{"yt", "https://www.youtube.com/watch?v=abc", "yt", download.YTDLPBinary, "video", 5, fx.video},
			{"tt", "https://www.tiktok.com/@a/video/1", "tiktok", download.YTDLPBinary, "video", 2, fx.video},
			{"ig", "https://www.instagram.com/p/abc", "instagramdl", download.GalleryDLBinary, "image", 3, fx.png},
			{"fb", "https://www.facebook.com/watch/?v=1", "facebookdl", download.YTDLPBinary, "video", 3, fx.video},
			{"x", "https://x.com/a/status/1", "x", download.YTDLPBinary, "video", 3, fx.video},
			{"vm", "https://vimeo.com/1", "vm", download.YTDLPBinary, "video", 4, fx.video},
			{"dm", "https://www.dailymotion.com/video/x1", "dm", download.YTDLPBinary, "video", 4, fx.video},
			{"tw", "https://www.twitch.tv/videos/1", "tw", download.YTDLPBinary, "video", 4, fx.video},
			{"rd", "https://www.reddit.com/r/a/comments/x/y/", "rd", download.YTDLPBinary, "video", 4, fx.video},
			{"sc", "https://soundcloud.com/a/b", "soundcloud", download.YTDLPBinary, "audio", 4, fx.m4a},
		}
		for _, tc := range cases {
			t.Run(tc.source, func(t *testing.T) {
				a, replies, media, exec := matrixDownloadApp(t, fx)
				id := "dl-" + tc.source
				bridgeWireAction(t, a, bridgeActionCall(t, "action_"+tc.source, `{"url":"`+tc.url+`","msg":"download"}`))
				if got := a.HandleInboundMessage(context.Background(), dmEvent(id, passiveChat, passiveUser, ".rhin "+tc.url)); got != dispatch.ResultOK {
					t.Fatalf("dispatch = %v", got)
				}
				if exec.lastOpts().Binary != tc.cli {
					t.Fatalf("resolver CLI = %q, want %q", exec.lastOpts().Binary, tc.cli)
				}
				s, ok := media.last(tc.kind)
				if !ok {
					t.Fatalf("no %s send", tc.kind)
				}
				assertSend(t, s, id, tc.bytes)
				assertRow(t, passiveLedger(t, a), tc.command, tc.cost)
				if len(replies.texts) != 0 {
					t.Fatalf("extra success text: %q", replies.texts)
				}
			})
		}
	})

	t.Run("forged URL is no-work refund", func(t *testing.T) {
		a, replies, media, exec := matrixDownloadApp(t, fx)
		bridgeWireAction(t, a, bridgeActionCall(t, "action_yt", `{"url":"https://evil.example/x","msg":"download"}`))
		before := exec.count()
		if got := a.HandleInboundMessage(context.Background(), dmEvent("dl-forge", passiveChat, passiveUser, ".rhin "+ytURL)); got != dispatch.ResultOK {
			t.Fatalf("forged dispatch = %v", got)
		}
		if exec.count() != before {
			t.Fatal("forged URL reached the download boundary")
		}
		if media.countKind("video") != 0 {
			t.Fatal("forged URL sent media")
		}
		if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "URL aksi") {
			t.Fatalf("forged hint = %q", replies.texts)
		}
		rows := passiveLedger(t, a)
		if len(rows) != 1 || rows[0].Command != "rhin" || rows[0].Cost != 1 || rows[0].Refunded != 1 || rows[0].Status != "refunded" {
			t.Fatalf("forged ledger = %+v, want {rhin,1,1,refunded}", rows)
		}
		if matrixCommandCount(t, a, passiveUser) != 0 {
			t.Fatal("forged URL counted a command")
		}
	})

	t.Run("duplicate does not replay", func(t *testing.T) {
		a, replies, media, exec := matrixDownloadApp(t, fx)
		bridgeWireAction(t, a, bridgeActionCall(t, "action_yt", `{"url":"`+ytURL+`","msg":"download"}`))
		event := dmEvent("dl-dup", passiveChat, passiveUser, ".rhin "+ytURL)
		if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultOK {
			t.Fatalf("first dispatch = %v", got)
		}
		calls, sends, texts, rows := exec.count(), media.countKind("video"), len(replies.texts), len(passiveLedger(t, a))
		if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
			t.Fatalf("redelivery = %v, want Duplicate", got)
		}
		if exec.count() != calls || media.countKind("video") != sends || len(replies.texts) != texts || len(passiveLedger(t, a)) != rows {
			t.Fatalf("duplicate replayed work: exec %d->%d sends %d->%d texts %d->%d ledger %d->%d",
				calls, exec.count(), sends, media.countKind("video"), texts, len(replies.texts), rows, len(passiveLedger(t, a)))
		}
	})

	t.Run("caller cancel reaches download Exec", func(t *testing.T) {
		a, _, media, exec := matrixDownloadApp(t, fx)
		ctx, cancel := context.WithCancel(context.Background())
		exec.cancelCaller = cancel
		bridgeWireAction(t, a, bridgeActionCall(t, "action_yt", `{"url":"`+ytURL+`","msg":"download"}`))
		if got := a.HandleInboundMessage(ctx, dmEvent("dl-cancel", passiveChat, passiveUser, ".rhin "+ytURL)); got == dispatch.ResultOK {
			t.Fatal("canceled download reported OK")
		}
		if !exec.cancelObserved() {
			t.Fatal("download Exec seam never observed the caller cancellation")
		}
		if media.countKind("video") != 0 {
			t.Fatal("canceled download sent media")
		}
		rows := passiveLedger(t, a)
		if len(rows) == 0 || rows[0].Command != "rhin" || rows[0].Status != "refunded" {
			t.Fatalf("cancel ledger = %+v, want the outer rhin refunded", rows)
		}
		for _, r := range rows {
			if r.Status != "refunded" || r.Refunded != r.Cost {
				t.Fatalf("cancel ledger = %+v, want every row fully refunded", rows)
			}
		}
	})
}
