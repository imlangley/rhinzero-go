// Package commands wires the foundational user-facing commands (menu,
// about, profile/status card, pricing, affinity, owner .set shell, and
// .d/.del revoke) onto the dispatch Registry. Handlers are closures over a
// shared Deps snapshot; every registration happens once at boot — there is
// no per-invocation re-registration (the v1 hot-reload tax).
package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/buildinfo"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ephemeral"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// EphemeralOnSeconds is the v1 EPHEMERAL_ON_SECONDS on value.
const EphemeralOnSeconds = 86400

// Deps carries every service the builtin + domain commands need. Router is
// assigned by the boot shell right after Registry.Freeze, before the first
// dispatch. Media/group/AI/download fields are optional: commands degrade to
// usage hints when the live WhatsApp adapter (M5 shell) is absent, and every
// NULLABLE surface is an interface so tests fake it 100% offline.
type Deps struct {
	Router  *dispatch.Router
	Credits *credits.Service
	DB      *store.DB // XP point-lookup for .profile/.affinity
	Config  *config.Manager
	// Env carries the typed environment (provider keys: XTERM_API_KEY,
	// TENOR_API_KEY, TERMAI_CDN_KEY) for the utility commands.
	Env *config.Env
	// Tiers is cfg.cfg.affinity_tiers (custom XP ladder override).
	Tiers     map[string]int
	StartedAt time.Time

	// Media sends + download plumbing for sticker/image/voice commands
	// (nil ⇒ media commands answer with a usage hint).
	Media MediaMessenger
	// DownloadMedia resolves one Envelope's attached/quoted media bytes.
	// nil ⇒ same usage-hint degradation.
	DownloadMedia DownloadMediaFunc
	// BotJID is the bot's own canonical user JID (group admin checks).
	BotJID string

	// AI plumbing for the M3 command family (nil ⇒ AI commands answer a
	// "AI belum dikonfigurasi" hint and refund).
	AI         *pel.Engine
	ImageEditP ai.ImageEditProvider

	// GroupActionTransport drives the kick/promote/demote/link/photo calls
	// (nil ⇒ those sub-commands degrade to an "adapter belum siap" hint).
	GroupsTransport GroupActionTransport

	// GroupLister drives the read-only group surfaces (.listgc/.infogc/
	// .tagall/.hidetag/.leave). nil ⇒ same degradation hint.
	GroupLister GroupLister

	// Queue is the yt-dlp download queue, GalleryQueue the gallery-dl one
	// (nil ⇒ downloader commands answer an offline hint and refund).
	Queue        *download.Queue
	GalleryQueue *download.Queue
	// TempDir overrides os.TempDir for download scratch dirs (tests).
	TempDir string

	// EphemeralToggle drives one `.set ephemeral` change out to WhatsApp
	// (account default + group sweep, v1 ephemeralPolicy). nil ⇒ config-only.
	EphemeralToggle ephemeral.ToggleFunc
	// InteractiveSender sends a pre-built interactive proto (list menu).
	// nil ⇒ .menu degrades to the text fallback.
	InteractiveSender InteractiveSender
	// GameRenderer sends a pre-built rich-HTML bubble (game family).
	// nil → .game degrades to the text fallback.
	GameRenderer RichHTMLSender
}

// ── Mockable domain surfaces (v1's mythical "handler without a socket") ─────

// MediaMessenger is the optional media/outbound surface domain commands use.
// ReplyMessenger stays text/react/revoke for guards + builtin commands; media
// commands type-assert the additional interface on Deps.Media so the builtin
// tests never need a stub, and the M5 WhatsApp adapter satisfies both with
// one type.
type MediaMessenger interface {
	// SendSticker sends a WebP sticker, quoting quotedID when non-empty.
	SendSticker(ctx context.Context, chatJID, quotedID string, webp []byte) error
	// SendImage sends an image with an optional caption.
	SendImage(ctx context.Context, chatJID, quotedID, caption string, img []byte) error
	// SendVideo sends a video with an optional caption.
	SendVideo(ctx context.Context, chatJID, quotedID, caption string, video []byte) error
	// SendAudio sends audio; ptt=true sends it as a voice note.
	SendAudio(ctx context.Context, chatJID, quotedID string, audio []byte, ptt bool) error
}

