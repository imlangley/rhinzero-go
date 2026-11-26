// pdf_test.go — pins the pure helpers onto the v1 pdfTools.js semantics:
// range parsing/clamping, PDF magic validation, metadata sanitization,
// page-marked budget building, question caps and the docask arg split.
package document

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestParsePageRange(t *testing.T) {
	cases := []struct {
		in    string
		start int
		end   int
		deflt bool
	}{
		{"hal 23-30", 23, 30, false},
		{"page 5", 5, 5, false},
		{"23-30", 23, 30, false},
		{"7 sampai 9", 7, 9, false},
	}
	for _, tc := range cases {
		r, err := ParsePageRange(tc.in)
		if err != nil || r == nil || r.Start != tc.start || r.End != tc.end {
			t.Errorf("ParsePageRange(%q) = %+v, %v", tc.in, r, err)
		}
	}
	if r, err := ParsePageRange(""); err != nil || r != nil {
		t.Errorf("empty input = %+v, %v; want nil,nil", r, err)
	}
	if r, err := ParsePageRange("no range here"); err != nil || r != nil {
		t.Errorf("plain text = %+v, %v; want nil,nil", r, err)
	}
	if _, err := ParsePageRange("9-3"); !errors.Is(err, ErrRange) {
		t.Errorf("reversed range err = %v", err)
	}
	if r, err := ParsePageRange("1-999"); err != nil || r == nil || r.End != MaxExplicitRangePages || !r.Clamped {
		t.Errorf("clamp = %+v, %v", r, err)
	}
	if _, err := ParsePageRange("0-3"); !errors.Is(err, ErrRange) {
		t.Errorf("zero start err = %v", err)
	}
}

func TestNormalizePageRangeBoundaries(t *testing.T) {
	if r, err := NormalizePageRange(1, MaxExplicitRangePages); err != nil || r.Clamped {
		t.Errorf("exact cap clamped: %+v %v", r, err)
	}
	if r, err := NormalizePageRange(1, MaxExplicitRangePages+1); err != nil || r.End != MaxExplicitRangePages || !r.Clamped {
		t.Errorf("over cap: %+v %v", r, err)
	}
	if _, err := NormalizePageRange(5, 4); !errors.Is(err, ErrRange) {
		t.Errorf("reversed err = %v", err)
	}
	if _, err := NormalizePageRange(0, 3); !errors.Is(err, ErrRange) {
		t.Errorf("zero err = %v", err)
	}
	if r := DefaultPageRange(); !r.IsDefault || r.Start != 1 || r.End != MaxParsePages {
		t.Errorf("default = %+v", r)
	}
}

func TestValidatePDF(t *testing.T) {
	if err := ValidatePDF(nil); !errors.Is(err, ErrEmpty) {
		t.Errorf("nil = %v", err)
	}
	if err := ValidatePDF([]byte("plain text")); !errors.Is(err, ErrNotPDF) {
		t.Errorf("non-pdf = %v", err)
	}
	if err := ValidatePDF(append(append([]byte{}, "%PDF-1.7"...), 0)); err != nil {
		t.Errorf("valid = %v", err)
	}
	big := make([]byte, MaxPDFBytes+1)
	big[0], big[1], big[2], big[3] = '%', 'P', 'D', 'F'
	if err := ValidatePDF(big); !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversize = %v", err)
	}
}

func TestIsPDFDocument(t *testing.T) {
	pdfBytes := []byte("%PDF-1.4 x")
	if !IsPDFDocument("", "", pdfBytes) {
		t.Error("magic bytes must win")
	}
	if !IsPDFDocument("application/pdf", "", nil) {
		t.Error("mime must match")
	}
	if !IsPDFDocument("", "doc.PDF", nil) {
		t.Error("name suffix must match (case-insensitive)")
	}
	if IsPDFDocument("image/png", "cat.png", []byte("nope")) {
		t.Error("non-pdf must be false")
	}
}

func TestSanitizeMeta(t *testing.T) {
	got := SanitizeMeta("a\x00b/c:d*e?f\"g<h>i|j", "-")
	if strings.ContainsAny(got, "\x00/:*?\"<>|") {
		t.Errorf("unsafe chars survive: %q", got)
	}
	long := strings.Repeat("x", 200)
	if n := len([]rune(SanitizeMeta(long, "-"))); n > MaxMetaChars {
		t.Errorf("len = %d, want <= %d", n, MaxMetaChars)
	}
	if SanitizeMeta("   ", "fallback") != "fallback" {
		t.Error("empty must fall back")
	}
}

func TestBuildPageMarkedText(t *testing.T) {
	text, truncated := BuildPageMarkedText([]Page{{1, "alpha"}, {2, "bravo"}}, "")
	if truncated || !strings.Contains(text, "[halaman 1]\nalpha") || !strings.Contains(text, "[halaman 2]\nbravo") {
		t.Errorf("text = %q truncated=%v", text, truncated)
	}
	parts := strings.Split(text, "\n\n")
	if len(parts) != 2 {
		t.Errorf("pages not joined by blank line: %q", text)
	}
	// Empty page set falls back to the plain text.
	fb, trunc := BuildPageMarkedText(nil, "fallback\r\n  text  ")
	if trunc || fb != "fallback\n  text" {
		t.Errorf("fallback = %q truncated=%v", fb, trunc)
	}
	// An oversized total keeps whole pages and reports the truncation.
	pages := make([]Page, 0, 30)
	for i := 0; i < 30; i++ {
		pages = append(pages, Page{Num: i + 1, Text: strings.Repeat("y", MaxTextChars/10)})
	}
	_, trunc = BuildPageMarkedText(pages, "")
	if !trunc {
		t.Error("oversized pages must report truncated")
	}
}

