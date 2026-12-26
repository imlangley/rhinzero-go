// badword_cmds.go — v1's OWNER global badword command (helpers/Events/owner.js:
// 1273-1311) and the route opt-in for its dispatcher guard
// (helpers/eventHub/dispatcher.js:168-183). Ported with regression tests.
//
// `badword add|a,b` / `badword delete|a` (alias d/del) / `badword list`.
// Words also come from the quoted message when no `|input` was typed; words
// shorter than 2 characters are dropped and the list is deduped, matching v1.
package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// badwordGuardRoutes maps v1's `badword: true` events to Go canonical route
// names. v1 sources: helpers/Events/search.js:399,500,573,865,934,1023,1092,
// 1143,1211,1282 and helpers/Events/downloader.js:923,1245. The v1 youtube
// event at downloader.js:923 bundles ytmp3/ytm4a/play/ytmp4/playvn; in this
// build those are four routes (ytmp4, ytmp3, ytm4a, playvn) and `play` is
// ytm4a's alias, so flagging ytm4a covers it.
var badwordGuardRoutes = []string{
	"pin", "gis", "pinvid", "safebooru", "danbooru", "waifu", "neko",
	"openimg", "pixiv", "yande", "konachan", "bing", "wikimedia", "wallpaper",
	"ytmp4", "ytmp3", "ytm4a", "playvn", "ytdl",
}

// RegisterModerationCommands registers the ported blacklist and global badword
// families and opts the free-text routes into the badword guard. It is called
// from the runtime boot path (the same place that registers owner/search/pack)
// BEFORE Freeze — never from the command files another lane restyles.
// isOwnerJID guards the blacklist owner exclusion; pass nil and owners are not
// excluded (fail safe: an owner mention would be refused rather than added).
func RegisterModerationCommands(reg *dispatch.Registry, deps *Deps, isOwnerJID OwnerVerifier) error {
	specs := []dispatch.RouteSpec{
		{Name: "blacklist", Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true,
			Description: "Hapus otomatis pesan anggota tertentu",
			Handler:     deps.blacklistCmd(isOwnerJID, false)},
		{Name: "unblacklist", Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true,
			Description: "Keluarkan anggota dari daftar hitam",
			Handler:     deps.blacklistCmd(isOwnerJID, true)},
		{Name: "badword", Category: "owner", OwnerOnly: true,
			Description: "Kelola daftar kata terlarang",
			Handler:     deps.badwordCmd()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return reg.MarkBadword(badwordGuardRoutes...)
}

func (d *Deps) badwordCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		if d.DB == nil {
			return &dispatch.UsageError{Message: "pengaturan" + NotReady}
		}
		// v1: `let [act, input] = cht.q.split("|")`. The action is case-sensitive
		// in v1; keep it verbatim but trimmed.
		act, rest, _ := strings.Cut(env.RawArgs, "|")
		act = strings.TrimSpace(act)
		src := rest
		if strings.TrimSpace(src) == "" && env.Quoted != nil {
			src = env.Quoted.Text // v1 falls back to the quoted text
		}
		words := parseBadwordList(src)

		switch act {
		case "add":
			if len(words) == 0 {
				return &dispatch.UsageError{Message: "pakenya " + uiCommand(prefix+"badword add|kata1,kata2") + " ya."}
			}
			added, err := d.DB.AddBadwords(ctx, words)
			if err != nil {
				if errors.Is(err, store.ErrBadwordFull) {
					return &dispatch.UsageError{Message: fmt.Sprintf("list badword udah penuh (maks %d kata).", store.MaxBadwords)}
				}
				return fmt.Errorf("badword add: %w", err)
			}
			text := "*ga ada* kata baru yang ditambahkan, udah ada di list."
			if len(added) > 0 {
				text = "*udah gua tambahin* ke list badword: " + strings.Join(added, ", ")
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, text)
		case "delete", "d", "del":
			if len(words) == 0 {
				return &dispatch.UsageError{Message: "pakenya " + uiCommand(prefix+"badword delete|kata") + " ya."}
			}
			removed, err := d.DB.DeleteBadwords(ctx, words)
			if err != nil {
				return fmt.Errorf("badword delete: %w", err)
			}
			text := "ga ada kata yang dihapus nih, emang belum ada di list."
			if removed > 0 {
				text = fmt.Sprintf("*udah gua hapus* %d kata dari list badword.", removed)
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, text)
		case "list":
			all, err := d.DB.ListBadwords(ctx)
			if err != nil {
				return fmt.Errorf("badword list: %w", err)
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, renderBadwordList(all))
		default:
			return &dispatch.UsageError{Message: commandUsage("Kelola daftar kata terlarang.", prefix+"badword add|<kata1>,<kata2>", prefix+"badword delete|<kata>", prefix+"badword list")}
		}
	}
}

// parseBadwordList splits on commas, validates each word against the store's
// contract (>=2 runes, <=64), and dedupes exactly (case-sensitive, v1's Set).
func parseBadwordList(src string) []string {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(src, ",") {
		if w, ok := store.NormalizeBadword(part); ok && !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}

// renderBadwordList frames the list (multi-line screen style).
func renderBadwordList(words []string) string {
	if len(words) == 0 {
		return uiCard("Filter Kata", "Belum ada kata dalam daftar.")
	}
	return uiCard("Kata yang Difilter", words...)
}