// DownloadMediaFunc resolves one envelope's media bytes (attached message or
// its quoted target) plus the sniffed MIME type.
type DownloadMediaFunc func(ctx context.Context, env ingest.Envelope) (data []byte, mime string, err error)

// InteractiveSender sends one pre-built interactive message (list menu).
// The adapter implementation rides interactive.SendRequestExtraOf's biz/bot
// nodes through SendProto so WhatsApp renders the native-flow payload.
type InteractiveSender interface {
	SendInteractive(ctx context.Context, chatJID string, msg *waE2E.Message) error
}

// errInteractiveRejected reports whether an interactive send failed in a way
// that DEFINITIVELY proves the server did not accept the message, so a text
// fallback cannot double-deliver. whatsmeow returns ErrServerReturnedError
// ("server returned error <code>", send.go:469) only when the server answered
// the send stanza with a non-zero error attr — a real reject (e.g. 479).
//
// Everything else (context deadline, socket close, no ACK) is AMBIGUOUS: the
// message may have been accepted and merely not rendered/acked yet. Sending the
// text menu then would deliver twice, so the menu handler stays silent instead.
// An ACK is not a render confirmation either way.
func errInteractiveRejected(err error) bool {
	return err != nil && errors.Is(err, whatsmeow.ErrServerReturnedError)
}

// GroupActionTransport is the WhatsApp group-mutation surface the admin
// commands drive (v1 client.group.*).
type GroupActionTransport interface {
	// GroupInviteLink returns the group's invite link; reset forces a new one.
	GroupInviteLink(ctx context.Context, groupJID string, reset bool) (string, error)
	// GroupSetOpen opens (locked==false) or closes (locked==true) the group.
	GroupSetOpen(ctx context.Context, groupJID string, locked bool) error
	// GroupParticipants returns the current participant JIDs.
	GroupParticipants(ctx context.Context, groupJID string) ([]string, error)
	// GroupKick / GroupAdd / GroupPromote / GroupDemote mutate membership+ranks.
	GroupKick(ctx context.Context, groupJID, userJID string) error
	GroupAdd(ctx context.Context, groupJID, userJID string) error
	GroupPromote(ctx context.Context, groupJID, userJID string) error
	GroupDemote(ctx context.Context, groupJID, userJID string) error
}

// GroupLister provides the read-only group metadata operations needed by the
// lightweight group commands. Kept separate from GroupActionTransport so
// existing fakes and mutation-only adapters remain valid.
type GroupLister interface {
	ListGroups(ctx context.Context) ([]GroupSummary, error)
	GroupInfo(ctx context.Context, groupJID, viewerJID string) (GroupDetail, error)
	GroupMembers(ctx context.Context, groupJID string) ([]string, error)
	LeaveGroup(ctx context.Context, groupJID string) error
	// SendMentions sends text mentioning users (v1 sendMessage {text, mentions}).
	SendMentions(ctx context.Context, chatJID, quotedID, quotedSender, text string, mentions []string) error
}

type GroupSummary struct {
	JID, Subject string
	Created      time.Time
}

type GroupDetail struct {
	JID, Subject, Topic, Owner                string
	Created                                   time.Time
	Size                                      int
	Announce, Locked, IsBotAdmin, IsUserAdmin bool
	Admins                                    []string
}

