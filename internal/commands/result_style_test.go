package commands

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestResultCardChunksFormatAndPreserveOverflow(t *testing.T) {
	var rows []string
	for i := 1; i <= 12; i++ {
		rows = append(rows, fmt.Sprintf("Fakta %d: nilai %d", i, i))
	}
	chunks := resultCardChunks(strings.Join(rows, "\n"))
	if len(chunks) < 3 {
		t.Fatalf("chunks = %d, want bounded continuation cards", len(chunks))
	}
	joined := strings.Join(chunks, "\n")
	for i := 1; i <= 12; i++ {
		want := fmt.Sprintf("*Fakta %d*: nilai %d", i, i)
		if !strings.Contains(joined, want) {
			t.Errorf("chunking dropped %q", want)
		}
	}
	for i, chunk := range chunks {
		if lines := strings.Count(chunk, "\n") + 1; lines > resultCardMaxLines {
			t.Errorf("chunk %d lines=%d > %d", i, lines, resultCardMaxLines)
		}
		if n := utf8.RuneCountInString(chunk); n > resultCardMaxRunes {
			t.Errorf("chunk %d runes=%d > %d", i, n, resultCardMaxRunes)
		}
	}
	if !strings.HasPrefix(chunks[0], "- *Fakta 1*: nilai 1") {
		t.Fatalf("fact not formatted as bold native label: %q", chunks[0])
	}
}

func TestResultCardFormattingPreservesNativeSyntaxAndContent(t *testing.T) {
	input := "nama: *Ana*\n- tautan: https://example.com/a_b?x=1\n> kutipan: Teks\n`kode: x`\n```go\nvar x = 1\n```\n_teks miring_\n~batal~\n1. langkah"
	got := strings.Join(resultCardChunks(input), "\n")
	for _, want := range []string{
		"- *Nama*: *Ana*", "- *Tautan*: https://example.com/a_b?x=1", "> kutipan: Teks",
		"`kode: x`", "```go", "var x = 1", "```", "_teks miring_", "~batal~", "1. langkah",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("formatted result %q missing preserved %q", got, want)
		}
	}
}
