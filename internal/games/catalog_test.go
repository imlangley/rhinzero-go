package games

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestResolveExactCatalog(t *testing.T) {
	// v1 catalog order + titles + aliases, exact.
	wantOrder := []struct{ name, title, note string }{
		{"tetris", "Tetris", "klasik 10x20, swipe + d-pad"},
		{"2048", "2048", "gabung ubin sampai 2048"},
		{"ular", "Ular", "snake klasik"},
		{"tictactoe", "Tic Tac Toe", "vs AI minimax / 2P lokal"},
		{"catur", "Catur", "vs AI negamax / pass-and-play"},
		{"mario", "Mario Run", "retro platformer, tap to jump"},
	}
	if len(Games) != len(wantOrder) {
		t.Fatalf("catalog size = %d, want %d", len(Games), len(wantOrder))
	}
	for i, w := range wantOrder {
		g := Games[i]
		if g.Name != w.name || g.Title != w.title || g.Note != w.note {
			t.Fatalf("Games[%d] = %+v, want name=%q title=%q note=%q", i, g, w.name, w.title, w.note)
		}
	}
}

func TestResolveAliases(t *testing.T) {
	for alias, canonical := range map[string]string{
		"ttt": "tictactoe", "tictac": "tictactoe", "snake": "ular",
		"chess": "catur", "run": "mario", "platformer": "mario",
	} {
		e, ok := Resolve(alias)
		if !ok || e.Name != canonical {
			t.Fatalf("Resolve(%q) = %+v ok=%v, want %q", alias, e, ok, canonical)
		}
	}
}

func TestResolveCanonicalAndNormalization(t *testing.T) {
	for _, name := range []string{"Tetris", "  2048  ", "CATUR"} {
		e, ok := Resolve(name)
		if !ok {
			t.Fatalf("Resolve(%q) not found", name)
		}
		if e.Name != strings.ToLower(strings.TrimSpace(name)) {
			t.Fatalf("Resolve(%q) = %q", name, e.Name)
		}
	}
}

func TestResolveInvalidNames(t *testing.T) {
	for _, name := range []string{"", "   ", "pong", "drop table", "2049", "tictactoe2"} {
		if e, ok := Resolve(name); ok {
			t.Fatalf("Resolve(%q) = %+v, want not found", name, e)
		}
	}
}

func TestHTMLAssets(t *testing.T) {
	for _, g := range Games {
		raw, err := HTML(g)
		if err != nil {
			t.Fatalf("HTML(%s): %v", g.Name, err)
		}
		if len(raw) == 0 {
			t.Fatalf("asset %s is empty", g.Name)
		}
		if !utf8.ValidString(raw) {
			t.Fatalf("asset %s is not valid UTF-8", g.Name)
		}
		if !strings.HasPrefix(raw, "<!DOCTYPE html>") {
			t.Fatalf("asset %s does not start with doctype", g.Name)
		}
		if !strings.HasSuffix(raw, "</html>") {
			t.Fatalf("asset %s does not end with </html>", g.Name)
		}
		if len(raw) > 900_000 {
			t.Fatalf("asset %s exceeds the 900k rich-html cap", g.Name)
		}
	}
}

func TestHTMLEmptyAssetRejected(t *testing.T) {
	if _, err := HTML(Entry{Name: "pong"}); err == nil {
		t.Fatal("entry without an embedded asset must error")
	}
}

func TestHTMLNoExternalFetches(t *testing.T) {
	// Games must be fully offline: no network fetches, no remote scripts,
	// no external uploads (v1 assets ship everything inline).
	for _, g := range Games {
		raw, err := HTML(g)
		if err != nil {
			t.Fatalf("HTML(%s): %v", g.Name, err)
		}
		for _, banned := range []string{"fetch(", "XMLHttpRequest", "http://", "https://", "src=\"http", "WebSocket"} {
			if strings.Contains(raw, banned) {
				t.Errorf("asset %s contains banned external-usage token %q", g.Name, banned)
			}
		}
	}
}