// RegisterAll registers the builtin core plus every domain command family
// (AI M3, maker M4, downloader M5, group M6). Domain command registration
// degrades to usage hints, it never fails boot when the live adapter or the
// AI provider is absent — only duplicate/alias collisions abort the boot.
func RegisterAll(reg *dispatch.Registry, deps *Deps) error {
	if err := Register(reg, deps); err != nil {
		return err
	}
	if err := registerAICommands(reg, deps); err != nil {
		return err
	}
	if err := registerMakerCommands(reg, deps); err != nil {
		return err
	}
	if err := registerDownloaderCommands(reg, deps); err != nil {
		return err
	}
	if err := registerUtilCommands(reg, deps); err != nil {
		return err
	}
	if err := registerGroupCommands(reg, deps); err != nil {
		return err
	}
	return registerGameCommands(reg, deps)
}

// Register registers all builtin commands into reg.
func Register(reg *dispatch.Registry, deps *Deps) error {
	if deps.StartedAt.IsZero() {
		deps.StartedAt = time.Now()
	}
	specs := []dispatch.RouteSpec{
		{Name: "menu", Aliases: []string{"m", "commands", "allmenu"}, Category: "umum",
			Description: "Daftar semua perintah", Handler: deps.menu()},
		{Name: "owner", Aliases: []string{"ownercontact", "kontakowner", "contactowner", "ownercontacts"}, Category: "umum",
			Description: "Kontak owner bot", Handler: deps.ownerContacts()},
		{Name: "about", Aliases: []string{"help", "info", "ping", "runtime"}, Category: "umum",
			Description: "Info bot, versi & latensi", Handler: deps.about()},
		{Name: "profile", Aliases: []string{"limit", "credit", "credits", "me", "status", "myplan", "balance", "cek"}, Category: "umum",
			Description: "Status credit & affinity kamu", Handler: deps.profile()},
		{Name: "pricing", Aliases: []string{"plan", "plans", "topup", "buycredit"}, Category: "umum",
			Description: "Daftar harga plan & topup", Handler: deps.pricing()},
		{Name: "affinity", Aliases: []string{"tier", "tiers", "level", "xp"}, Category: "umum",
			Description: "Ladder affinity & XP", Handler: deps.affinity()},
		{Name: "set", Category: "owner", OwnerOnly: true,
			Description: "Pengaturan runtime bot (owner)", Handler: deps.set()},
		{Name: "d", Aliases: []string{"del", "delete"}, Category: "umum",
			Description: "Hapus pesan bot yang di-reply", Handler: deps.del()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// ---------- .menu ----------

func (dp *Deps) menu() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		botName := "Rhinzero"
		if dp.Config != nil {
			if name := dp.Config.Snapshot().BotName; name != "" {
				botName = name
			}
		}
		role := "User"
		if cc.IsOwner {
			role = "Owner"
		}
		header := fmt.Sprintf("✦ %s ✦\n👤 %s · %s · 📚 %d perintah", botName, cc.Envelope.PushName, role, dp.Router.Len())

		filter := ""
		if len(cc.Envelope.Args) > 0 {
			filter = strings.ToLower(cc.Envelope.Args[0])
		}
		cats := dp.Router.Categories()
		var matched []dispatch.CatalogEntry
		for _, cat := range cats {
			if filter == "" || filter == strings.ToLower(cat.Category) {
				matched = append(matched, cat)
			}
		}
		if len(matched) == 0 {
			names := make([]string, 0, len(cats))
			for _, c := range cats {
				names = append(names, c.Category)
			}
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, fmt.Sprintf("Kategori %q ga ada. Pilihan: %s", filter, strings.Join(names, ", ")))
		}

		// Interactive list when the adapter can render one (v1 .menu native
		// single-select list; row ids are ".cmd" strings — ingest feeds them
		// back through the normal command parse).
		if filter == "" && dp.InteractiveSender != nil {
			sections := make([]interactive.ListSection, 0, len(matched))
			for _, cat := range matched {
				rows := make([]interactive.ListRow, 0, len(cat.Commands))
				for _, cmd := range cat.Commands {
					rows = append(rows, interactive.ListRow{
						Title:       "." + cmd.Name,
						Description: cmd.Description,
						RowID:       "." + cmd.Name,
					})
				}
				sections = append(sections, interactive.ListSection{Title: strings.ToUpper(cat.Category), Rows: rows})
			}
			if msg, err := interactive.BuildNativeFlowMenu(header, "Pilih perintah:", "Rhin", sections); err == nil {
				sendErr := dp.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg)
				if sendErr == nil {
					return nil
				}
				// A definitive server reject (479 etc.) ⇒ text fallback so the
				// user still gets the menu. An ambiguous failure (timeout, no
				// ACK) ⇒ stay silent: the interactive may already be delivered,
				// and a second text menu would double-send.
				if !errInteractiveRejected(sendErr) {
					slog.Warn("menu_interactive_send_ambiguous",
						"chat", cc.Envelope.ChatJID, "err", sendErr.Error())
					return nil
				}
				// definitive reject ⇒ text fallback below.
			}
			// build error ⇒ text fallback below (invalid catalog shapes are
			// impossible with a frozen router, but never bet the menu on it).
		}

		var b strings.Builder
		b.WriteString(header)
		for _, cat := range matched {
			fmt.Fprintf(&b, "\n\n╭─⬡〔 %s 〕─⬡\n", strings.ToUpper(cat.Category))
			for _, cmd := range cat.Commands {
				fmt.Fprintf(&b, "│ ◦ .%s", cmd.Name)
				if len(cmd.Aliases) > 0 {
					fmt.Fprintf(&b, " (%s)", strings.Join(cmd.Aliases, "/"))
				}
				if cmd.Description != "" {
					fmt.Fprintf(&b, " — %s", cmd.Description)
				}
				b.WriteString("\n")
			}
			b.WriteString("╰────────────────⬡")
		}
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, b.String())
	}
}

