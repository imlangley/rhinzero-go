// local_bench_test.go — local document benchmarks. Pure parsing/formatting is
// LP local-pure; the fake Run seam is a labeled provider boundary; the real
// Poppler extraction is a host-tool direct benchmark that SKIPS when the
// binaries are missing. No live document or operator file is read.
package document

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func BenchmarkLocalDocumentValidatePDF(b *testing.B) {
	valid := []byte("%PDF-1.7\n1 0 obj<</Type/Catalog>>endobj\n%%EOF\n")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := ValidatePDF(valid); err != nil {
			b.Fatalf("ValidatePDF: %v", err)
		}
		if err := ValidatePDF([]byte("plain text")); err == nil {
			b.Fatal("non-PDF buffer accepted")
		}
	}
}

func BenchmarkLocalDocumentParsePageRange(b *testing.B) {
	cases := []struct {
		in          string
		start, end  int
		clamped     bool
		wantInvalid bool
	}{
		{"hal 23-30", 23, 30, false, false},
		{"page 5", 5, 5, false, false},
		{"1-999", 1, MaxExplicitRangePages, true, false},
		{"9-3", 0, 0, false, true},
		{"", 0, 0, false, false},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, tc := range cases {
			r, err := ParsePageRange(tc.in)
			if tc.wantInvalid {
				if err == nil {
					b.Fatalf("ParsePageRange(%q) accepted an invalid range", tc.in)
				}
				continue
			}
			if err != nil {
				b.Fatalf("ParsePageRange(%q): %v", tc.in, err)
			}
			if tc.in == "" {
				if r != nil {
					b.Fatalf("empty range = %+v", r)
				}
				continue
			}
			if r == nil || r.Start != tc.start || r.End != tc.end || r.Clamped != tc.clamped {
				b.Fatalf("ParsePageRange(%q) = %+v", tc.in, r)
			}
		}
	}
}

func BenchmarkLocalDocumentSanitizeMeta(b *testing.B) {
	input := "bad\x00name/with:unsafe*chars? and spaces"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got := SanitizeMeta(input, "fallback")
		if got == "" || strings.ContainsAny(got, `\/:*?"<>|`) || strings.ContainsRune(got, 0) {
			b.Fatalf("SanitizeMeta = %q", got)
		}
		if runeLen(got) > MaxMetaChars {
			b.Fatalf("SanitizeMeta length = %d", runeLen(got))
		}
	}
}

func BenchmarkLocalDocumentBuildPageMarkedText(b *testing.B) {
	pages := make([]Page, 8)
	for i := range pages {
		pages[i] = Page{Num: i + 1, Text: fmt.Sprintf("Local page %d body", i+1)}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		text, truncated := BuildPageMarkedText(pages, "")
		if truncated {
			b.Fatal("small page set truncated")
		}
		for _, want := range []string{"[halaman 1]", "[halaman 8]", "Local page 3 body"} {
			if !strings.Contains(text, want) {
				b.Fatalf("marked text missing %q: %q", want, text)
			}
		}
	}
}

func BenchmarkLocalDocumentFormatInfoAndTextOutput(b *testing.B) {
	res := Result{
		Text: "[halaman 1]\nhello", FullLength: 16, PageCount: 3, ParsedPages: 1,
		Range: PageRange{Start: 1, End: 1, Clamped: true},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		info := FormatDocumentInfo("file.pdf", "application/pdf", 2<<20, true)
		if !strings.Contains(info, "2.00 MB") || !strings.Contains(info, "pdf tools: support") {
			b.Fatalf("FormatDocumentInfo = %q", info)
		}
		out := BuildTextOutput(res)
		if !strings.Contains(out, "range dipotong") || !strings.Contains(out, "[halaman 1]") {
			b.Fatalf("BuildTextOutput = %q", out)
		}
	}
}

// localBenchRun is the labeled fake Run seam for the local extraction benchmark.
type localBenchRun struct {
	text func() ([]byte, []byte, error)
	info func() ([]byte, []byte, error)
}

