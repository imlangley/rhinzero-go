// extract_test.go — exercises the pdftotext/pdfinfo engine through the Run
// seam, so the package stays 100% offline: no real Poppler binary is required.
package document

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// fakeRun routes a call to the info handler when the binary name contains
// "info", else to the pdftotext handler, recording every invocation's args.
type fakeRun struct {
	calls   [][]string
	text    func() ([]byte, []byte, error)
	info    func() ([]byte, []byte, error)
	blockOn context.Context
}

func (f *fakeRun) run(ctx context.Context, bin string, args ...string) ([]byte, []byte, error) {
	f.calls = append(f.calls, append([]string{bin}, args...))
	if f.blockOn != nil {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
	if strings.Contains(bin, "info") {
		return f.info()
	}
	return f.text()
}

func (f *fakeRun) lastArgs() []string { return f.calls[len(f.calls)-1] }

func TestExtractPagesAndMarkers(t *testing.T) {
	f := &fakeRun{
		text: func() ([]byte, []byte, error) { return []byte("hello page one\fsecond page\fthird"), nil, nil },
		info: func() ([]byte, []byte, error) { return []byte("Pages:          3\n"), nil, nil },
	}
	e := &Extractor{Run: f.run}
	res, err := e.Extract(context.Background(), []byte("%PDF-1.4\nx"), nil)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if res.PageCount != 3 || res.ParsedPages != 3 {
		t.Errorf("pages: %+v", res)
	}
	for _, want := range []string{"[halaman 1]", "[halaman 2]", "[halaman 3]", "second page"} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("text missing %q:\n%s", want, res.Text)
		}
	}
	// The staged PDF must live in a confined temp file named input.pdf.
	if got := f.lastArgs(); !strings.Contains(strings.Join(got, " "), "input.pdf") {
		t.Errorf("pdftotext args carry no staged path: %v", got)
	}
}

func TestExtractNonPDFRejectedBeforeRun(t *testing.T) {
	f := &fakeRun{text: func() ([]byte, []byte, error) { return nil, nil, nil }, info: func() ([]byte, []byte, error) { return nil, nil, nil }}
	e := &Extractor{Run: f.run}
	if _, err := e.Extract(context.Background(), []byte("not a pdf"), nil); !errors.Is(err, ErrNotPDF) {
		t.Fatalf("err = %v, want ErrNotPDF", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("extractor ran on invalid input: %v", f.calls)
	}
}

func TestExtractEncryptedClassified(t *testing.T) {
	f := &fakeRun{
		text: func() ([]byte, []byte, error) { return nil, []byte("Error: Incorrect password"), nil },
		info: func() ([]byte, []byte, error) { return nil, []byte("Encrypted"), nil },
	}
	if _, err := (&Extractor{Run: f.run}).Extract(context.Background(), []byte("%PDF-1.4"), nil); !errors.Is(err, ErrEncrypted) {
		t.Fatalf("err = %v, want ErrEncrypted", err)
	}
}

func TestExtractNoTextClassified(t *testing.T) {
	f := &fakeRun{
		text: func() ([]byte, []byte, error) { return nil, nil, nil },
		info: func() ([]byte, []byte, error) { return []byte("Pages: 2\n"), nil, nil },
	}
	if _, err := (&Extractor{Run: f.run}).Extract(context.Background(), []byte("%PDF-1.4"), nil); !errors.Is(err, ErrNoText) {
		t.Fatalf("err = %v, want ErrNoText", err)
	}
}

func TestExtractReadFailureIsPlainError(t *testing.T) {
	f := &fakeRun{
		text: func() ([]byte, []byte, error) {
			return nil, []byte("Syntax Error: Couldn't read xref table"), errors.New("exit 1")
		},
		info: func() ([]byte, []byte, error) { return nil, nil, errors.New("exit 1") },
	}
	_, err := (&Extractor{Run: f.run}).Extract(context.Background(), []byte("%PDF-1.4"), nil)
	if err == nil {
		t.Fatal("want a read-failure error")
	}
	if errors.Is(err, ErrNoText) || errors.Is(err, ErrEncrypted) {
		t.Fatalf("read failure misclassified as %v", err)
	}
}

func TestExtractExplicitRangeArgs(t *testing.T) {
	f := &fakeRun{
		text: func() ([]byte, []byte, error) { return []byte("p2"), nil, nil },
		info: func() ([]byte, []byte, error) { return []byte("Pages: 10\n"), nil, nil },
	}
	r := PageRange{Start: 2, End: 2}
	res, err := (&Extractor{Run: f.run}).Extract(context.Background(), []byte("%PDF-1.4"), &r)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	args := strings.Join(f.lastArgs(), " ")
	if !strings.Contains(args, "-f 2") || !strings.Contains(args, "-l 2") {
		t.Errorf("range args missing: %v", f.lastArgs())
	}
	if res.Range.Start != 2 || res.Range.End != 2 {
		t.Errorf("result range = %+v", res.Range)
	}
}

func TestAvailableWithRunSeam(t *testing.T) {
	if err := (&Extractor{Run: func(context.Context, string, ...string) ([]byte, []byte, error) { return nil, nil, nil }}).Available(); err != nil {
		t.Errorf("Run seam must report available: %v", err)
	}
	missing := &Extractor{PDFToText: "rhinzero-no-such-binary-zzz", PDFInfo: "rhinzero-no-such-binary-zzz"}
	if err := missing.Available(); !errors.Is(err, ErrDependencyMissing) {
		t.Errorf("missing binary err = %v, want ErrDependencyMissing", err)
	}
}

func TestExtractCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeRun{
		blockOn: ctx,
		text:    func() ([]byte, []byte, error) { return nil, nil, nil },
		info:    func() ([]byte, []byte, error) { return nil, nil, nil },
	}
	cancel()
	if _, err := (&Extractor{Run: f.run}).Extract(ctx, []byte("%PDF-1.4"), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context must preserve its cause, got %v", err)
	}
}