// ---------- .owner contacts (v1 others.js sendOwnerContacts) ----------

// ownerContact is one normalized contact entry (v1 buildOwnerContacts).
type ownerContact struct {
	Name  string
	Vcard string
}

// buildOwnerContacts normalizes cfg menu.ownerContacts (a bare string, a JSON
// number, or an object with number/displayName/email/url keys) into vCards,
// falling back to FileConfig.Owner phone numbers (v1 global.owner) —
// others.js:37-99. v1 coerces every element with String(contact?.number ||
// contact), so a numeric element is a valid phone, not a skip.
func buildOwnerContacts(raw []json.RawMessage, defaults map[string]string, fallback []string) []ownerContact {
	type objContact struct {
		Number      string `json:"number"`
		DisplayName string `json:"displayName"`
		Email       string `json:"email"`
		URL         string `json:"url"`
	}
	normalize := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, s)
	}
	var raws []objContact
	for _, el := range raw {
		var s string
		if err := json.Unmarshal(el, &s); err == nil {
			raws = append(raws, objContact{Number: s})
			continue
		}
		// A JSON number (628123..., 628123.0, 6.28123e11) — v1 String()s it.
		var num json.Number
		if err := json.Unmarshal(el, &num); err == nil {
			raws = append(raws, objContact{Number: num.String()})
			continue
		}
		var o objContact
		if err := json.Unmarshal(el, &o); err == nil {
			raws = append(raws, o)
		}
	}
	if len(raws) == 0 {
		for _, n := range fallback {
			raws = append(raws, objContact{Number: n})
		}
	}
	out := make([]ownerContact, 0, len(raws))
	for _, c := range raws {
		digits := normalize(c.Number)
		if digits == "" {
			continue
		}
		name := c.DisplayName
		if name == "" {
			name = "+" + digits
		}
		var b strings.Builder
		b.WriteString("BEGIN:VCARD\nVERSION:3.0\n")
		fmt.Fprintf(&b, "FN:%s\n", vcardEscape(name))
		// waid is digits-only by construction, so it needs no escaping.
		fmt.Fprintf(&b, "TEL;type=CELL;type=VOICE;waid=%s:+%s\n", digits, digits)
		email := c.Email
		if email == "" {
			email = defaults["email"]
		}
		if email != "" {
			fmt.Fprintf(&b, "item2.EMAIL;type=INTERNET:%s\nitem2.X-ABLabel:Email\n", vcardEscape(email))
		}
		url := c.URL
		if url == "" {
			url = defaults["url"]
		}
		if url != "" {
			fmt.Fprintf(&b, "item3.URL:%s\nitem3.X-ABLabel:Instagram\n", vcardEscape(url))
		}
		b.WriteString("END:VCARD")
		out = append(out, ownerContact{Name: name, Vcard: b.String()})
	}
	return out
}

