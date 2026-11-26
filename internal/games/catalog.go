// Package games ports the v1 mini-game catalog (rhinzero
// services/games/gameCatalog.js + helpers/Events/games.js) onto the Go bot:
// six single-player HTML games shipped as embedded assets and sent as
// rich-HTML chat bubbles. No server, no scores, no new game code - the
// assets are byte-exact copies of the v1 template literals (MIT).
package games

import (
	_ "embed"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Catalog entry mirrors v1 gameCatalog.js GAMES exactly (titles, notes,
// aliases) - the game name is what users type, local is the embedded file.
type Entry struct {
	Name        string
	Title       string
	Local       string
	Multiplayer bool
	Note        string
}

// Games is the v1 catalog in v1 order.
var Games = []Entry{
	{Name: "tetris", Title: "Tetris", Local: "tetris", Note: "klasik 10x20, swipe + d-pad"},
	{Name: "2048", Title: "2048", Local: "g2048", Note: "gabung ubin sampai 2048"},
	{Name: "ular", Title: "Ular", Local: "snake", Note: "snake klasik"},
	{Name: "tictactoe", Title: "Tic Tac Toe", Local: "tictactoe", Note: "vs AI minimax / 2P lokal"},
	{Name: "catur", Title: "Catur", Local: "chess", Note: "vs AI negamax / pass-and-play"},
	{Name: "mario", Title: "Mario Run", Local: "mario", Note: "retro platformer, tap to jump"},
}

// aliases is v1 resolveGame's alias table (exact).
var aliases = map[string]string{
	"ttt":        "tictactoe",
	"tictac":     "tictactoe",
	"snake":      "ular",
	"chess":      "catur",
	"run":        "mario",
	"platformer": "mario",
}

// byName indexes Games by canonical name.
var byName = func() map[string]Entry {
	m := make(map[string]Entry, len(Games))
	for _, g := range Games {
		m[g.Name] = g
	}
	return m
}()

// Resolve maps a user-typed game name (canonical or alias, v1 resolveGame:
// trim + lowercase) to its catalog entry; ok=false for unknown names.
func Resolve(name string) (Entry, bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	if e, ok := byName[key]; ok {
		return e, true
	}
	if canonical, ok := aliases[key]; ok {
		return byName[canonical], true
	}
	return Entry{}, false
}

//go:embed html/tetris.html
var tetrisHTML string

//go:embed html/g2048.html
var g2048HTML string

//go:embed html/snake.html
var snakeHTML string

//go:embed html/tictactoe.html
var tictactoeHTML string

//go:embed html/chess.html
var chessHTML string

//go:embed html/mario.html
var marioHTML string

// htmlByLocal maps the catalog's Local file stem to its embedded asset.
var htmlByLocal = map[string]string{
	"tetris":    tetrisHTML,
	"g2048":     g2048HTML,
	"snake":     snakeHTML,
	"tictactoe": tictactoeHTML,
	"chess":     chessHTML,
	"mario":     marioHTML,
}

// HTML returns the embedded game document. Compile-time invariant: every
// catalog entry has a valid, non-empty, UTF-8 asset (guarded by tests).
func HTML(e Entry) (string, error) {
	raw, ok := htmlByLocal[e.Local]
	if !ok {
		return "", fmt.Errorf("games: entry %q has no embedded asset %q", e.Name, e.Local)
	}
	if !utf8.ValidString(raw) {
		return "", fmt.Errorf("games: asset %q is not valid UTF-8", e.Local)
	}
	return raw, nil
}
