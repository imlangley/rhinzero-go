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
func gameHelp() string {
	var b strings.Builder
	b.WriteString("*game*\n")
	for _, g := range games.Games {
		fmt.Fprintf(&b, "`.game %s` - %s (%s)\n", g.Name, g.Title, g.Note)
	}
	return strings.TrimRight(b.String(), "\n")
}

func registerGameCommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		{Name: "game", Aliases: []string{"games"}, Category: "game",
			Description: "Main game HTML interaktif di chat", Handler: deps.gameCmd()},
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
		arg := ""
		if len(cc.Envelope.Args) > 0 {
			arg = strings.ToLower(strings.TrimSpace(cc.Envelope.Args[0]))
		}
		// No arg, "list" or "menu" -> help text (v1 parity).
		if arg == "" || arg == "list" || arg == "menu" {
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, gameHelp())
		}
		entry, ok := games.Resolve(arg)
		if !ok {
			// v1 slices the unknown name before echoing it; by runes so a
			// multi-byte name never splits mid-character.
			shown := arg
			if r := []rune(shown); len(r) > 30 {
				shown = string(r[:30])
			}
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
				fmt.Sprintf("game tidak dikenal: %q. ketik `.game` untuk daftar.", shown))
		}
		sender := dp.GameRenderer
		if sender == nil {
			// No rich-HTML adapter wired: the honest answer is the catalog
			// help, never a claim that a game was sent.
			// integration note: this path currently returns nil (counted as
			// success). v1 charged Cost 1 for .game; when the dispatcher
			// grows a usage-refund path, this degradation should reuse it
			// instead of committing the lease - do not fake a success here.
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, gameHelp())
		}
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
