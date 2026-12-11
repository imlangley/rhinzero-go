package ai

import (
	"strings"
	"testing"
	"unicode/utf16"
)

func TestSanitizeInputTextBoundaries(t *testing.T) {
	if got := SanitizeInputText("halo", 0); got != "halo" {
		t.Fatalf("default cap changed short text: %q", got)
	}
	// 3999/4000/4001 UTF-16 units (emoji counts as 2).
	short := strings.Repeat("a", 3999)
	if got := SanitizeInputText(short, 4000); strings.Contains(got, "dipotong") {
		t.Fatal("3999 units truncated")
	}
	exact := strings.Repeat("a", 4000)
	if got := SanitizeInputText(exact, 4000); strings.Contains(got, "dipotong") {
		t.Fatal("4000 units truncated")
	}
	long := strings.Repeat("a", 4001)
	got := SanitizeInputText(long, 4000)
	if !strings.Contains(got, "batas 4000 karakter") || strings.Contains(got, "aaaaa\na") {
		t.Fatalf("4001 units not capped with marker: %q", got[len(got)-80:])
	}
	emoji := "👍" + strings.Repeat("a", 3999) // 4001 units
	if got := SanitizeInputText(emoji, 4000); !strings.Contains(got, "dipotong") {
		t.Fatal("non-BMP emoji miscounted as 1 unit")
	}
	if got := SanitizeInputText("👍"+strings.Repeat("a", 3998), 4000); strings.Contains(got, "dipotong") {
		t.Fatal("emoji at exactly 4000 units truncated")
	}
}

func TestUTF16LenMatchesEncode(t *testing.T) {
	cases := []string{
		"", "halo", "日本語", "👍🏽", "e\u0301", string([]byte{0xff, 0xfe, 'a'}),
	}
	for _, s := range cases {
		want := len(utf16.Encode([]rune(s)))
		if got := utf16Len(s); got != want {
			t.Errorf("utf16Len(%q) = %d, want %d", s, got, want)
		}
	}
	if got := SanitizeInputText("👍"+strings.Repeat("a", 4000), 4000); !strings.Contains(got, "dipotong") {
		t.Fatalf("astral cap lost: %d bytes", len(got))
	}
}

func TestSanitizeInputTextMentionRules(t *testing.T) {
	if got := SanitizeInputText("@1234567890", 4000); got != "" {
		t.Fatalf("mention-only input leaked: %q", got)
	}
	got := SanitizeInputText("halo @6281234567890 dan @628111@c.us ok", 4000)
	if strings.Contains(got, "6281234567890") || strings.Contains(got, "628111") {
		t.Fatalf("JID mention leaked: %q", got)
	}
	if got := SanitizeInputText("email a@b.com dan @nama prose", 4000); !strings.Contains(got, "a@b.com") || !strings.Contains(got, "@nama") {
		t.Fatalf("natural @ usage stripped: %q", got)
	}
	// v1's \d{5,15}\b does NOT match a 16+ digit run (no word boundary inside a
	// digit run), so such tokens are preserved verbatim — pinned as source truth.
	if got := SanitizeInputText("@12345678901234567890", 4000); !strings.Contains(got, "12345678901234567890") {
		t.Fatalf("v1 keeps 16+ digit tokens verbatim: %q", got)
	}
	if got := SanitizeInputText("  a \n\n b  ", 4000); got != "a b" {
		t.Fatalf("whitespace not collapsed: %q", got)
	}
}

func TestSanitizeQuotedText(t *testing.T) {
	if got := SanitizeQuotedText("@6281234567890  hai\n\nworld"); got != "hai world" {
		t.Fatalf("quoted sanitize = %q", got)
	}
	if got := SanitizeQuotedText("@6281234567890"); got != "" {
		t.Fatalf("mention-only quoted = %q, want empty", got)
	}
}