// vcardEscape applies RFC 6350 §3.4 text escaping to one vCard value:
// backslash first, then comma/semicolon, then CR/LF as literal \n. Without
// this a displayName like "a\nEND:VCARD" could forge card structure.
func vcardEscape(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case ',':
			b.WriteString(`\,`)
		case ';':
			b.WriteString(`\;`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			// dropped: CRLF collapses into the single \n above
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (dp *Deps) ownerContacts() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		var raw []json.RawMessage
		var defaults map[string]string
		var fallback []string
		displayName := ""
		if dp.Config != nil {
			snap := dp.Config.Snapshot()
			raw = snap.Cfg.Menu.OwnerContacts
			defaults = snap.Cfg.Menu.OwnerContactDefaults
			displayName = snap.Cfg.Menu.OwnerContactsDisplayName
			fallback = snap.Owner
		}
		contacts := buildOwnerContacts(raw, defaults, fallback)
		if len(contacts) == 0 {
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "kontak owner belum dikonfigurasi")
		}
		if displayName == "" {
			displayName = fmt.Sprintf("%d Kontak", len(contacts))
		}
		pbContacts := make([]*waE2E.ContactMessage, 0, len(contacts))
		for _, c := range contacts {
			pbContacts = append(pbContacts, &waE2E.ContactMessage{
				DisplayName: proto.String(c.Name),
				Vcard:       proto.String(c.Vcard),
			})
		}
		return cc.Reply.Send(ctx, cc.Envelope.ChatJID, &waE2E.Message{ContactsArrayMessage: &waE2E.ContactsArrayMessage{
			DisplayName: proto.String(displayName),
			Contacts:    pbContacts,
		}})
	}
}

// ---------- .about ----------

func (dp *Deps) about() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		version, commit, goVer := buildinfo.Summary()
		uptime := "baru aja nyala"
		if !dp.StartedAt.IsZero() {
			uptime = formatDuration(time.Since(dp.StartedAt))
		}
		latency := "-"
		if snap := cc.Timer.Snapshot(); snap != nil {
			latency = fmt.Sprintf("%.1f ms", float64(snap["total"])/1000)
		}
		botName := "Rhinzero"
		if dp.Config != nil {
			if name := dp.Config.Snapshot().BotName; name != "" {
				botName = name
			}
		}
		text := fmt.Sprintf("ℹ️ *%s*\nVersi: %s\nCommit: %s\nGo: %s\nUptime: %s\nLatensi dispatch: %s",
			botName, version, commit, goVer, uptime, latency)
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text)
	}
}

// ---------- .profile (STATUS card) ----------

func (dp *Deps) profile() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		st, err := dp.Credits.PeekStatus(ctx, cc.Envelope.SenderJID, cc.Envelope.PushName, cc.IsOwner, dp.Tiers)
		if err != nil {
			return fmt.Errorf("profile: %w", err)
		}
		// Paid plan and balances never leak into a group room (v1 DM vs Group
		// boundary): the group card uses the redacted summary.
		if cc.Envelope.IsGroup {
			st = st.PublicGroupSummary()
		}
		xp := dp.xpOf(ctx, cc.Envelope.SenderJID)
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, renderProfile(st, cc.IsOwner, xp))
	}
}

