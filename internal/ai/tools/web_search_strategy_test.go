package tools

import (
	"reflect"
	"testing"
	"time"
)

// TestSearchQueryFidelity locks the hoisted (package-level) query-shaping
// patterns to their original behavior: each case exercises one of the compiled
// expressions, so a mistyped pattern fails here instead of silently degrading
// search queries.
func TestSearchQueryFidelity(t *testing.T) {
	if got := normalizeSearchEntities("piala dunia argentina vs spanyol"); got != "World Cup Argentina vs Spain" {
		t.Errorf("entity table = %q", got)
	}
	if got := normalizeQuotedQuery(`"""one"" two`); got != `"one" two` {
		t.Errorf("quote normalization = %q", got)
	}
	if got := extractPersonNameCore(`"Budi Santoso" profil`); got != "Budi Santoso" {
		t.Errorf("quoted name = %q", got)
	}
	if got := extractPersonNameCore("siapa Budi Santoso"); got != "Budi Santoso" {
		t.Errorf("bare name = %q", got)
	}
	if got := stripSearchFillers("cek harga emas @6281234567890 dong"); got != "harga emas" {
		t.Errorf("filler/mention strip = %q", got)
	}
	// Pre-existing Go normalization strips the "ini" stop word after the
	// hari-ini spacing pass; V1 protects "hari ini" and keeps it. Preserved
	// here as-is, not a V1 claim.
	if got := stripSearchFillers("berita hari ini"); got != "berita hari" {
		t.Errorf("hari-ini + stop word strip = %q", got)
	}
	if got := normalizeSearchCountry("united-states", "web"); got != "united states" {
		t.Errorf("country separator = %q", got)
	}
	if got := normalizeSearchCountry("ID", "web"); got != "indonesia" {
		t.Errorf("country alias = %q", got)
	}
	if got := normalizeSearchCountry("indonesia", "news"); got != "" {
		t.Errorf("news country must stay empty, got %q", got)
	}
}

// TestSearchVariantDateHints pins the year/yesterday/today variants built by the
// hoisted static patterns, using a fixed clock.
func TestSearchVariantDateHints(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	got := buildSearchQueryVariants("berita kemarin", now)
	want := []string{"berita kemarin", "berita kemarin 2026", "berita kemarin 2026-12-06"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("yesterday variants = %#v, want %#v", got, want)
	}
	got = buildSearchQueryVariants("berita hari ini", now)
	want = []string{"berita hari", "berita hari 2026", "berita hari 2026-12-07"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("today variants = %#v, want %#v", got, want)
	}
}
