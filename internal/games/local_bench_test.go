// local_bench_test.go — local games catalog benchmarks. Resolve and HTML are
// pure/embedded work: no server, network, device render, or operator asset.
package games

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func BenchmarkLocalGamesResolve(b *testing.B) {
	cases := []struct{ input, canonical string }{
		{"tetris", "tetris"},
		{"  2048  ", "2048"},
		{"ular", "ular"},
		{"ttt", "tictactoe"},
		{"snake", "ular"},
		{"chess", "catur"},
		{"run", "mario"},
		{"platformer", "mario"},
		{"CATUR", "catur"},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, tc := range cases {
			e, ok := Resolve(tc.input)
			if !ok || e.Name != tc.canonical {
				b.Fatalf("Resolve(%q) = %+v,%v", tc.input, e, ok)
			}
		}
		if _, ok := Resolve("not-a-game"); ok {
			b.Fatal("unknown name resolved")
		}
	}
}

func BenchmarkLocalGamesHTMLAll(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, g := range Games {
			raw, err := HTML(g)
			if err != nil {
				b.Fatalf("HTML(%s): %v", g.Name, err)
			}
			if raw == "" || !utf8.ValidString(raw) || !strings.HasPrefix(raw, "<!DOCTYPE html>") ||
				!strings.HasSuffix(raw, "</html>") {
				b.Fatalf("asset %s is invalid", g.Local)
			}
		}
	}
}
