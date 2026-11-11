// pack_cmds.go — the `.pack` sticker-pack command family (v1
// helpers/Events/pack.js): `.pack`/`.pack list` show the packs, `.pack info`
// prints the pool stats, `.pack send <n>` delivers one pack.
//
// Unlike v1's native select-list picker, this ships the minimal truthful text
// list — the interactive picker is a later UI task, and a fake list button that
// does nothing would be worse than text. Pack delivery goes through the
// injectable PackTransport so the live WhatsApp wiring stays in internal/app.
package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
)

// PackTransport delivers one built pack to a chat. The command layer builds
// the pack.Bundle (ZIP + cover/tray + ordered sticker list) and hands it over;
// the live implementation (internal/app) sends the stickers as sequential
// sticker messages because the pinned whatsmeow cannot assemble a native
// StickerPackMessage (see internal/app/pack_transport.go). A native-capable
// transport can be wired later without touching the command layer. The
// transport never owns the bundle: the caller removes it after the call.
type PackTransport interface {
	SendStickerPack(ctx context.Context, chatJID string, b *pack.Bundle) error
}

// PackDeps are the pack command family's collaborators. Store is nil when
// persistence could not be opened at boot (the commands then degrade to a
// hint); Transport is nil in the headless/test harness.
type PackDeps struct {
	Store     *pack.Store
	Transport PackTransport
}

// RegisterPackCommands is the boot-shell entry point: it registers `.pack` (and
// its v1 aliases) against the given sticker cache + transport. RegisterAll does
// not call this itself — the parent wires it after the pack store is opened, so
// the command layer never reaches for process-global state.
func RegisterPackCommands(reg *dispatch.Registry, pd *PackDeps) error {
	return registerPackCommands(reg, pd)
}

func registerPackCommands(reg *dispatch.Registry, pd *PackDeps) error {
	return reg.Register(dispatch.RouteSpec{
		Name: "pack",
		Aliases: []string{
			"spack", "stikerpack", "stickerpack", "packstiker", "packsticker",
			"paketstiker", "paketsticker",
		},
		Category:    "maker",
		Description: "Daftar & kirim sticker pack",
		// Owner-only: the cache is a single archive of stickers generated from
		// every user's maker requests, so exposing .pack to everyone would let
		// any member publish other users' photo-derived stickers into a chat.
		// (v1 left this open on a shared global pool — that leak is not ported.)
		OwnerOnly: true,
		Handler:   packCmd(pd),
	})
}

func packCmd(pd *PackDeps) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if pd == nil || pd.Store == nil {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				"pack belum aktif 🙏")
		}
		sub := ""
		if len(env.Args) > 0 {
			sub = strings.ToLower(strings.TrimSpace(env.Args[0]))
		}
		switch sub {
		case "info":
			return packInfo(ctx, cc, pd)
		case "send", "kirim":
			return packSend(ctx, cc, pd)
		default: // "", "list", "daftar", and unknown sub-commands
			return packList(ctx, cc, pd)
		}
	}
}

// packInfo prints the pool aggregate (v1 pack.js getPackStats shape).
func packInfo(ctx context.Context, cc *dispatch.CommandContext, pd *PackDeps) error {
	env := cc.Envelope
	stats, err := pd.Store.Stats(ctx)
	if err != nil {
		return fmt.Errorf("pack info: %w", err)
	}
	if stats.Total == 0 {
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			"pack masih kosong — bikin sticker dulu pake .s / .smeme / .pinstik")
	}
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, fmt.Sprintf(
		"📦 *%s* by %s\n%d sticker • %d animated • %d pack\nMaksimal %d sticker per pack, dibagi berurutan tanpa duplikat.",
		pack.PackName, stats.Publisher, stats.Total, stats.Animated, stats.PackCount, stats.StickersPerPack))
}

// packList prints the minimal truthful text picker; each line names the
// `.pack send <number>` that delivers it.
func packList(ctx context.Context, cc *dispatch.CommandContext, pd *PackDeps) error {
	env := cc.Envelope
	packs, err := pd.Store.List(ctx)
	if err != nil {
		return fmt.Errorf("pack list: %w", err)
	}
	if len(packs) == 0 {
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			"pack masih kosong — bikin sticker dulu pake .s / .smeme / .pinstik")
	}
	var b strings.Builder
	b.WriteString("╭─⬡〔 ✦ Sticker Pack 〕─⬡\n")
	for _, p := range packs {
		fmt.Fprintf(&b, "│ %d. %s %d — %d sticker (%d animated) → .pack send %d\n",
			p.Number, p.Name, p.Number, p.Total, p.Animated, p.Number)
	}
	b.WriteString("╰─⬡")
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, b.String())
}

// packSend delivers one pack. A missing/invalid number shows the list (v1
// shows the picker); a transport failure refunds via MarkMediaFailed.
func packSend(ctx context.Context, cc *dispatch.CommandContext, pd *PackDeps) error {
	env := cc.Envelope
	if pd.Transport == nil {
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			"pengiriman pack belum siap 🙏")
	}
	packNumber := 0
	if len(env.Args) >= 2 {
		packNumber = atoiOr(env.Args[1:], 0)
	}
	if packNumber < 1 {
		return packList(ctx, cc, pd)
	}
	packs, err := pd.Store.List(ctx)
	if err != nil {
		return fmt.Errorf("pack send: %w", err)
	}
	found := false
	for _, p := range packs {
		if p.Number == packNumber {
			found = true
			break
		}
	}
	if !found {
		cc.MarkMediaFailed()
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			fmt.Sprintf("pack %d ga ada. pilih dari .pack send", packNumber))
	}

	_ = cc.Reply.React(ctx, env.ChatJID, env.MessageID, "⏳")
	bundle, err := pd.Store.BuildBundle(ctx, packNumber)
	if err != nil {
		cc.MarkMediaFailed()
		_ = cc.Reply.React(ctx, env.ChatJID, env.MessageID, "❌")
		if errors.Is(err, pack.ErrPackNotFound) || errors.Is(err, pack.ErrPackEmpty) {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				fmt.Sprintf("gagal nyusun pack %d", packNumber))
		}
		return fmt.Errorf("pack send: %w", err)
	}
	defer bundle.Remove()

	if err := pd.Transport.SendStickerPack(ctx, env.ChatJID, bundle); err != nil {
		cc.MarkMediaFailed()
		_ = cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			"gagal ngirim pack, coba lagi nanti ya 🙏")
		return fmt.Errorf("pack send: %w", err)
	}
	_ = cc.Reply.React(ctx, env.ChatJID, env.MessageID, "✅")
	return nil
}