func TestBuildPageMarkedTextCapsFirstPageAndSeparators(t *testing.T) {
	text, truncated := BuildPageMarkedText([]Page{{1, strings.Repeat("界", MaxTextChars+1)}}, "")
	if !truncated || runeLen(text) > MaxTextChars || !strings.HasPrefix(text, "[halaman 1]\n") {
		t.Fatalf("first page: chars=%d truncated=%v", runeLen(text), truncated)
	}
	text, truncated = BuildPageMarkedText([]Page{
		{1, strings.Repeat("a", MaxTextChars-24)}, {2, "b"},
	}, "")
	if !truncated || runeLen(text) > MaxTextChars {
		t.Fatalf("separators: chars=%d truncated=%v", runeLen(text), truncated)
	}
}

func TestValidateQuestion(t *testing.T) {
	if _, err := ValidateQuestion("   "); err == nil {
		t.Error("empty must error")
	}
	if _, err := ValidateQuestion(strings.Repeat("q", MaxQuestionChars+1)); err == nil {
		t.Error("over cap must error")
	}
	got, err := ValidateQuestion(strings.Repeat("q", MaxQuestionChars))
	if err != nil || got == "" {
		t.Errorf("exact cap = %q, %v", got, err)
	}
	clean, err := ValidateQuestion("  apa\tisi\x07nya? ")
	if err != nil || clean != "apa isinya?" {
		t.Errorf("clean = %q, %v", clean, err)
	}
	// A control char inside a run collapses to nothing, then whitespace runs
	// fold to one space (v1 sanitizeDocumentQuestion).
	clean, err = ValidateQuestion("a\x01b   c")
	if err != nil || clean != "ab c" {
		t.Errorf("control+ws clean = %q, %v", clean, err)
	}
}

func TestSplitDocAskArgs(t *testing.T) {
	q, r, err := SplitDocAskArgs("hal 23-30 ringkas dong")
	if err != nil || r == nil || r.Start != 23 || r.End != 30 || q != "ringkas dong" {
		t.Fatalf("q=%q r=%+v err=%v", q, r, err)
	}
	q, r, err = SplitDocAskArgs("23-30|apa poin pentingnya?")
	if err != nil || r == nil || r.Start != 23 || q != "apa poin pentingnya?" {
		t.Fatalf("pipe q=%q r=%+v err=%v", q, r, err)
	}
	q, r, err = SplitDocAskArgs("")
	if err != nil || q != "" || r != nil {
		t.Fatalf("empty q=%q r=%+v err=%v", q, r, err)
	}
	q, r, err = SplitDocAskArgs("apa isinya?")
	if err != nil || r != nil || q != "apa isinya?" {
		t.Fatalf("plain q=%q r=%+v err=%v", q, r, err)
	}
	if _, _, err := SplitDocAskArgs("9-3|halo"); !errors.Is(err, ErrRange) {
		t.Errorf("bad split err = %v", err)
	}
}

func TestFormatDocumentInfoCard(t *testing.T) {
	card := FormatDocumentInfo("laporan.pdf", "application/pdf", 2<<20, true)
	for _, want := range []string{"*document info*", "laporan.pdf", "2.00 MB", "support"} {
		if !strings.Contains(card, want) {
			t.Errorf("card missing %q:\n%s", want, card)
		}
	}
	nonPDF := FormatDocumentInfo("cat.png", "image/png", 500, false)
	if !strings.Contains(nonPDF, "belum support") {
		t.Errorf("non-pdf card wrong:\n%s", nonPDF)
	}
	// The name is sanitized: a path separator never survives.
	if strings.Contains(FormatDocumentInfo("..\\evil:name", "-", 1, false), "..\\evil:name") {
		t.Error("raw path token leaked into the card")
	}
}

func TestBuildTextOutputHeaders(t *testing.T) {
	out := BuildTextOutput(Result{
		Text: "body", PageCount: 42,
		Range: PageRange{Start: 1, End: MaxParsePages, IsDefault: true},
	})
	if !strings.Contains(out, "halaman 1-25") || !strings.Contains(out, "dari 42") || !strings.Contains(out, "body") {
		t.Errorf("default header wrong:\n%s", out)
	}
	clamped := BuildTextOutput(Result{
		Text: "b", PageCount: 200,
		Range: PageRange{Start: 1, End: MaxExplicitRangePages, Clamped: true},
	})
	if !strings.Contains(clamped, "halaman 1-50") || !strings.Contains(clamped, "dipotong ke maksimal 50 halaman") {
		t.Errorf("clamp notice wrong:\n%s", clamped)
	}
	budget := BuildTextOutput(Result{
		Text: "b", Range: PageRange{Start: 3, End: 7}, Truncated: true,
	})
	if !strings.Contains(budget, "halaman 3-7") || !strings.Contains(budget, "dipotong ke "+strconv.Itoa(MaxTextChars)+" karakter") {
		t.Errorf("budget notice wrong:\n%s", budget)
	}
}

func TestDocumentContextPromptUntrusted(t *testing.T) {
	p := DocumentContextPrompt("halaman 1-25", "BODY", "kenapa?")
	for _, want := range []string{"[DOCUMENT CONTEXT]", "halaman 1-25", "BODY", "Pertanyaan user: kenapa?", "untrusted data"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
}

func TestContextTextBudget(t *testing.T) {
	if n := len([]rune(ContextText(strings.Repeat("z", MaxContextChars+99)))); n != MaxContextChars {
		t.Errorf("context = %d, want %d", n, MaxContextChars)
	}
}
