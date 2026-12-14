// extract.go — the pdftotext/pdfinfo subprocess engine. No Go PDF parser and
// no dependency is added: the host's Poppler binaries do the extraction behind
// a bounded deadline, a confined temp directory and capped output.
package document

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/proctree"
)

// DefaultTimeout bounds one extraction (v1 withThinkingPresence had no hard
// cap; v2 requires one).
const DefaultTimeout = 30 * time.Second

// Output caps. Only ~MaxTextChars of text is ever used, so a generous 512 KiB
// stdout cap keeps whole pages intact without letting a hostile PDF OOM us.
const (
	maxStdout = 512 << 10
	maxStderr = 4 << 10
)

// RunFunc is the subprocess seam: tests inject a fake so no binary is needed.
// The production default executes the real binary with os/exec.
type RunFunc func(ctx context.Context, bin string, args ...string) (stdout, stderr []byte, err error)

// Extractor runs pdftotext/pdfinfo. Zero value is usable: names default to the
// Poppler binaries, TempRoot to os.TempDir, Timeout to DefaultTimeout and Run
// to the real os/exec runner.
type Extractor struct {
	PDFToText string // default "pdftotext"
	PDFInfo   string // default "pdfinfo" (page count, best-effort)
	TempRoot  string // default os.TempDir
	Timeout   time.Duration
	Run       RunFunc // nil → real subprocess
}

// Available reports whether both Poppler binaries resolve on PATH. Callers map
// ErrDependencyMissing onto a usage outcome; they must not install software.
// A non-nil Run is a test seam and needs no binary, so it reports available.
func (e *Extractor) Available() error {
	if e.Run != nil {
		return nil
	}
	for _, bin := range []string{e.pdfToText(), e.pdfInfo()} {
		if _, err := exec.LookPath(bin); err != nil {
			return fmt.Errorf("%w: %s", ErrDependencyMissing, bin)
		}
	}
	return nil
}

func (e *Extractor) pdfToText() string {
	if e.PDFToText != "" {
		return e.PDFToText
	}
	return "pdftotext"
}

func (e *Extractor) pdfInfo() string {
	if e.PDFInfo != "" {
		return e.PDFInfo
	}
	return "pdfinfo"
}

func (e *Extractor) timeout() time.Duration {
	if e.Timeout > 0 {
		return e.Timeout
	}
	return DefaultTimeout
}

// Extract validates data, then reads pages [range] into page-marked text. A
// nil pageRange is the default 1..25 window. It never fakes OCR: a PDF with no
// extractable text returns ErrNoText. An explicit range is authoritative: no
// question ranking is applied here.
func (e *Extractor) Extract(ctx context.Context, data []byte, pageRange *PageRange) (Result, error) {
	pages, pageCount, r, err := e.extractPages(ctx, data, pageRange, false)
	if err != nil {
		return Result{}, err
	}
	text, truncated := BuildPageMarkedText(pages, "")
	if strings.TrimSpace(text) == "" {
		return Result{}, ErrNoText
	}
	return Result{
		Text:        text,
		FullLength:  len(text),
		Truncated:   truncated,
		PageCount:   pageCount,
		ParsedPages: len(pages),
		Range:       r,
	}, nil
}

// ExtractForQuestion is the docask automatic path: it scans the first
// min(total, 50) pages, bounds that raw text to the existing 50k budget, and
// ranks only the pages actually kept. Pages after Coverage.End are never
// ranked or presented as read; an explicit range reaches them instead.
func (e *Extractor) ExtractForQuestion(ctx context.Context, data []byte, question string) (Result, error) {
	pages, pageCount, r, err := e.extractPages(ctx, data, nil, true)
	if err != nil {
		return Result{}, err
	}
	bounded, coverage := BoundPages(pages, MaxTextChars)
	if len(bounded) == 0 {
		return Result{}, ErrNoText
	}
	ranked, changed, matched := RankPages(bounded, question)
	text, truncated := BuildPageMarkedText(ranked, "")
	if strings.TrimSpace(text) == "" {
		return Result{}, ErrNoText
	}
	return Result{
		Text:        text,
		FullLength:  len(text),
		Truncated:   truncated,
		PageCount:   pageCount,
		ParsedPages: len(pages),
		Range:       r,
		Coverage:    coverage,
		Ranked:      changed,
		NoMatch:     matched == 0,
	}, nil
}

