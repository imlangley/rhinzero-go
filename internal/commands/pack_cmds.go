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
// The `.pack`/`.pack list` picker is the v1 native select-list restored
// (helpers/Events/pack.js showPackPicker): rows carry counts and route to the
// guarded `.pack send <n>` command using the INVOKING prefix (v1 hardcoded ".",
// which broke prefix-changing users). Typed commands remain fully supported.
// More packs than one WhatsApp single-select page holds are bounded-paginated
// with real next/previous rows so nothing is silently dropped. Pack delivery
// goes through the injectable PackTransport; the same live object also
// implements SendInteractive, so the picker needs no extra runtime wiring.
package commands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// Sentinel usage hints. The command returns them wrapped in *dispatch.UsageError
// so the dispatcher owns the single send + full refund.
const (
	packEmptyHint = "pack masih kosong - bikin sticker dulu pake .s / .smeme / .pinstik"
	packNotReady  = "pack belum aktif "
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
		case "list", "daftar":
			return packList(ctx, cc, pd, packPageArg(env.Args, 1))
		default: // "", unknown sub-commands
			return packList(ctx, cc, pd, 1)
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
				"pack: *%s* by %s\n.packmeta name <teks>  .packmeta publisher <teks>  .packmeta reset",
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
		fmt.Sprintf(" pack %s = *%s*", field, val))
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
		"*%s* by %s\n%d sticker, %d animated, %d pack\nMaksimal %d sticker per pack, dibagi berurutan tanpa duplikat.",
		stats.Name, stats.Publisher, stats.Total, stats.Animated, stats.PackCount, stats.StickersPerPack))
}

// packList shows the chat's packs as the native single-select picker. The text
// card is the same single reply only when interactive delivery is unavailable
// or construction failed BEFORE any send. Any send error keeps its cause and
// is returned without a second delivery. Packs are re-read for the invoking chat, so
// a stale/foreign tap can never fetch another chat's pack.
func packList(ctx context.Context, cc *dispatch.CommandContext, pd *PackDeps, page int) error {
	env := cc.Envelope
	packs, err := pd.Store.List(ctx, env.ChatJID)
	if err != nil {
		return fmt.Errorf("pack list: %w", err)
	}
	if len(packs) == 0 {
		return &dispatch.UsageError{Message: packEmptyHint}
	}
	page = clampPackPage(page, packPageCount(len(packs)))
	if sender, ok := pd.Transport.(packInteractiveSender); ok {
		prefix := menuPrefix(env.Prefix)
		if msg := buildPackPicker(prefix, packs, packListBody(packs, page, prefix), page); msg != nil {
			cc.MarkNoRetry()
			sendErr := sender.SendInteractive(ctx, env.ChatJID, msg)
			if sendErr == nil {
				cc.MarkEffect()
				return nil
			}
			return fmt.Errorf("pack list interactive: %w", sendErr)
		}
	}
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, renderPackList(packs))
}

// packInteractiveSender is forwarded by the live NewPackTransport wrapper.
type packInteractiveSender interface {
	SendInteractive(ctx context.Context, chatJID string, msg *waE2E.Message) error
}

// packPageSize leaves room inside one WhatsApp single-select page for the
// next/previous navigation rows (10 rows is the client bound).
const packPageSize = 8

func packPageCount(total int) int {
	if total <= 0 {
		return 1
	}
	return (total + packPageSize - 1) / packPageSize
}

func clampPackPage(page, pages int) int {
	if page < 1 {
		return 1
	}
	if page > pages {
		return pages
	}
	return page
}

// packPageArg reads the optional page for `.pack list <n>`.
func packPageArg(args []string, fallback int) int {
	if len(args) >= 2 {
		if n, err := strconv.Atoi(strings.TrimSpace(args[1])); err == nil {
			return n
		}
	}
	return fallback
}

// packListBody is the picker's single body: pool count/status, the instruction,
// and the page position when the list is bounded.
func packListBody(packs []pack.PackInfo, page int, prefix string) string {
	total, animated := 0, 0
	for _, p := range packs {
		total += p.Total
		animated += p.Animated
	}
	lines := []string{
		fmt.Sprintf("%d pack · %d sticker (%d animated)", len(packs), total, animated),
		fmt.Sprintf("Pilih pack buat dikirim ke chat ini, atau ketik %spack send <nomor>.", prefix),
	}
	if pages := packPageCount(len(packs)); pages > 1 {
		lines = append(lines, fmt.Sprintf("Halaman %d/%d", page, pages))
	}
	return strings.Join(lines, "\n")
}

// buildPackPicker renders one bounded page of rows. Row ids stay well inside
// WhatsApp's limits: the id is prefix + a registered `.pack send <n>` /
// `.pack list <n>` command and never a JID. Titles are counted in codepoints;
// the count suffix is reserved first so it is never the part truncated away.
func buildPackPicker(prefix string, packs []pack.PackInfo, body string, page int) *waE2E.Message {
	page = clampPackPage(page, packPageCount(len(packs)))
	start := (page - 1) * packPageSize
	end := min(start+packPageSize, len(packs))
	section := interactive.ListSection{
		Title:          "Pack",
		HighlightLabel: fmt.Sprintf("%d PACK", len(packs)),
		Rows:           make([]interactive.ListRow, 0, end-start),
	}
	for _, p := range packs[start:end] {
		suffix := fmt.Sprintf(" · %dst %da", p.Total, p.Animated)
		section.Rows = append(section.Rows, interactive.ListRow{
			Title: clampRunes(p.Name, max(1, 24-len([]rune(suffix)))) + suffix,
			RowID: fmt.Sprintf("%spack send %d", prefix, p.Number),
		})
	}
	sections := []interactive.ListSection{section}
	nav := interactive.ListSection{Title: "Navigasi"}
	if page > 1 {
		nav.Rows = append(nav.Rows, interactive.ListRow{
			Title: "◀ Halaman sebelumnya",
			RowID: fmt.Sprintf("%spack list %d", prefix, page-1),
		})
	}
	if page < packPageCount(len(packs)) {
		nav.Rows = append(nav.Rows, interactive.ListRow{
			Title: "Halaman berikutnya ▶",
			RowID: fmt.Sprintf("%spack list %d", prefix, page+1),
		})
	}
	if len(nav.Rows) > 0 {
		sections = append(sections, nav)
	}
	msg, err := interactive.BuildListMessage("Sticker Pack", body, "Pilih Pack", "", sections, "Pilih pack")
	if err != nil {
		slog.Warn("pack_list_build_failed", "err", err.Error())
		return nil
	}
	return msg
}

// renderPackList builds the text picker body from the chat's packs.
func renderPackList(packs []pack.PackInfo) string {
	rows := make([]string, 0, len(packs))
	for _, p := range packs {
		rows = append(rows, fmt.Sprintf("- %s · %d sticker (%d animated) · .pack send %d",
			p.Name, p.Total, p.Animated, p.Number))
	}
	return uiCard("STICKER PACK", rows...)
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
	// One-shot native send: an ambiguous transport error must never be replayed.
	cc.MarkNoRetry()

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