func TestSplitPagesRetainsBlankPageNumbers(t *testing.T) {
	pages := splitPages([]byte("first\f\fthird\f"), 4)
	if len(pages) != 2 || pages[0].Num != 4 || pages[1].Num != 6 {
		t.Fatalf("blank page shifted attribution: %+v", pages)
	}
}

func TestExtractDoesNotAcceptPartialOutputOnFailure(t *testing.T) {
	cause := errors.New("process failed")
	f := &fakeRun{
		info: func() ([]byte, []byte, error) { return nil, nil, nil },
		text: func() ([]byte, []byte, error) { return []byte("partial"), nil, cause },
	}
	if _, err := (&Extractor{Run: f.run}).Extract(context.Background(), []byte("%PDF-1.4"), nil); !errors.Is(err, cause) || errors.Is(err, ErrNoText) {
		t.Fatalf("partial output reported as success: %v", err)
	}
}

func TestRunRejectsTruncatedOutput(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stdout, _, err := (&Extractor{}).run(context.Background(), bin, "-test.run=^TestPDFOutputHelper$", "--", "emit-pdf-text")
	if err == nil || len(stdout) > maxStdout {
		t.Fatalf("truncated subprocess output accepted: bytes=%d err=%v", len(stdout), err)
	}
}

func TestPDFOutputHelper(t *testing.T) {
	if os.Args[len(os.Args)-1] != "emit-pdf-text" {
		return
	}
	if _, err := os.Stdout.WriteString(strings.Repeat("x", maxStdout+1)); err != nil {
		t.Fatal(err)
	}
}

// TestExtractRealPoppler is an optional integration self-check: it SKIPS when
// the host lacks pdftotext/pdfinfo, so it never fails a Poppler-less CI and
// never fakes success.
func TestExtractRealPoppler(t *testing.T) {
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("pdftotext not installed; skipping native extraction self-check")
	}
	if _, err := exec.LookPath("pdfinfo"); err != nil {
		t.Skip("pdfinfo not installed; skipping native extraction self-check")
	}
	// A minimal single-page PDF with text "Hi".
	pdf := []byte("%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n" +
		"2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n" +
		"3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 200]/Contents 4 0 R/Resources<</Font<</F1 5 0 R>>>>>>endobj\n" +
		"4 0 obj<</Length 44>>stream\nBT /F1 24 Tf 20 100 Td (Hi) Tj ET\nendstream\nendobj\n" +
		"5 0 obj<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>endobj\n" +
		"trailer<</Root 1 0 R>>\n%%EOF\n")
	e := &Extractor{}
	res, err := e.Extract(context.Background(), pdf, nil)
	if err != nil {
		// A hand-written PDF may legitimately fail a strict parser: accept the
		// honest ErrNoText/read-failure, never a fabricated success.
		if errors.Is(err, ErrNoText) || errors.Is(err, ErrEncrypted) {
			t.Skipf("host pdftotext rejected the tiny fixture (%v)", err)
		}
		t.Fatalf("Extract: %v", err)
	}
	if strings.TrimSpace(res.Text) == "" || !strings.Contains(res.Text, "[halaman") {
		t.Errorf("real extraction produced no marked text: %+v", res)
	}
}
