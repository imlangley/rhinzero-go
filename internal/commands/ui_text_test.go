package commands

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
)

// uiAllowedNonASCII is the whole non-ASCII set the theme may emit: the card
// frame and the middle dot separator. Everything else must be ASCII.
var uiAllowedNonASCII = map[rune]bool{
	'·': true,
	'╭': true, '─': true, '│': true, '╰': true,
	// Functional truncation marker is ASCII "..." — no decorative non-ASCII.
}

// assertThemeCodepoints fails on any non-ASCII code point outside the allowed
// separator, including emoji, variation selectors, ZWJ, box art and the
// forbidden v1 decorations. It is the enforcement behind ADDENDUM 3.
func assertThemeCodepoints(t *testing.T, name, out string) {
	t.Helper()
	for _, r := range out {
		if r < 0x80 || uiAllowedNonASCII[r] {
			continue
		}
		t.Errorf("%s contains disallowed code point U+%04X %q", name, r, string(r))
	}
}

// TestUICardFrame locks the one card shape every user-facing command uses.
// A change here changes the whole bot's look, so it must be deliberate.
func TestUICardFrame(t *testing.T) {
	got := uiCard("STATUS", uiFact("Plan", "Free"), uiFact("Kosong", ""), uiItem("Umum · 7 perintah"))
	want := "*STATUS*\n- *Plan*: Free\n- *Kosong*\n- Umum · 7 perintah"
	if got != want {
		t.Fatalf("card = %q, want %q", got, want)
	}
	assertThemeCodepoints(t, "card", got)
	assertFramedCard(t, "card", got)
}

// TestUICardPreservesStepsAndMultilineCode checks native syntax and code whitespace.
func TestUICardPreservesStepsAndMultilineCode(t *testing.T) {
	got := uiCard("Bantuan", uiSteps("langkah satu", "langkah dua"), "```go\n\n  url := \"x\"\n```", "`inline`", "~dibatalkan~", "_miring_", "> kutipan", "https://example.com/a_b")
	for _, want := range []string{"1. langkah satu", "2. langkah dua", "```go\n\n  url := \"x\"\n```", "`inline`", "~dibatalkan~", "_miring_", "> kutipan", "https://example.com/a_b"} {
		if !strings.Contains(got, want) {
			t.Errorf("card %q lost %q", got, want)
		}
	}
	if strings.Contains(got, "- 1. langkah") || strings.Contains(got, "- 2. langkah") || strings.Contains(got, "- url :=") || strings.Contains(got, "- `inline`") || strings.Contains(got, "- ~dibatalkan~") || strings.Contains(got, "- _miring_") || strings.Contains(got, "- > kutipan") {
		t.Fatalf("ordered, code, or native syntax was changed: %q", got)
	}
	if !strings.Contains(got, "```go\n\n  url := \"x\"\n```") {
		t.Fatalf("fenced code whitespace was not preserved: %q", got)
	}
}

func TestUICardFramesMultilineRows(t *testing.T) {
	got := uiCard("STATUS", "baris satu\nbaris dua")
	want := "*STATUS*\n- baris satu\n- baris dua"
	if got != want {
		t.Fatalf("multiline card = %q, want %q", got, want)
	}
	if strings.Count(got, "*STATUS*") != 1 || strings.Contains(got, "**") {
		t.Fatalf("heading markup = %q", got)
	}
	assertFramedCard(t, "multiline", got)
}

// assertFramedCard checks a bold heading and WhatsApp-native body lines.
func assertFramedCard(t *testing.T, name, out string) {
	t.Helper()
	inCode := false
	lines := strings.Split(out, "\n")
	if len(lines) < 2 || !strings.HasPrefix(lines[0], "*") || !strings.HasSuffix(lines[0], "*") || strings.HasPrefix(lines[0], "- ") {
		t.Fatalf("%s frame header = %q", name, lines[0])
	}
	for _, line := range lines[1:] {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inCode = !inCode
			continue
		}
		if line == "" || inCode || isOrderedListLine(line) {
			continue
		}
		native := strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "> ") || strings.HasPrefix(line, "! ") ||
			strings.HasPrefix(line, "_") || strings.HasPrefix(line, "`") ||
			(strings.HasPrefix(line, "*") && strings.HasSuffix(line, "*") && len(line) > 2) ||
			(strings.HasPrefix(line, "~") && strings.HasSuffix(line, "~") && len(line) > 2)
		if !native {
			t.Fatalf("%s body line %q is not WhatsApp-native", name, line)
		}
	}
}

