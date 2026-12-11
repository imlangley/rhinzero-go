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
// aliases) - the game name is what users type, HTML is the embedded document.
type Entry struct {
	Name  string
	Title string
	HTML  string
	Note  string
}

// Games is the v1 catalog in v1 order.
var Games = []Entry{
	{Name: "tetris", Title: "Tetris", HTML: tetrisHTML, Note: "klasik 10x20, swipe + d-pad"},
	{Name: "2048", Title: "2048", HTML: g2048HTML, Note: "gabung ubin sampai 2048"},
	{Name: "ular", Title: "Ular", HTML: snakeHTML, Note: "snake klasik"},
	{Name: "tictactoe", Title: "Tic Tac Toe", HTML: tictactoeHTML, Note: "vs AI minimax / 2P lokal"},
	{Name: "catur", Title: "Catur", HTML: chessHTML, Note: "vs AI negamax / pass-and-play"},
	{Name: "mario", Title: "Mario Run", HTML: marioHTML, Note: "retro platformer, tap to jump"},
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

// trustedHTML is the validated-body cache for the compiled assets. It is
// built once from the immutable embed strings; HTML may use it only when an
// entry's name AND body both match, so caller-built entries still validate.
var trustedHTML = func() map[string]string {
	m := make(map[string]string, len(Games))
	for _, g := range Games {
		if g.HTML != "" && utf8.ValidString(g.HTML) {
			m[g.Name] = g.HTML
		}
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

// HTML returns the embedded game document. The six compiled assets are
// validated once at init and returned by exact name+body match; any other
// entry keeps the original full validation.
func HTML(e Entry) (string, error) {
	if trusted, ok := trustedHTML[e.Name]; ok && trusted == e.HTML {
		return trusted, nil
	}
	if e.HTML == "" {
		return "", fmt.Errorf("games: entry %q has no embedded asset", e.Name)
	}
	if !utf8.ValidString(e.HTML) {
		return "", fmt.Errorf("games: asset %q is not valid UTF-8", e.Name)
	}
	return e.HTML, nil
}