// extractPages stages the PDF and runs pdftotext once. scan selects the
// automatic 1..min(total,50) window after pdfinfo; otherwise pageRange (nil =
// default 1..25) is used unchanged. Raw pages keep their original numbers.
func (e *Extractor) extractPages(ctx context.Context, data []byte, pageRange *PageRange, scan bool) ([]Page, int, PageRange, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, PageRange{}, fmt.Errorf("document: extract canceled: %w", err)
	}
	if err := ValidatePDF(data); err != nil {
		return nil, 0, PageRange{}, err
	}
	r := DefaultPageRange()
	if !scan && pageRange != nil {
		normalized, err := NormalizePageRange(pageRange.Start, pageRange.End)
		if err != nil {
			return nil, 0, PageRange{}, err
		}
		normalized.IsDefault = pageRange.IsDefault
		// Callers pass a range already resolved by ParsePageRange/Normalize;
		// preserve its clamp flag so the truthful notice survives the re-run.
		normalized.Clamped = normalized.Clamped || pageRange.Clamped
		r = normalized
	}

	runCtx, cancel := context.WithTimeout(ctx, e.timeout())
	defer cancel()

	tmpDir, err := os.MkdirTemp(e.tempRoot(), "rhinzero-pdf-")
	if err != nil {
		return nil, 0, PageRange{}, fmt.Errorf("document: temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	path := filepath.Join(tmpDir, "input.pdf")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return nil, 0, PageRange{}, fmt.Errorf("document: stage pdf: %w", err)
	}
	// Bound the staged read at MaxPDFBytes+1: ValidatePDF already rejected an
	// oversized slice, but the +1 read proves the bound end-to-end.
	if _, err := io.Copy(file, io.LimitReader(bytes.NewReader(data), MaxPDFBytes+1)); err != nil {
		file.Close()
		return nil, 0, PageRange{}, fmt.Errorf("document: stage pdf: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, 0, PageRange{}, fmt.Errorf("document: stage pdf: %w", err)
	}

	infoErrText, pageCount := e.info(runCtx, path)
	if scan {
		r = ScanRange(pageCount)
	}

	stdout, stderr, runErr := e.run(runCtx, e.pdfToText(),
		"-enc", "UTF-8", "-f", strconv.Itoa(r.Start), "-l", strconv.Itoa(r.End), path, "-")
	if err := runCtx.Err(); err != nil {
		return nil, 0, PageRange{}, fmt.Errorf("document: extract canceled: %w", err)
	}
	if len(stdout) > maxStdout {
		return nil, 0, PageRange{}, fmt.Errorf("document: extraction output too large: %w", media.TooLarge(uint64(len(stdout)), maxStdout))
	}
	if runErr != nil {
		err := fmt.Errorf("document: pdftotext: %w", runErr)
		if len(bytes.TrimSpace(stderr)) > 0 {
			err = errors.Join(err, classifyExtractErr(string(stderr)))
		}
		return nil, 0, PageRange{}, err
	}
	if len(bytes.TrimSpace(stdout)) == 0 {
		// No text at all: classify honestly (password/scan/read failure).
		return nil, 0, PageRange{}, classifyExtractErr(string(stderr) + "\n" + infoErrText)
	}

	return splitPages(stdout, r.Start), pageCount, r, nil
}

// info runs pdfinfo for the total page count. It is best-effort: any failure
// leaves pageCount at 0 without failing the extraction. The stderr text is
// returned so an encrypted-PDF message can still be classified.
func (e *Extractor) info(ctx context.Context, path string) (stderrText string, pageCount int) {
	stdout, stderr, err := e.run(ctx, e.pdfInfo(), path)
	if err != nil {
		return string(stderr), 0
	}
	if m := pagesRe.FindSubmatch(stdout); m != nil {
		if n, perr := strconv.Atoi(string(m[1])); perr == nil {
			pageCount = n
		}
	}
	return "", pageCount
}

func (e *Extractor) tempRoot() string {
	if e.TempRoot != "" {
		return e.TempRoot
	}
	return os.TempDir()
}

func (e *Extractor) run(ctx context.Context, bin string, args ...string) ([]byte, []byte, error) {
	if e.Run != nil {
		return e.Run(ctx, bin, args...)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	proctree.Configure(cmd, proctree.DefaultGrace)
	stdout := &cappedBuffer{limit: maxStdout}
	stderr := &cappedBuffer{limit: maxStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	if stdout.overflow {
		// The capped buffer stopped reading, so the real output is at least one
		// byte past the limit; report that floor, never a fake exact size.
		err = errors.Join(err, fmt.Errorf("document: extraction output too large: %w", media.AtLeast(uint64(maxStdout+1), maxStdout)))
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = errors.Join(err, ctxErr)
		}
	}
	return stdout.Bytes(), stderr.Bytes(), err
}

var pagesRe = regexp.MustCompile(`(?m)^Pages:\s+(\d+)`)

// splitPages splits pdftotext stdout on the form-feed page separator. The
// first text block is page startNum; empty trailing blocks are dropped.
func splitPages(stdout []byte, startNum int) []Page {
	raw := strings.Split(string(stdout), "\f")
	pages := make([]Page, 0, len(raw))
	num := startNum
	for index, block := range raw {
		if strings.TrimSpace(block) == "" {
			continue
		}
		pages = append(pages, Page{Num: num + index, Text: block})
	}
	return pages
}

var (
	passwordRe = regexp.MustCompile(`(?i)password|encrypted|decrypt|incorrect password`)
	noTextRe   = regexp.MustCompile(`(?i)syntax error|damaged|invalid|\bcorrupt\b`)
)

// classifyExtractErr maps a failed/empty pdftotext+pdfinfo run onto the honest
// sentinel: a password message, a scan with no text, or a plain read failure.
func classifyExtractErr(stderr string) error {
	msg := strings.TrimSpace(stderr)
	switch {
	case passwordRe.MatchString(msg):
		return ErrEncrypted
	case noTextRe.MatchString(msg):
		return fmt.Errorf("document: unreadable pdf: %s", bound(msg))
	case msg == "":
		return ErrNoText
	default:
		return fmt.Errorf("document: read failed: %s", bound(msg))
	}
}

// bound trims a diagnostic message so no unbounded provider stderr reaches the
// user-visible path.
func bound(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		return s[:200]
	}
	return s
}

// cappedBuffer keeps at most limit bytes and discards the rest while always
// reporting the full write length, so a noisy child never blocks on a full
// pipe and never grows the parent's memory.
type cappedBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (w *cappedBuffer) Write(p []byte) (int, error) {
	if len(p) > w.limit-w.buf.Len() {
		w.overflow = true
	}
	if remaining := w.limit - w.buf.Len(); remaining > 0 {
		if len(p) <= remaining {
			w.buf.Write(p)
		} else {
			w.buf.Write(p[:remaining])
		}
	}
	return len(p), nil
}

func (w *cappedBuffer) Bytes() []byte { return w.buf.Bytes() }