func renderProfile(st credits.UserCreditStatus, isOwner bool, xp int64) string {
	name := "Unknown"
	if st.JID != "" {
		name = strings.SplitN(st.JID, "@", 2)[0]
	}
	var b strings.Builder
	b.WriteString("╭─⬡〔 ✦ STATUS 〕─⬡\n")
	fmt.Fprintf(&b, "│ Nomor: %s\n", name)
	fmt.Fprintf(&b, "│ Status: %s\n", map[bool]string{true: "Owner", false: "User"}[isOwner])
	if st.Plan != "" || st.Unlimited {
		fmt.Fprintf(&b, "│ Plan: %s\n", st.PlanName)
		switch {
		case st.Unlimited:
			b.WriteString("│ Credit: ∞\n")
		default:
			b.WriteString(creditLine(st))
			fmt.Fprintf(&b, "│ Topup: %d\n", st.TopupBalance)
			fmt.Fprintf(&b, "│ Total sisa: %d\n", st.TotalRemaining)
		}
	}
	fmt.Fprintf(&b, "│ Affinity: %s\n", affinityLabel(st))
	fmt.Fprintf(&b, "│ XP: %d\n", xp)
	if st.Affinity.NextTier != "" {
		fmt.Fprintf(&b, "│ Next: %s (%d XP lagi)\n", st.Affinity.NextTier, st.Affinity.XPToNext)
	} else {
		b.WriteString("│ Next: udah mentok\n")
	}
	fmt.Fprintf(&b, "│ Reset: %s\n", st.Window.NextResetLabel)
	b.WriteString("╰────────────────⬡")
	return b.String()
}

// creditLine is v1 creditLineFor: used/limit with the affinity bonus spelled
// out when one applies.
func creditLine(st credits.UserCreditStatus) string {
	var b strings.Builder
	fmt.Fprintf(&b, "│ Credit: %d/%d", st.PlanRemaining, st.PlanLimit)
	if st.AffinityBonus > 0 {
		fmt.Fprintf(&b, " (%d+%d bonus)", st.BasePlanLimit, st.AffinityBonus)
	}
	b.WriteString("\n")
	return b.String()
}

func affinityLabel(st credits.UserCreditStatus) string {
	if st.Affinity.Tier == credits.TierSoulbound {
		return "Soulbound (Owner)"
	}
	return st.Affinity.TierLabel
}

// xpOf point-reads the user's XP; missing profiles read as 0 (free plan).
func (dp *Deps) xpOf(ctx context.Context, senderJID string) int64 {
	if dp.DB == nil {
		return 0
	}
	p, err := dp.DB.GetProfile(ctx, credits.CanonicalUserJID(senderJID))
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			slog.Warn("profile_xp_lookup_failed", slog.Any("err", err))
		}
		return 0
	}
	return p.XP
}

// ---------- .pricing / .affinity ----------

func (dp *Deps) pricing() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		var b strings.Builder
		b.WriteString("╭─⬡〔 ✦ PRICING 〕─⬡\n")
		plans := make([]credits.Plan, 0, len(credits.Plans))
		for _, p := range credits.Plans {
			if p.Key == "owner" {
				continue
			}
			plans = append(plans, p)
		}
		sort.Slice(plans, func(i, j int) bool { return plans[i].Price < plans[j].Price })
		for _, p := range plans {
			fmt.Fprintf(&b, "│ ◦ %s — Rp%d / %d credit harian\n", p.Name, p.Price, p.CreditLimit)
		}
		b.WriteString("╰────────────────⬡\n╭─⬡〔 ✦ TOPUP 〕─⬡\n")
		pkgs := make([]credits.TopupPackage, 0, len(credits.TopupPackages))
		for _, p := range credits.TopupPackages {
			pkgs = append(pkgs, p)
		}
		sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].Price < pkgs[j].Price })
		for _, p := range pkgs {
			fmt.Fprintf(&b, "│ ◦ %s — Rp%d / %d credit permanen\n", p.Name, p.Price, p.Credit)
		}
		b.WriteString("╰────────────────⬡\ntopup credit ga ikut reset 🙌")
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, b.String())
	}
}

