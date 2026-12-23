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
// Every pack in the chat is in ONE scrollable native list (no pages or
// navigation rows; the chat scope is bounded by pack.ActiveEntryCap). Pack
// delivery goes through the injectable PackTransport; the same live object also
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
// packNotReady is the operator-facing empty-state copy when the pack store is
// not wired. It carries no user-fixable step, so it stays a bare status.
const packNotReady = "pack belum aktif, coba lagi nanti"

// packEmptyHint tells the user how to seed the chat's pool. The hint is a
// function so the command prefix matches the invoking one, not a hardcoded dot.
func packEmptyHint(prefix string) string {
	return "paket stiker masih kosong. buat stiker dulu dengan " + uiCommand(prefix+"s") + ", " + uiCommand(prefix+"smeme") + ", atau " + uiCommand(prefix+"pinstik") + " ya."
}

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
		Description: "Lihat dan kirim paket stiker",
		Handler:     packCmd(pd),
	}); err != nil {
		return err
	}
	// The pack identity is bot-wide, so only the owner may change it.
	return reg.Register(dispatch.RouteSpec{
		Name:        "packmeta",
		Aliases:     []string{"setpack", "packidentity"},
		Category:    "owner",
		Description: "Atur nama dan pembuat paket stiker",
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
			// Old `.pack list <n>` page args are ignored: one full list.
			return packList(ctx, cc, pd)
		default: // "", unknown sub-commands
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
				"identitas paket udah gua kembalikan ke pengaturan awal.")
		default:
			meta, err := pd.Store.Meta(ctx)
			if err != nil {
				return fmt.Errorf("pack meta: %w", err)
			}
			prefix := menuPrefix(env.Prefix)
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, uiCard(
				"Identitas Paket Stiker",
				uiFact("Nama", meta.Name),
				uiFact("Pembuat", meta.Publisher),
				uiItem(uiCommand(prefix+"packmeta name <teks>")),
				uiItem(uiCommand(prefix+"packmeta publisher <teks>")),
				uiItem(uiCommand(prefix+"packmeta reset")),
			))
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
	prefix := menuPrefix(env.Prefix)
	if val == "" || len(val) > pack.MaxPackMetaLen {
		return &dispatch.UsageError{Message: fmt.Sprintf("pakai: %spackmeta %s <teks> (maks %d karakter)", prefix, field, pack.MaxPackMetaLen)}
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
		uiCard("Info Paket Stiker", uiFact(map[string]string{"name": "Nama", "publisher": "Pembuat"}[field], val)))
}

// packInfo prints the chat's pool aggregate (v1 pack.js getPackStats shape).
func packInfo(ctx context.Context, cc *dispatch.CommandContext, pd *PackDeps) error {
	stats, err := pd.Store.Stats(ctx, cc.Envelope.ChatJID)
	if err != nil {
		return fmt.Errorf("pack info: %w", err)
	}
	if stats.Total == 0 {
		return &dispatch.UsageError{Message: packEmptyHint(menuPrefix(cc.Envelope.Prefix))}
	}
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, uiJoin(
		uiCard("Paket Stiker",
			uiFact("Nama", stats.Name),
			uiFact("Pembuat", stats.Publisher),
			uiFact("Tersimpan", fmt.Sprintf("%d stiker · %d animasi · %d paket", stats.Total, stats.Animated, stats.PackCount)),
		),
		uiNote(fmt.Sprintf("Maksimal %d stiker per paket. Daftar hanya menampilkan paket yang siap dikirim.", stats.StickersPerPack)),
	))
}

// packList shows the chat's packs as the native single-select picker. The text
// card is the same single reply only when interactive delivery is unavailable
// or construction failed BEFORE any send. Any send error keeps its cause and
// is returned without a second delivery. Packs are re-read for the invoking chat, so
// a stale/foreign tap can never fetch another chat's pack.
func packList(ctx context.Context, cc *dispatch.CommandContext, pd *PackDeps) error {
	env := cc.Envelope
	packs, skipped, err := pd.Store.Sendable(ctx, env.ChatJID)
	if err != nil {
		return fmt.Errorf("pack list: %w", err)
	}
	if len(packs) == 0 && skipped > 0 {
		return &dispatch.UsageError{Message: packUnavailable(menuPrefix(env.Prefix))}
	}
	if len(packs) == 0 {
		return &dispatch.UsageError{Message: packEmptyHint(menuPrefix(env.Prefix))}
	}
	if sender, ok := pd.Transport.(packInteractiveSender); ok {
		prefix := menuPrefix(env.Prefix)
		body := packListBody(packs, prefix)
		if skipped > 0 {
			body += fmt.Sprintf("\n_%d paket belum bisa dikirim karena ada stiker yang tidak sesuai._", skipped)
		}
		if msg := buildPackPicker(prefix, packs, body); msg != nil {
			cc.MarkNoRetry()
			sendErr := sender.SendInteractive(ctx, env.ChatJID, msg)
			if sendErr == nil {
				cc.MarkEffect()
				return nil
			}
			return fmt.Errorf("pack list interactive: %w", sendErr)
		}
	}
	text := renderPackList(packs, menuPrefix(env.Prefix))
	if skipped > 0 {
		text += fmt.Sprintf("\n_%d paket belum bisa dikirim._", skipped)
	}
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, text)
}

