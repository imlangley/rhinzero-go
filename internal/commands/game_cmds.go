// game_cmds.go - mini-game command family (.game/.games), the Go port of v1
// helpers/Events/games.js + services/games/gameCatalog.js. Sends the embedded
// game HTML as a rich-HTML bubble via the interactive richhtml builder; the
// text fallback always carries the real help (never an ACK claiming a render).
package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/games"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// RichHTMLSender sends one pre-built rich-HTML bubble message (the
// bot-forwarded GenAI HTML primitive envelope). nil -> .game degrades to the
// text fallback. The parent session wires a concrete adapter here (it can be
// the same seam as InteractiveSender when the adapter can send raw protos).
type RichHTMLSender interface {
	SendRichHTML(ctx context.Context, chatJID string, msg *waE2E.Message) error
}

// gameHelp renders v1 buildHelp: one line per catalog entry.
var gameLabels = map[string]choiceLabel{
	"tetris":    {"Tetris", "Susun balok sampai barisnya penuh"},
	"2048":      {"2048", "Gabungkan angka sampai 2048"},
	"ular":      {"Ular", "Makan dan jangan menabrak"},
	"tictactoe": {"Tic Tac Toe", "Lawan bot atau berdua"},
	"catur":     {"Catur", "Catur lawan bot atau berdua"},
	"mario":     {"Mario Run", "Lompati rintangan sejauh mungkin"},
}

func gameHelp(prefix string) string {
	rows := make([]string, 0, len(games.Games))
	for _, g := range games.Games {
		rows = append(rows, uiFact(g.Title, uiCommand(prefix+"game "+g.Name)))
	}
	return uiCard("Pilihan Game", rows...)
}

func registerGameCommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		{Name: "game", Aliases: []string{"games"}, Category: "game",
			Description: "Main game langsung di chat", Handler: deps.gameCmd()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

func (dp *Deps) gameCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		arg := ""
		if len(cc.Envelope.Args) > 0 {
			arg = strings.ToLower(strings.TrimSpace(cc.Envelope.Args[0]))
		}
		// No arg, "list" or "menu" -> help text (v1 parity).
		if arg == "" || arg == "list" || arg == "menu" {
			if dp.RhinAPIPicker == nil || dp.InteractiveSender == nil {
				return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, gameHelp(prefix))
			}
			tokens := make([]string, 0, len(games.Games))
			for _, g := range games.Games {
				tokens = append(tokens, g.Name)
			}
			return dp.RhinAPIPicker.Offer(ctx, cc, "Game", "Pilih game untuk mulai main.", labelledChoices(gameLabels, "game", tokens))
		}
		entry, ok := games.Resolve(arg)
		if !ok {
			// v1 slices the unknown name before echoing it; by runes so a
			// multi-byte name never splits mid-character.
			shown := arg
			if r := []rune(shown); len(r) > 30 {
				shown = string(r[:30])
			}
			return &dispatch.UsageError{Message: fmt.Sprintf("gua ga kenal game %q nih. ketik %s buat lihat daftarnya.",
				shown, uiCommand(prefix+"game"))}
		}
		if dp.GameRenderer == nil {
			// No rich-HTML adapter wired: nothing was delivered, so this is the
			// shared usage outcome (full refund, one help message). Returning nil
			// here would commit the lease for a game that was never sent.
			return &dispatch.UsageError{Message: gameHelp(prefix)}
		}
		sender := dp.GameRenderer
		html, err := games.HTML(entry)
		if err != nil {
			return fmt.Errorf("game %s: %w", entry.Name, err)
		}
		msg, err := interactive.BuildRichHTML(html, entry.Title, entry.Title)
		if err != nil {
			return fmt.Errorf("game %s: %w", entry.Name, err)
		}
		return sender.SendRichHTML(ctx, cc.Envelope.ChatJID, msg)
	}
}