func (dp *Deps) affinity() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		st, err := dp.Credits.PeekStatus(ctx, cc.Envelope.SenderJID, cc.Envelope.PushName, cc.IsOwner, dp.Tiers)
		if err != nil {
			return fmt.Errorf("affinity: %w", err)
		}
		var b strings.Builder
		b.WriteString("╭─⬡〔 ✦ AFFINITY 〕─⬡\n")
		fmt.Fprintf(&b, "│ Kamu: %s · XP %d\n", affinityLabel(st), dp.xpOf(ctx, cc.Envelope.SenderJID))
		if st.Affinity.NextTier != "" {
			fmt.Fprintf(&b, "│ Next: %s (%d XP lagi)\n", st.Affinity.NextTier, st.Affinity.XPToNext)
		}
		b.WriteString("╰────────────────⬡\n")
		b.WriteString("Ladder:\n")
		for _, t := range ladderRows(dp.Tiers) {
			fmt.Fprintf(&b, "◦ %s — %d XP\n", t.label, t.threshold)
		}
		b.WriteString("👑 Soulbound — khusus owner, ga bisa dicapai pake XP.")
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, b.String())
	}
}

type ladderRow struct {
	label     string
	threshold int
}

func ladderRows(custom map[string]int) []ladderRow {
	names := []struct {
		key   credits.AffinityTier
		label string
	}{
		{credits.TierStranger, "Stranger"},
		{credits.TierAcquaintance, "Acquaintance"},
		{credits.TierHomie, "Homie"},
		{credits.TierConfidant, "Confidant"},
		{credits.TierInseparable, "Inseparable"},
	}
	rows := make([]ladderRow, 0, len(names))
	for _, n := range names {
		if v, ok := custom[string(n.key)]; ok && v >= 0 {
			rows = append(rows, ladderRow{n.label, v})
			continue
		}
		rows = append(rows, ladderRow{n.label, credits.DefaultTierThresholds[string(n.key)]})
	}
	return rows
}

// ---------- .set (owner-only runtime config shell) ----------

func (dp *Deps) set() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		cfg := dp.Config.Snapshot()
		args := cc.Envelope.Args
		if len(args) == 0 {
			c := &cfg.Cfg
			text := fmt.Sprintf("⚙️ Setting:\npublic: %s\nautotyping: %s\nautoreadpc: %s\nautoreadgc: %s\nlinkpreview: %s\nephemeral: %s",
				onOff(c.Public), onOff(c.AutoTyping), onOff(c.AutoReadPC), onOff(c.AutoReadGC), onOff(c.LinkPreview),
				ephemeralLabel(c))
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text)
		}
		key := strings.ToLower(args[0])
		val := ""
		if len(args) > 1 {
			val = strings.ToLower(strings.Join(args[1:], " "))
		}
		if key == "ephemeral" {
			return dp.setEphemeral(ctx, cc, val)
		}
		apply := boolToggle(key)
		if apply == nil {
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "setting ga dikenal 🤔 pilihan: public, autotyping, autoreadpc, autoreadgc, linkpreview, ephemeral")
		}
		if val == "" {
			current := apply(&dp.Config.Snapshot().Cfg)
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, fmt.Sprintf("%s sekarang: %s", key, onOff(*current)))
		}
		v, ok := parseOnOff(val)
		if !ok {
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, fmt.Sprintf("nilai %q ga valid, pakai on/off.", val))
		}
		if err := dp.Config.Update(func(fc *config.FileConfig) error {
			*apply(&fc.Cfg) = v
			return nil
		}); err != nil {
			return fmt.Errorf("set %s: %w", key, err)
		}
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, fmt.Sprintf("✅ %s → %s", key, onOff(v)))
	}
}