func packUnavailable(prefix string) string {
	return "ada stiker yang belum bisa gua kirim dalam paket ini. buka " + uiCommand(prefix+"pack") + " untuk memilih paket lain atau tambahkan stiker baru dengan " + uiCommand(prefix+"s") + "."
}

// packInteractiveSender is forwarded by the live NewPackTransport wrapper.
type packInteractiveSender interface {
	SendInteractive(ctx context.Context, chatJID string, msg *waE2E.Message) error
}

// packListBody is the picker's single body: pool count/status and instruction.
func packListBody(packs []pack.PackInfo, prefix string) string {
	total, animated := 0, 0
	for _, p := range packs {
		total += p.Total
		animated += p.Animated
	}
	lines := []string{
		fmt.Sprintf("%d paket · %d stiker · %d animasi", len(packs), total, animated),
		"Pilih paket untuk dikirim ke chat ini atau ketik " + uiCommand(prefix+"pack send <nomor>") + ".",
	}
	return strings.Join(lines, "\n")
}

// buildPackPicker renders ALL chat packs in one native list. Row ids stay well
// inside WhatsApp's limits: the id is prefix + a registered `.pack send <n>`
// command and never a JID. Counts belong to the row, not the heading.
func buildPackPicker(prefix string, packs []pack.PackInfo, body string) *waE2E.Message {
	sections := make([]interactive.ListSection, 0, len(packs))
	facts := make([]string, len(packs))
	for i, p := range packs {
		facts[i] = packContents(p)
	}
	headings, leftovers := listFactHeadings("Paket", facts)
	for i, p := range packs {
		title, full := listRowTitleDescription(p.Name)
		sections = append(sections, interactive.ListSection{Title: headings[i], HighlightLabel: fmt.Sprintf("✦ %d Stiker", p.Total), Rows: []interactive.ListRow{{
			Title: title, Description: listDescription(full, leftovers[i]),
			RowID: fmt.Sprintf("%spack send %d", prefix, p.Number),
		}}})
	}
	msg, err := interactive.BuildListMessage("Paket Stiker", body, "Pilih Paket", "", sections, "Paket Stiker")
	if err != nil {
		slog.Warn("pack_list_build_failed", "err", err.Error())
		return nil
	}
	return msg
}

// packContents says what kind of stickers a pack holds; the total is its badge.
func packContents(p pack.PackInfo) string {
	switch {
	case p.Animated == 0:
		return "Semua stiker diam"
	case p.Animated >= p.Total:
		return "Semua stiker animasi"
	default:
		return fmt.Sprintf("%d animasi dan %d diam", p.Animated, p.Total-p.Animated)
	}
}

// renderPackList builds the text picker body from the chat's packs.
func renderPackList(packs []pack.PackInfo, prefix string) string {
	rows := make([]string, 0, len(packs))
	for _, p := range packs {
		rows = append(rows, uiItem(fmt.Sprintf("%s · %d stiker (%d animasi) · %s",
			p.Name, p.Total, p.Animated, uiCommand(fmt.Sprintf("%spack send %d", prefix, p.Number)))))
	}
	return uiCard("Paket Stiker", rows...)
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
			return &dispatch.UsageError{Message: fmt.Sprintf("pack %d ga ada. ketik %spack list buat lihat pilihan", packNumber, menuPrefix(env.Prefix))}
		}
		cc.MarkMediaFailed()
		return &dispatch.FailureNote{Note: packUnavailable(menuPrefix(env.Prefix)), Err: fmt.Errorf("pack send: %w", err)}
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
	packs, skipped, err := pd.Store.Sendable(ctx, cc.Envelope.ChatJID)
	if err != nil {
		return fmt.Errorf("pack list: %w", err)
	}
	if skipped > 0 {
		return &dispatch.UsageError{Message: packUnavailable(menuPrefix(cc.Envelope.Prefix))}
	}
	if len(packs) == 0 {
		return &dispatch.UsageError{Message: packEmptyHint(menuPrefix(cc.Envelope.Prefix))}
	}
	return &dispatch.UsageError{Message: renderPackList(packs, menuPrefix(cc.Envelope.Prefix))}
}