func (f *localBenchRun) run(_ context.Context, bin string, _ ...string) ([]byte, []byte, error) {
	if strings.Contains(bin, "info") {
		return f.info()
	}
	return f.text()
}

func BenchmarkLocalDocumentExtractFakeRunner(b *testing.B) {
	f := &localBenchRun{
		text: func() ([]byte, []byte, error) {
			return []byte("first page\fsecond page\fthird page\f"), nil, nil
		},
		info: func() ([]byte, []byte, error) { return []byte("Pages:          3\n"), nil, nil },
	}
	e := &Extractor{Run: f.run}
	data := []byte("%PDF-1.4\nsynthetic\n%%EOF\n")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := e.Extract(context.Background(), data, nil)
		if err != nil {
			b.Fatalf("Extract: %v", err)
		}
		if res.PageCount != 3 || res.ParsedPages != 3 || !strings.Contains(res.Text, "[halaman 3]") {
			b.Fatalf("extract result = %+v", res)
		}
	}
}

// BenchmarkLocalDocumentExtractRealPoppler is the host-tool direct path: a real
// pdftotext/pdfinfo run over a synthetic, valid multipage PDF. It skips when the
// host lacks Poppler; a fake seam is never counted as native extraction.
func BenchmarkLocalDocumentExtractRealPoppler(b *testing.B) {
	if _, err := exec.LookPath("pdftotext"); err != nil {
		b.Skip("pdftotext not installed; native extraction not measured")
	}
	if _, err := exec.LookPath("pdfinfo"); err != nil {
		b.Skip("pdfinfo not installed; native extraction not measured")
	}
	pages := []string{"Local bench page one", "Local bench page two", "Local bench page three"}
	pdf := localBenchMultipagePDF(pages)
	e := &Extractor{TempRoot: b.TempDir()}
	b.SetBytes(int64(len(pdf)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := e.Extract(context.Background(), pdf, nil)
		if err != nil {
			b.Fatalf("real Poppler Extract: %v", err)
		}
		if res.PageCount != 3 || res.ParsedPages != 3 {
			b.Fatalf("real extraction pages = %+v", res)
		}
		for _, want := range []string{"[halaman 1]", "[halaman 2]", "[halaman 3]", "Local bench page two"} {
			if !strings.Contains(res.Text, want) {
				b.Fatalf("real extraction missing %q: %q", want, res.Text)
			}
		}
	}
}

// TestLocalBenchMultipagePDFFixture is the small self-check for the synthetic
// PDF harness used by the native benchmark.
func TestLocalBenchMultipagePDFFixture(t *testing.T) {
	pages := []string{"one", "two", "three"}
	pdf := localBenchMultipagePDF(pages)
	if !bytes.HasPrefix(pdf, []byte("%PDF-")) || !bytes.HasSuffix(pdf, []byte("%%EOF\n")) {
		t.Fatalf("synthetic PDF shape invalid: %q", pdf)
	}
	if !bytes.Contains(pdf, []byte("/Root 1 0 R")) {
		t.Fatal("synthetic PDF trailer has no catalog root")
	}

	marker := []byte("\nstartxref\n")
	idx := bytes.LastIndex(pdf, marker)
	if idx < 0 {
		t.Fatal("synthetic PDF has no startxref")
	}
	var startXref int
	if _, err := fmt.Sscanf(string(pdf[idx+len(marker):]), "%d", &startXref); err != nil {
		t.Fatalf("parse startxref: %v", err)
	}
	if startXref <= 0 || startXref >= len(pdf) || !bytes.HasPrefix(pdf[startXref:], []byte("xref\n")) {
		t.Fatalf("startxref = %d does not point at the xref table", startXref)
	}

	const sizeLine = "xref\n0 "
	pos := startXref + len(sizeLine)
	lineEnd := bytes.IndexByte(pdf[pos:], '\n')
	if lineEnd < 0 {
		t.Fatal("xref size line is unterminated")
	}
	var size int
	if _, err := fmt.Sscanf(string(pdf[pos:pos+lineEnd]), "%d", &size); err != nil {
		t.Fatalf("parse xref size: %v", err)
	}
	fontObj := 3 + 2*len(pages)
	if size != fontObj+1 {
		t.Fatalf("xref size = %d, want %d", size, fontObj+1)
	}

	entries := pos + lineEnd + 1 + 20 // skip the object-0 free entry
	offByNum := make([]int, size)
	for n := 1; n < size; n++ {
		start := entries + (n-1)*20
		if start+20 > len(pdf) {
			t.Fatalf("xref entry %d is truncated", n)
		}
		off, err := strconv.Atoi(strings.TrimSpace(string(pdf[start : start+10])))
		if err != nil {
			t.Fatalf("xref entry %d offset: %v", n, err)
		}
		if off <= 0 || off >= len(pdf) || !bytes.HasPrefix(pdf[off:], []byte(fmt.Sprintf("%d 0 obj\n", n))) {
			t.Fatalf("xref entry %d offset %d does not point at object %d", n, off, n)
		}
		offByNum[n] = off
	}

	if !bytes.HasPrefix(pdf[offByNum[1]:], []byte("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>")) {
		t.Fatal("object 1 is not the catalog pointing at the page tree")
	}
	if !bytes.Contains(pdf[offByNum[2]:], []byte("/Count 3")) {
		t.Fatal("object 2 does not declare three pages")
	}
	for i := range pages {
		contentObj := 3 + len(pages) + i
		obj := pdf[offByNum[contentObj]:]
		_, lengthValue, ok := strings.Cut(string(obj), "/Length ")
		if !ok {
			t.Fatalf("content object %d has no /Length field", contentObj)
		}
		lengthValue, _, ok = strings.Cut(lengthValue, " >>")
		if !ok {
			t.Fatalf("content object %d /Length field is unterminated", contentObj)
		}
		declared, err := strconv.Atoi(strings.TrimSpace(lengthValue))
		if err != nil || declared < 0 {
			t.Fatalf("content object %d length: %v", contentObj, err)
		}
		streamMarker := []byte("\nstream\n")
		streamAt := bytes.Index(obj, streamMarker)
		if streamAt < 0 {
			t.Fatalf("content object %d has no stream", contentObj)
		}
		data := obj[streamAt+len(streamMarker):]
		end := bytes.Index(data, []byte("\nendstream"))
		if end < 0 || end != declared {
			t.Fatalf("content object %d declared length %d, actual %d", contentObj, declared, end)
		}
	}
}

// localBenchMultipagePDF builds a small valid PDF with one text line per page.
// It is deterministic and synthetic, so it never depends on operator data.
func localBenchMultipagePDF(pages []string) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n%\xE2\xE3\xCF\xD3\n")
	fontObj := 3 + 2*len(pages)
	offsets := make([]int, fontObj+1)
	add := func(num int, body string) {
		offsets[num] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", num, body)
	}
	kids := make([]string, len(pages))
	for i := range pages {
		kids[i] = fmt.Sprintf("%d 0 R", 3+i)
	}
	add(1, "<< /Type /Catalog /Pages 2 0 R >>")
	add(2, fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(pages)))
	for i, text := range pages {
		contentObj := 3 + len(pages) + i
		stream := fmt.Sprintf("BT /F1 18 Tf 50 700 Td (%s) Tj ET", localBenchPDFEscape(text))
		add(3+i, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R >>", fontObj, contentObj))
		add(contentObj, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	}
	add(fontObj, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", fontObj+1)
	for n := 1; n <= fontObj; n++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[n])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", fontObj+1, xref)
	return buf.Bytes()
}

func localBenchPDFEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, "(", `\(`, ")", `\)`).Replace(s)
}