func (dp *Deps) setEphemeral(ctx context.Context, cc *dispatch.CommandContext, val string) error {
	switch val {
	case "on":
	case "off":
	case "group-on", "group-off", "priv-on", "priv-off":
	default:
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "pemakaian: .set ephemeral on|off|group-on|group-off|priv-on|priv-off")
	}
	scope, enabled, ok := ephemeral.ParseScope(val)
	if !ok {
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "pemakaian: .set ephemeral on|off|group-on|group-off|priv-on|priv-off")
	}
	err := dp.Config.Update(func(fc *config.FileConfig) error {
		c := &fc.Cfg
		switch val {
		case "on":
			c.Ephemeral, c.EphemeralGroup, c.EphemeralPrivate = EphemeralOnSeconds, EphemeralOnSeconds, EphemeralOnSeconds
		case "off":
			c.Ephemeral, c.EphemeralGroup, c.EphemeralPrivate = 0, 0, 0
		case "group-on":
			c.EphemeralGroup = EphemeralOnSeconds
		case "group-off":
			c.EphemeralGroup = 0
		case "priv-on":
			c.EphemeralPrivate = EphemeralOnSeconds
		case "priv-off":
			c.EphemeralPrivate = 0
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("set ephemeral: %w", err)
	}
	if dp.EphemeralToggle != nil {
		c := &dp.Config.Snapshot().Cfg
		states := ephemeral.ScopeStates{
			All: triState(c.Ephemeral), Group: triState(c.EphemeralGroup), Private: triState(c.EphemeralPrivate),
		}
		if err := dp.EphemeralToggle(ctx, states, scope, enabled); err != nil {
			return fmt.Errorf("set ephemeral %s: %w", val, err)
		}
	}
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, fmt.Sprintf("✅ ephemeral %s → %s", val, ephemeralLabel(&dp.Config.Snapshot().Cfg)))
}

// triState maps the config's seconds encoding (0 = off, >0 = on with that
// duration) onto ScopeStates' 1/-1/0 contract so IsScopeEnabled resolves.
func triState(seconds int) int {
	if seconds > 0 {
		return 1
	}
	return -1
}

// boolToggle returns a pointer into RuntimeCfg for a toggle key, or nil.
func boolToggle(key string) func(*config.RuntimeCfg) *bool {
	switch key {
	case "public":
		return func(c *config.RuntimeCfg) *bool { return &c.Public }
	case "autotyping":
		return func(c *config.RuntimeCfg) *bool { return &c.AutoTyping }
	case "autoreadpc":
		return func(c *config.RuntimeCfg) *bool { return &c.AutoReadPC }
	case "autoreadgc":
		return func(c *config.RuntimeCfg) *bool { return &c.AutoReadGC }
	case "linkpreview":
		return func(c *config.RuntimeCfg) *bool { return &c.LinkPreview }
	default:
		return nil
	}
}

func parseOnOff(v string) (bool, bool) {
	switch v {
	case "on", "true", "1":
		return true, true
	case "off", "false", "0":
		return false, true
	default:
		return false, false
	}
}

func onOff(v bool) string {
	if v {
		return "On"
	}
	return "Off"
}

func ephemeralLabel(c *config.RuntimeCfg) string {
	g, p := c.EphemeralGroup > 0, c.EphemeralPrivate > 0
	if g == p {
		return onOff(g)
	}
	return fmt.Sprintf("Grup %s · Privat %s", onOff(g), onOff(p))
}

// ---------- .d / .del / .delete ----------

func (dp *Deps) del() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		q := cc.Envelope.Quoted
		if q == nil || q.StanzaID == "" {
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "reply pesan bot yang mau lu delete ya 🙏")
		}
		if err := cc.Reply.RevokeMessage(ctx, cc.Envelope.ChatJID, q.Participant, q.StanzaID); err != nil {
			return fmt.Errorf("revoke: %w", err)
		}
		return nil
	}
}

func formatDuration(d time.Duration) string {
	d = d.Truncate(time.Minute)
	days := int64(d / (24 * time.Hour))
	d -= time.Duration(days) * 24 * time.Hour
	hours := int64(d / time.Hour)
	minutes := int64((d % time.Hour) / time.Minute)
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm", days, hours, minutes)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, minutes)
	default:
		return fmt.Sprintf("%dm", minutes)
	}
}