func TestUIClampAndMask(t *testing.T) {
	if got := clampRunes("deskripsi pendek", 40); got != "deskripsi pendek" {
		t.Fatalf("clamp short = %q", got)
	}
	long := strings.Repeat("a", 50)
	got := clampRunes(long, 40)
	if got != strings.Repeat("a", 37)+"..." {
		t.Fatalf("clamp long = %q", got)
	}
	for in, want := range map[string]string{
		"628123456789":                "6281****89",
		"628123456789@s.whatsapp.net": "6281****89",
		"12345":                       "12345",
		"30168034869324@lid":          "anggota",
		"12345@lid":                   "anggota",
		"abc123@lid":                  "anggota",
	} {
		if got := maskJIDUser(in); got != want {
			t.Errorf("maskJIDUser(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUIJoinAndNote(t *testing.T) {
	if got := uiJoin("a", "", "b"); got != "a\n\nb" {
		t.Fatalf("join = %q", got)
	}
	if got := uiNote("  pilih di bawah  "); got != "_pilih di bawah_" {
		t.Fatalf("note = %q", got)
	}
	if got := uiCommand("!menu"); got != "`!menu`" {
		t.Fatalf("command = %q", got)
	}
}

// TestMenuCardsShareTheTheme keeps .menu's screens on the same frame, proves
// the fallback notice rides every .menu text reply, and enforces the
// code-point contract on the real renderer output.
func TestMenuCardsShareTheTheme(t *testing.T) {
	categories := []dispatch.CatalogEntry{
		{Category: "umum", Commands: []dispatch.CommandInfo{{Name: "menu", Description: "Daftar semua perintah"}}},
		{Category: "group", Commands: []dispatch.CommandInfo{{Name: "kick"}}},
	}
	summary := renderMenuSummary("TestBot", "Teman", "Pengguna", "!", categories)
	if !strings.HasPrefix(summary, "*Menu*\n") {
		t.Fatalf("summary lacks the framed header:\n%s", summary)
	}
	for _, want := range []string{
		"*Menu*\n",
		"TestBot · Pengguna",
		menuCategoryHeading,
		"- Umum · 1 perintah",
		"- Grup · 1 perintah",
		"Pilih kategori untuk melihat perintah yang tersedia.",
		"daftar atau tombol ga muncul? ketik `!allmenu`",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary missing %q:\n%s", want, summary)
		}
	}
	if n := strings.Count(summary, "daftar atau tombol ga muncul?"); n != 1 {
		t.Fatalf("fallback hint appears %d times, want 1:\n%s", n, summary)
	}
	assertThemeCodepoints(t, "summary", summary)

	list := renderFullMenu("!", true, categories)
	if !strings.HasPrefix(list, "*Semua Menu*\n- 2 perintah · 2 kategori\n\n*Umum*\n- `!menu` · Daftar semua perintah\n\n*Grup*\n") {
		t.Fatalf("list card shape changed:\n%s", list)
	}
	if !strings.Contains(list, "`!menu <kategori>`") {
		t.Fatalf("all-menu hint missing:\n%s", list)
	}
	assertFramedCard(t, "list", list)
	assertThemeCodepoints(t, "list", list)
}

// TestConvertedScreensUseThemeGlyphs guards the wide sweep: converted status,
// key-checker, newsletter and downloader captions emit only the allowed frame
// family. Functional passthrough (reaction glyphs, AI source markers, pack
// watermark) is intentionally outside this set.
func TestConvertedScreensUseThemeGlyphs(t *testing.T) {
	var kc keyStatusResponse
	kc.Valid, kc.Enabled, kc.ID = true, true, "primary"
	kc.Requests.Total, kc.Requests.Success, kc.Requests.Failed = 3, 2, 1
	kc.RateLimit.ClientPerMinute, kc.RateLimit.ProfilePerMinute, kc.RateLimit.MaxConcurrent = 120, 10, 64
	assertThemeCodepoints(t, "keychecker", renderKeyStatus(kc, "k"))
	assertThemeCodepoints(t, "newsletter", renderNewsletterInfo(NewsletterInfo{Name: "Kanal", Subscribers: 3}))
	assertThemeCodepoints(t, "download", buildDownloadCaption(download.MediaMetadata{Title: "Judul", ViewCount: 12}, download.PlatformTikTok, 2048, "video.mp4"))
}

// TestNormalizedMessagesUseWhatsAppFormatting pins the native markers the
// normalized user-facing templates rely on: bold headings/labels, bullets,
// inline commands, italic notes, blockquotes and numbered steps.
func TestNormalizedMessagesUseWhatsAppFormatting(t *testing.T) {
	card := uiCard("hasil",
		uiFact("nama", "Ana"),
		uiItem("pakai "+uiCommand(".menu")),
		uiQuote("contoh: `.menu`"),
		uiNote("coba lagi bentar ya"),
		uiBold("objek 1"))
	for _, want := range []string{
		"*hasil*", "- *Nama*: Ana", "- pakai `.menu`", "> contoh: `.menu`", "_coba lagi bentar ya_", "*objek 1*",
	} {
		if !strings.Contains(card, want) {
			t.Fatalf("card %q missing %q", card, want)
		}
	}
	if got := uiSteps("satu", "", "dua"); got != "1. satu\n2. dua" {
		t.Fatalf("steps = %q, want WhatsApp numbering", got)
	}
}

// TestPersonaFailureNotesAvoidTechnicalLeaks keeps the shared failure notes in
// the Rhin voice without HTTP codes, provider/source labels or hidden-detail
// wording.
func TestPersonaFailureNotesAvoidTechnicalLeaks(t *testing.T) {
	for _, note := range []string{
		personaOutageNote, personaBusyNote, personaUnsupportedNote,
		personaBadInputNote, personaNotFoundNote, personaNoDataNote, personaUploadNote,
		offlineTranscribeFailure,
	} {
		lower := strings.ToLower(note)
		for _, banned := range []string{"http", "provider", "rhinapi", "yt-dlp", "gallery-dl", "detail disembunyikan"} {
			if strings.Contains(lower, banned) {
				t.Errorf("persona note %q leaks %q", note, banned)
			}
		}
	}
}
