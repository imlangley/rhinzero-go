package commands

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

// The helpers below reproduce the pre-optimization implementations verbatim.
// They exist only so the output-equivalence claim is checked by a test instead
// of by inspection.

func legacyUICard(heading string, rows ...string) string {
	heading = strings.TrimSpace(heading)
	lines := make([]string, 0, 1+len(rows))
	if heading != "" {
		lines = append(lines, "*"+heading+"*")
	}
	for _, row := range rows {
		if row == "" {
			continue
		}
		for _, line := range strings.Split(row, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			lines = append(lines, uiCardLine(trimmed))
		}
	}
	return strings.Join(lines, "\n")
}

func legacyClampRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n || n <= 0 {
		return s
	}
	if n <= 3 {
		return string(r[:n])
	}
	return string(r[:n-3]) + "..."
}

func legacyMenuCategoryLabel(category string) string {
	labels := map[string]string{
		"umum": "Umum", "owner": "Owner", "ai": "AI & gambar", "maker": "Stiker & gambar",
		"download": "Unduhan", "utility": "Alat & utilitas", "group": "Grup", "media": "Media",
		"game": "Permainan", "lainnya": "Lainnya",
	}
	if label, ok := labels[strings.ToLower(category)]; ok {
		return label
	}
	if category == "" {
		return "Lainnya"
	}
	return strings.ToUpper(category[:1]) + category[1:]
}

func legacyRenderPageContent(lines []pdfLine) []byte {
	var b bytes.Buffer
	y := pdfPageHeight - pdfMarginY
	for _, line := range lines {
		fmt.Fprintf(&b, "BT /F1 %d Tf %d %d Td (%s) Tj ET\n",
			pdfFontSize, pdfMarginX, y, escapePDFLiteral(encodeWinAnsi(line.text)))
		y -= pdfLineAdvance
		if line.paraEnd {
			y -= pdfParagraphAdvance
		}
	}
	return b.Bytes()
}

func TestTextPerfUICardSplitSeqEquivalence(t *testing.T) {
	cases := [][]string{
		{"STATUS", "a", "b"},
		{"", "satu\ndua", "", "trailing\n", " leading"},
		{"HEAD\nING", "\n", "x\ny\n", "z"},
		{"  spaced  ", "│ unicode · middle dot", "a\n\nb"},
	}
	want := []string{
		legacyUICard(cases[0][0], cases[0][1:]...),
		"- satu\n- dua\n\n- trailing\n\n- leading",
		"*HEAD\nING*\n\n- x\n- y\n\n- z",
		"*spaced*\n- │ unicode · middle dot\n- a\n\n- b",
	}
	got, legacy := uiCard(cases[0][0], cases[0][1:]...), legacyUICard(cases[0][0], cases[0][1:]...)
	if got != legacy || got != want[0] {
		t.Errorf("unchanged case: uiCard = %q, legacy %q, want %q", got, legacy, want[0])
	}
	for i := 1; i < len(cases); i++ {
		if got := uiCard(cases[i][0], cases[i][1:]...); got != want[i] {
			t.Errorf("changed case %d: uiCard = %q, want %q", i, got, want[i])
		}
	}
}

func TestTextPerfClampRunesInvalidUTF8Equivalence(t *testing.T) {
	invalid := string([]byte{0xff, 0xfe, 0x61})
	cases := []struct {
		s string
		n int
	}{
		{"", -1}, {"", 0}, {"abc", 0}, {"abc", 2}, {"abc", 3}, {"abc", 4},
		{"héllo 😀 dunia", 3}, {"héllo 😀 dunia", 4}, {"héllo 😀 dunia", 40},
		{invalid, 2}, {invalid, 3}, {invalid, 5}, {invalid, -1},
	}
	for _, c := range cases {
		if got, want := clampRunes(c.s, c.n), legacyClampRunes(c.s, c.n); got != want {
			t.Errorf("clampRunes(%q, %d) = %q, want %q", c.s, c.n, got, want)
		}
	}
}

func TestTextPerfMenuLabelHoistEquivalence(t *testing.T) {
	for _, c := range []string{"", "umum", "UMUM", "ai", "maker", "custom", "GROUP", "b\ar", "日本語"} {
		if got, want := menuCategoryLabel(c), legacyMenuCategoryLabel(c); got != want {
			t.Errorf("menuCategoryLabel(%q) = %q, want %q", c, got, want)
		}
	}
}

func TestTextPerfRenderMenuListPreallocOutput(t *testing.T) {
	categories := []dispatch.CatalogEntry{
		{Category: "umum", Commands: []dispatch.CommandInfo{
			{Name: "menu", Description: "Daftar semua perintah"},
			{Name: "about", Description: "Info"},
		}},
		{Category: "custom", Commands: []dispatch.CommandInfo{{Name: "x"}}},
	}
	want := "*Semua Menu*\n" +
		"- 3 perintah · 2 kategori\n\n" +
		"*Umum*\n" +
		"- `!menu` · Daftar semua perintah\n" +
		"- `!about` · Info\n\n" +
		"*Custom*\n" +
		"- `!x`\n\n" +
		"*Cara Pakai*\n" +
		"- *Detail satu perintah*: `!menu help <perintah>`\n" +
		"- *Satu kategori saja*: `!menu <kategori>`"
	if got := renderFullMenu("!", true, categories); got != want {
		t.Fatalf("renderFullMenu = %q, want %q", got, want)
	}
}

func TestTextPerfPDFPageContentLegacyEquivalence(t *testing.T) {
	lines := []pdfLine{
		{text: `plain (x) \ slash`, paraEnd: false},
		{text: "café — naïve", paraEnd: true},
		{text: "", paraEnd: true},
		{text: "last line", paraEnd: false},
	}
	got, want := renderPageContent(lines), legacyRenderPageContent(lines)
	if !bytes.Equal(got, want) {
		t.Fatalf("renderPageContent = %q, want %q", got, want)
	}
}
