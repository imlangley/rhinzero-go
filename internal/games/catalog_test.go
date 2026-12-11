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

func TestHTMLFastPathExactEmbedded(t *testing.T) {
	// Compiled assets are served byte-exact from the validated cache, both
	// directly and through the Resolve path the game command actually uses.
	for _, g := range Games {
		raw, err := HTML(g)
		if err != nil {
			t.Fatalf("HTML(%q): %v", g.Name, err)
		}
		if raw != g.HTML || raw != trustedHTML[g.Name] {
			t.Fatalf("HTML(%q) changed the embedded body", g.Name)
		}
		resolved, ok := Resolve(g.Name)
		if !ok {
			t.Fatalf("Resolve(%q) failed", g.Name)
		}
		raw, err = HTML(resolved)
		if err != nil || raw != trustedHTML[g.Name] {
			t.Fatalf("HTML(Resolve(%q)) = len %d, %v", g.Name, len(raw), err)
		}
	}
}

func TestHTMLCustomEntriesStillValidated(t *testing.T) {
	// A caller-built Entry must never be served from the trusted cache, even
	// when its Name collides with a compiled one.
	const known = "tetris"
	for _, tc := range []struct {
		label   string
		entry   Entry
		want    string
		wantErr bool
	}{
		{"known name, different valid body", Entry{Name: known, HTML: "<!DOCTYPE html></html>"}, "<!DOCTYPE html></html>", false},
		{"known name, empty body", Entry{Name: known, HTML: ""}, "", true},
		{"known name, bad utf8", Entry{Name: known, HTML: string([]byte{0xff, 0xfe})}, "", true},
		{"unknown name, trusted body", Entry{Name: "pong", HTML: tetrisHTML}, tetrisHTML, false},
		{"unknown name, empty body", Entry{Name: "pong"}, "", true},
		{"unknown name, bad utf8", Entry{Name: "pong", HTML: string([]byte{0xc3, 0x28})}, "", true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			raw, err := HTML(tc.entry)
			if tc.wantErr {
				if err == nil || raw != "" {
					t.Fatalf("HTML(name=%q len=%d) = len %d, %v; want error", tc.entry.Name, len(tc.entry.HTML), len(raw), err)
				}
				return
			}
			if err != nil {
				t.Fatalf("HTML(name=%q): %v", tc.entry.Name, err)
			}
			if raw != tc.want {
				t.Fatalf("HTML(name=%q len=%d) = len %d, want len %d", tc.entry.Name, len(tc.entry.HTML), len(raw), len(tc.want))
			}
		})
	}
}

func TestHTMLGlobalMutationNotCached(t *testing.T) {
	// A mutated local copy must be validated on its own and must not poison
	// the trusted cache for the canonical name. The global Games are untouched.
	local := make([]Entry, len(Games))
	copy(local, Games)
	local[0].HTML = "<!DOCTYPE html><p>mutated</p></html>"
	if raw, err := HTML(local[0]); err != nil || raw != local[0].HTML {
		t.Fatalf("mutated copy: len %d, %v", len(raw), err)
	}
	original, err := HTML(Games[0])
	if err != nil {
		t.Fatalf("HTML(Games[0]): %v", err)
	}
	if original != trustedHTML[Games[0].Name] || original == local[0].HTML {
		t.Fatal("trusted cache was poisoned by a local mutation")
	}
}
