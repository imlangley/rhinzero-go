// pack_cmds.go — the `.pack` sticker-pack command family (v1
// helpers/Events/pack.js): `.pack`/`.pack list` show the chat's packs, `.pack
// info` prints the chat's pool stats, `.pack send <n>` delivers one native
// WhatsApp sticker pack.
//
// Privacy: packs are scoped to the invoking chat (pack.Store keys stickers by
// the hashed canonical chat id), so a pack only ever contains stickers this bot
// produced in THIS chat — no global pool, no cross-chat replay. That scoping is
// the privacy mechanism, so the command stays available to chat members as in
// v1 (an owner-only gate would be redundant once the pool is per-chat).
//
// Outcome contract (matches the corrected dispatcher): the handler never sends
// its own hint and then returns nil.
//   - "nothing to do / bad input" (missing/invalid pack number, empty cache,
//     missing transport) returns *dispatch.UsageError so the dispatcher refunds
//     in FULL and sends exactly one hint.
//   - a real failure (build IO error, transport send error) is a plain error
//     with MarkMediaFailed, so the dispatcher refunds per the media ratio and
//     owns the single failure line.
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
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
)

// Sentinel usage hints. The command returns them wrapped in *dispatch.UsageError
// so the dispatcher owns the single send + full refund.
const (
	packEmptyHint = "pack masih kosong — bikin sticker dulu pake .s / .smeme / .pinstik"
	packNotReady  = "pack belum aktif 🙏"
)

// PackTransport delivers one built pack to a chat. The command layer builds the
// pack.Bundle (ZIP + cover/tray + ordered sticker list) and hands it over; the
// live implementation (internal/app) uploads the ZIP and cover with one media
// key and sends one native StickerPackMessage (internal/wa/sticker_pack.go).
// The transport never owns the bundle: the caller removes it after the call.
type PackTransport interface {
	SendStickerPack(ctx context.Context, chatJID string, b *pack.Bundle) error
}

// PackDeps are the pack command family's collaborators. Store is nil when
// persistence could not be opened at boot (commands then report not-ready);
// Transport is nil in the headless/test harness.
type PackDeps struct {
	Store     *pack.Store
	Transport PackTransport
}

// RegisterPackCommands is the boot-shell entry point: it registers `.pack` (and
// its v1 aliases) against the given sticker cache + transport. RegisterAll does
// not call this itself — the parent wires it after the pack store is opened, so
// the command layer never reaches for process-global state.
func RegisterPackCommands(reg *dispatch.Registry, pd *PackDeps) error {
	if err := reg.Register(dispatch.RouteSpec{
		Name: "pack",
		Aliases: []string{
			"spack", "stikerpack", "stickerpack", "packstiker", "packsticker",
			"paketstiker", "paketsticker",
		},
		Category:    "maker",
		Description: "Daftar & kirim sticker pack",
		Handler:     packCmd(pd),
	}); err != nil {
		return err
	}
	// The pack identity is bot-wide, so only the owner may change it.
	return reg.Register(dispatch.RouteSpec{
		Name:        "packmeta",
		Aliases:     []string{"setpack", "packidentity"},
		Category:    "owner",
		Description: "Atur nama/publisher pack (owner)",
		OwnerOnly:   true,
		Handler:     packMetaCmd(pd),
	})
}

func packCmd(pd *PackDeps) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if pd == nil || pd.Store == nil {
			return &dispatch.UsageError{Message: packNotReady}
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

// packMetaCmd is the owner-only global pack-identity control: the minimal CRUD
// seam for a future admin panel (it calls the same pack.Store methods a panel
// route would). Identity is text only, so it leaks no per-chat sticker data.
func packMetaCmd(pd *PackDeps) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if pd == nil || pd.Store == nil {
			return &dispatch.UsageError{Message: packNotReady}
		}
		env := cc.Envelope
		sub := ""
		if len(env.Args) > 0 {
			sub = strings.ToLower(strings.TrimSpace(env.Args[0]))
		}
		switch sub {
		case "name", "nama":
			return packMetaApply(ctx, cc, pd, true)
		case "publisher", "author", "penerbit":
			return packMetaApply(ctx, cc, pd, false)
		case "reset", "hapus":
			if err := pd.Store.ResetMeta(ctx); err != nil {
				return fmt.Errorf("pack meta reset: %w", err)
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				"identitas pack direset ke default")
		default:
			meta, err := pd.Store.Meta(ctx)
			if err != nil {
				return fmt.Errorf("pack meta: %w", err)
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, fmt.Sprintf(
				"📦 pack: *%s* by %s\n.packmeta name <teks> • .packmeta publisher <teks> • .packmeta reset",
				meta.Name, meta.Publisher))
		}
	}
}

// packMetaApply sets one field of the global identity. Bad input (missing or
// too-long text) is a usage outcome; a real store failure keeps its cause.
func packMetaApply(ctx context.Context, cc *dispatch.CommandContext, pd *PackDeps, isName bool) error {
	env := cc.Envelope
	field := "publisher"
	if isName {
		field = "name"
	}
	val := ""
	if len(env.Args) >= 2 {
		val = strings.TrimSpace(strings.Join(env.Args[1:], " "))
	}
	if val == "" || len(val) > pack.MaxPackMetaLen {
		return &dispatch.UsageError{Message: fmt.Sprintf("pakai: .packmeta %s <teks> (maks %d)", field, pack.MaxPackMetaLen)}
	}
	meta, err := pd.Store.Meta(ctx)
	if err != nil {
		return fmt.Errorf("pack meta: %w", err)
	}
	if isName {
		meta.Name = val
	} else {
		meta.Publisher = val
	}
	if err := pd.Store.SetMeta(ctx, meta); err != nil {
		return fmt.Errorf("pack meta set: %w", err)
	}
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
		fmt.Sprintf("✅ pack %s = *%s*", field, val))
}

// packInfo prints the chat's pool aggregate (v1 pack.js getPackStats shape).
func packInfo(ctx context.Context, cc *dispatch.CommandContext, pd *PackDeps) error {
	stats, err := pd.Store.Stats(ctx, cc.Envelope.ChatJID)
	if err != nil {
		return fmt.Errorf("pack info: %w", err)
	}
	if stats.Total == 0 {
		return &dispatch.UsageError{Message: packEmptyHint}
	}
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, fmt.Sprintf(
		"📦 *%s* by %s\n%d sticker • %d animated • %d pack\nMaksimal %d sticker per pack, dibagi berurutan tanpa duplikat.",
		stats.Name, stats.Publisher, stats.Total, stats.Animated, stats.PackCount, stats.StickersPerPack))
}

// packList prints the minimal truthful text picker; each line names the
// `.pack send <number>` that delivers it.
func packList(ctx context.Context, cc *dispatch.CommandContext, pd *PackDeps) error {
	env := cc.Envelope
	packs, err := pd.Store.List(ctx, env.ChatJID)
	if err != nil {
		return fmt.Errorf("pack list: %w", err)
	}
	if len(packs) == 0 {
		return &dispatch.UsageError{Message: packEmptyHint}
	}
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, renderPackList(packs))
}

// renderPackList builds the text picker body from the chat's packs.
func renderPackList(packs []pack.PackInfo) string {
	var b strings.Builder
	b.WriteString("╭─⬡〔 ✦ Sticker Pack 〕─⬡\n")
	for _, p := range packs {
		fmt.Fprintf(&b, "│ %d. %s %d — %d sticker (%d animated) → .pack send %d\n",
			p.Number, p.Name, p.Number, p.Total, p.Animated, p.Number)
	}
	b.WriteString("╰─⬡")
	return b.String()
}

// packSend delivers one of the chat's packs. A missing/invalid number is a
// usage outcome — the rendered list is the single hint and the dispatcher
// refunds in full — never a self-reply followed by a nil return that would both
// burn the cost and duplicate the reply. A build or transport failure is a real
// failure with the media refund.
func packSend(ctx context.Context, cc *dispatch.CommandContext, pd *PackDeps) error {
	env := cc.Envelope
	if pd.Transport == nil {
		return &dispatch.UsageError{Message: packNotReady}
	}
	packNumber := 0
	if len(env.Args) >= 2 {
		packNumber, _ = strconv.Atoi(env.Args[1])
	}
	if packNumber < 1 {
		return packUsageList(ctx, cc, pd)
	}

	bundle, err := pd.Store.BuildBundle(ctx, env.ChatJID, packNumber)
	if err != nil {
		if errors.Is(err, pack.ErrPackNotFound) || errors.Is(err, pack.ErrPackEmpty) {
			return &dispatch.UsageError{Message: fmt.Sprintf("pack %d ga ada. pilih dari .pack send", packNumber)}
		}
		cc.MarkMediaFailed()
		return fmt.Errorf("pack send: %w", err)
	}
	defer bundle.Remove()

	_ = cc.Reply.React(ctx, env.ChatJID, env.MessageID, "⏳")
	if err := pd.Transport.SendStickerPack(ctx, env.ChatJID, bundle); err != nil {
		cc.MarkMediaFailed()
		_ = cc.Reply.React(ctx, env.ChatJID, env.MessageID, "❌")
		return fmt.Errorf("pack send: %w", err)
	}
	_ = cc.Reply.React(ctx, env.ChatJID, env.MessageID, "✅")
	return nil
}

// packUsageList turns "send with no/!valid number" into a single UsageError
// whose message is the list (or the empty hint), so the dispatcher owns the one
// send and the full refund. It never replies itself.
func packUsageList(ctx context.Context, cc *dispatch.CommandContext, pd *PackDeps) error {
	packs, err := pd.Store.List(ctx, cc.Envelope.ChatJID)
	if err != nil {
		return fmt.Errorf("pack list: %w", err)
	}
	if len(packs) == 0 {
		return &dispatch.UsageError{Message: packEmptyHint}
	}
	return &dispatch.UsageError{Message: renderPackList(packs)}
}
