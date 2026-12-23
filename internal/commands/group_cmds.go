// group_cmds.go — Milestone M6: group & admin command family. All commands
// declare GroupOnly (a private DM can never manage a group), and every
// enforcement action additionally requires AdminOnly (+ BotAdminRequired for
// the mutations that need the bot to hold admin).
package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/disintegration/imaging"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/media/search"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func registerGroupCommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		{Name: "group", Aliases: []string{"resetlink", "open", "close", "linkgc"},
			Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true,
			Description: "Tautan grup, buka, dan tutup grup",
			Handler:     deps.groupCmd()},
		{Name: "setppgc", Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true,
			Description: "Ganti foto profil grup",
			Handler:     deps.setGroupProfilePhotoCmd()},
		{Name: "setname", Aliases: []string{"setsubject"},
			Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true,
			Description: "Ganti nama grup",
			Handler:     deps.setGroupDetailsCmd(false)},
		{Name: "setdesc", Aliases: []string{"setdescription"},
			Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true,
			Description: "Ganti deskripsi grup",
			Handler:     deps.setGroupDetailsCmd(true)},
		{Name: "kick", Aliases: []string{"add"},
			Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true, AllowReaction: true,
			Description: "Keluarkan atau tambah anggota",
			Handler:     deps.kickCmd()},
		{Name: "promote", Aliases: []string{"demote"},
			Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true,
			Description: "Jadikan atau turunkan admin",
			Handler:     deps.promoteCmd()},
		// Not GroupOnly/AdminOnly: `.on/.off ai` is also a per-user DM switch.
		// Every other token stays group-admin-only, enforced in the handler
		// (DM rejects it, group requires live-confirmed admin/owner).
		{Name: "on", Aliases: []string{"off"},
			Category:    "group",
			Description: "Nyalakan atau matikan fitur",
			Handler:     deps.onOffCmd()},
		{Name: "antilink",
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Blokir tautan di grup",
			Handler:     deps.antilinkCmd()},
		{Name: "antibot",
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Deteksi bot lain di grup",
			Handler:     deps.antibotCmd()},
		{Name: "antitoxic",
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Saring kata kasar di grup",
			Handler:     deps.antitoxicCmd()},
		{Name: "bancmd",
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Blokir perintah di grup ini",
			Handler:     deps.banCmdCmd(true)},
		{Name: "unbancmd",
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Buka blokir perintah di grup ini",
			Handler:     deps.banCmdCmd(false)},
		{Name: "setwelcome", Aliases: []string{"setleave"},
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Atur pesan sambutan dan perpisahan",
			Handler:     deps.setWelcomeCmd()},
		{Name: "tagall", Aliases: []string{"tag", "hidetag", "h"},
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Sebut semua anggota grup",
			Usage:       []string{"{c}hidetag <pesan> (tanpa menampilkan daftar nama)", "{c}h <pesan>", "Balas teks atau keterangan media dengan {c}hidetag", "{c}tagall [pesan]"},
			Handler:     deps.tagAllCmd()},
		{Name: "listgc", Aliases: []string{"listgroup"},
			Category: "group", OwnerOnly: true,
			Description: "Daftar grup yang diikuti bot",
			Handler:     deps.listGroupsCmd()},
		{Name: "infogc", Aliases: []string{"infogroup"},
			Category: "group", GroupOnly: true,
			Description: "Info dan pengaturan grup",
			Handler:     deps.infoGroupCmd()},
		{Name: "closetime", Aliases: []string{"opentime"},
			Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true,
			Description: "Tutup atau buka grup sementara",
			Handler:     deps.scheduledOpenCloseCmd()},
		{Name: "leave", Aliases: []string{"keluar"},
			Category: "group", OwnerOnly: true,
			Description: "Keluarkan bot dari grup",
			Handler:     deps.leaveCmd()},
		{Name: "schedule", Aliases: []string{"schedules"},
			Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true,
			Description: "Jadwalkan pesan atau buka tutup grup",
			Handler:     deps.scheduleCmd()},
		{Name: "afk",
			Category: "group", GroupOnly: true,
			Description: "Tandai lagi tidak aktif",
			Handler:     deps.afkCmd()},
		// Manual admin warnings. .warn and the hidden confirm click also need the
		// bot to still be admin (like .kick); list/unwarn/reset only need the
		// invoking admin. None of them auto-kick.
		{Name: "warn", Aliases: []string{"warning", "tegur", "peringatan"},
			Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true,
			Description: "Beri peringatan ke anggota",
			Handler:     deps.warnCmd()},
		{Name: "warnlist", Aliases: []string{"listwarn", "cekwarn"},
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Daftar peringatan di grup ini",
			Handler:     deps.warnListCmd()},
		{Name: "unwarn", Aliases: []string{"delwarn", "kurangiwarn"},
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Kurangi satu peringatan",
			Handler:     deps.unwarnCmd()},
		{Name: "resetwarn", Aliases: []string{"clearwarn", "hapuswarn"},
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Hapus semua peringatan anggota",
			Handler:     deps.resetWarnCmd()},
		{Name: "warn_confirm", Category: "group", GroupOnly: true, AdminOnly: true,
			BotAdminRequired: true, Hidden: true,
			Description: "konfirmasi tombol warn 3/3 (kick/maafkan/batal)",
			Handler:     deps.warnConfirmCmd()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// loadSettings reads one group's settings (zero row on ErrNotFound).
func (d *Deps) loadSettings(ctx context.Context, chatJID string) (store.GroupSettings, error) {
	g, err := groups.Settings(ctx, d.DB, chatJID)
	if err != nil {
		return store.GroupSettings{}, fmt.Errorf("group settings: %w", err)
	}
	return g, nil
}

// saveSettings persists one group's settings.
func (d *Deps) saveSettings(ctx context.Context, g store.GroupSettings) error {
	if err := d.DB.UpsertGroupSettings(ctx, g); err != nil {
		return fmt.Errorf("group settings save: %w", err)
	}
	return nil
}

// ── .group (resetlink, open, close, linkgc) ─────────────────────────────────

func (d *Deps) groupCmd() dispatch.HandlerFunc {
	prefix := func(env ingest.Envelope) string { return menuPrefix(env.Prefix) }
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		sub := "linkgc"
		if len(env.Args) > 0 {
			sub = strings.ToLower(env.Args[0])
		}
		// v1 group.js:159-217 also accepts setpp/setthumb as .group options.
		if sub == "setppgc" || sub == "setpp" || sub == "setthumb" {
			return d.setGroupProfilePhotoCmd()(ctx, cc)
		}
		if d.GroupsTransport == nil {
			return &dispatch.UsageError{Message: "fitur grup belum nyala, bentar ya."}
		}
		switch sub {
		case "resetlink":
			link, err := d.GroupsTransport.GroupInviteLink(ctx, env.ChatJID, true)
			if err != nil {
				return fmt.Errorf("group resetlink: %w", err)
			}
			// Rotating the link is durable: a later reply failure must not replay it.
			cc.MarkEffect()
			return d.resultURLs(ctx, cc, "Undangan Grup", "tautan undangan udah gua perbarui.", "Buka Undangan", link)
		case "open":
			if err := d.GroupsTransport.GroupSetOpen(ctx, env.ChatJID, false); err != nil {
				return fmt.Errorf("group open: %w", err)
			}
			cc.MarkEffect()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "grup udah dibuka.")
		case "close":
			if err := d.GroupsTransport.GroupSetOpen(ctx, env.ChatJID, true); err != nil {
				return fmt.Errorf("group close: %w", err)
			}
			cc.MarkEffect()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "grup udah ditutup.")
		case "linkgc", "link":
			link, err := d.GroupsTransport.GroupInviteLink(ctx, env.ChatJID, false)
			if err != nil {
				return fmt.Errorf("group linkgc: %w", err)
			}
			return d.resultURLs(ctx, cc, "Undangan Grup", "Buka undangan untuk melihat grup.", "Buka Undangan", link)
		default:
			return &dispatch.UsageError{Message: uiJoin(
				uiCard("Grup", uiItem("resetlink · buat link baru"), uiItem("open · buka grup"), uiItem("close · tutup grup"), uiItem("linkgc · lihat link")),
				uiNote("Contoh: "+uiCommand(prefix(env)+"group linkgc")),
			)}
		}
	}
}

// ── .setppgc — group icon setter (v1 group.js:182-217) ─────────────────────

// GroupProfilePhotoSetter is the live WhatsApp group-icon capability. The
// pinned whatsmeow Client.SetGroupPhoto(ctx, jid, avatar) sends the same
// w:profile:picture SET IQ with target JID and image bytes that v1's
// zapo profile.setProfilePicture builds, so no API name is guessed here.
// waAdapter implements it on the already-wired Deps.GroupLister seam.
type GroupProfilePhotoSetter interface {
	SetGroupProfilePhoto(ctx context.Context, groupJID string, photo []byte) (string, error)
}

func groupProfilePhotoSetterOf(d *Deps) GroupProfilePhotoSetter {
	if d == nil || d.GroupLister == nil {
		return nil
	}
	tr, _ := d.GroupLister.(GroupProfilePhotoSetter)
	return tr
}

func (d *Deps) setGroupProfilePhotoCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		setter := groupProfilePhotoSetterOf(d)
		if setter == nil {
			return &dispatch.UsageError{Message: "fitur foto profil grup belum nyala, bentar ya."}
		}
		if cc == nil || cc.Reply == nil {
			return &dispatch.UsageError{Message: "balasan belum siap, bentar ya."}
		}
		usage := uiJoin("Ganti foto profil grup.", mediaUsage("gambar", menuPrefix(cc.Envelope.Prefix)+"setppgc"))
		if err := ctx.Err(); err != nil {
			return err
		}
		photo, err := d.profilePhotoInput(ctx, cc, usage)
		if err != nil {
			return err
		}
		if _, err := setter.SetGroupProfilePhoto(ctx, cc.Envelope.ChatJID, photo); err != nil {
			return fmt.Errorf("setppgc: %w", err)
		}
		// Effect is recorded only after the host accepted the setter request.
		cc.MarkEffect()
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
			"foto profil grup udah gua ganti.")
	}
}

// profilePhotoInput resolves one attached/quoted image and normalizes it to the
// JPEG payload v1 hands to profile.setProfilePicture: fit inside 720x720,
// quality 80 (helpers/initialize.js:88-93). No image → shared UsageError so the
// dispatcher owns the single hint and refund; a bad payload is a media failure.
func (d *Deps) profilePhotoInput(ctx context.Context, cc *dispatch.CommandContext, usage string) ([]byte, error) {
	kind := cc.Envelope.Media.Kind
	if q := cc.Envelope.Quoted; q != nil && q.Media.Kind != ingest.MediaNone {
		kind = q.Media.Kind
	}
	if kind != ingest.MediaImage {
		return nil, &dispatch.UsageError{Message: usage}
	}
	data, _, _, ok, err := d.requireMedia(ctx, cc, usage)
	if !ok {
		return nil, err
	}
	photo, err := profilePhotoJPEG(data)
	if err != nil {
		cc.MarkMediaFailed()
		return nil, fmt.Errorf("foto profil: %w", err)
	}
	return photo, nil
}

const profilePhotoSide = 720

func profilePhotoJPEG(data []byte) ([]byte, error) {
	img, _, err := search.ValidateImageStickerInput(data, search.MaxImageBytes)
	if err != nil {
		return nil, fmt.Errorf("decode gambar: %w", err)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, imaging.Fit(img, profilePhotoSide, profilePhotoSide, imaging.Lanczos),
		&jpeg.Options{Quality: 80}); err != nil {
		return nil, fmt.Errorf("encode jpeg: %w", err)
	}
	if buf.Len() == 0 || buf.Len() > search.MaxImageBytes {
		return nil, fmt.Errorf("jpeg hasil melebihi %d byte", search.MaxImageBytes)
	}
	return buf.Bytes(), nil
}

// ── .kick (add) — resolve target member. ───────────────────────────────────

// targetMemberJID resolves the command target: first arg JID, or a quoted
// participant (v1: reply to the member's message instead of typing the JID).
func targetMemberJID(cc *dispatch.CommandContext) string {
	env := cc.Envelope
	if len(env.Args) > 0 {
		arg := env.Args[0]
		if strings.Contains(arg, "@") {
			return arg
		}
		// Bare phone digits → canonical user JID.
		if isDigits(arg) {
			return arg + "@s.whatsapp.net"
		}
	}
	if env.Quoted != nil && env.Quoted.Participant != "" {
		// Prefer the phone form of the quoted participant: v1 data and the
		// member lists are keyed by phone JIDs; the raw form can be an @lid.
		if env.QuotedParticipantAlt != "" {
			return env.QuotedParticipantAlt
		}
		return env.Quoted.Participant
	}
	return ""
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (d *Deps) kickCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		usage := commandUsage("Keluarkan atau tambah anggota grup.", prefix+"kick @anggota (atau balas pesannya)", prefix+"add <nomor>")
		target := targetMemberJID(cc)
		if target == "" {
			return &dispatch.UsageError{Message: usage}
		}
		if d.GroupsTransport == nil {
			return &dispatch.UsageError{Message: "fitur grup belum nyala, bentar ya."}
		}
		add := strings.EqualFold(env.Command, "add")
		var err error
		if add {
			err = d.GroupsTransport.GroupAdd(ctx, env.ChatJID, target)
		} else {
			err = d.GroupsTransport.GroupKick(ctx, env.ChatJID, target)
		}
		if err != nil {
			return fmt.Errorf("kick/add: %w", err)
		}
		cc.MarkEffect()
		if add {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "udah gua tambahin ke grup.")
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "udah gua keluarin dari grup.")
	}
}

// ── .promote (demote) ──────────────────────────────────────────────────────

func (d *Deps) promoteCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		usage := commandUsage("Atur admin grup.", prefix+"promote @anggota (atau balas pesannya)", prefix+"demote @anggota (atau balas pesannya)")
		target := targetMemberJID(cc)
		if target == "" {
			return &dispatch.UsageError{Message: usage}
		}
		if d.GroupsTransport == nil {
			return &dispatch.UsageError{Message: "fitur grup belum nyala, bentar ya."}
		}
		// The typed word carries the verb: .demote arrives as Command=="demote"
		// with Args[0] = the target JID.
		demote := strings.EqualFold(env.Command, "demote")
		var err error
		if demote {
			err = d.GroupsTransport.GroupDemote(ctx, env.ChatJID, target)
		} else {
			err = d.GroupsTransport.GroupPromote(ctx, env.ChatJID, target)
		}
		if err != nil {
			return fmt.Errorf("promote/demote: %w", err)
		}
		cc.MarkEffect()
		if demote {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "udah gua demote.")
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "udah gua promote.")
	}
}

// ── .on / .off — master fitur grup (v1 group.js:484-605). ───────────────────

func (d *Deps) onOffCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		pole := "on"
		if strings.EqualFold(env.Command, "off") {
			pole = "off"
		}
		if len(env.Args) == 0 {
			return d.sendFeatureList(ctx, cc, prefix, pole)
		}
		turnOn := pole == "on"
		token := strings.ToLower(env.Args[0])
		if token == "ai_interactive" {
			token = "ai"
		}
		// The route spec is shared by the group controls and the DM `ai`
		// toggle, so the group-only/admin gates live here: a DM may only touch
		// the sender's own `ai` preference, and group writes need a real
		// verified admin (liveGroupAdmin fails closed, never digit-matches).
		if !env.IsGroup {
			if token != "ai" {
				return &dispatch.UsageError{Message: featureListText(prefix, env.Command)}
			}
			return d.setPrivateAI(ctx, cc, turnOn)
		}
		if !cc.IsOwner {
			admin, err := d.liveGroupAdmin(ctx, env)
			if err != nil {
				return err
			}
			if !admin {
				return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
					"ini khusus admin grup ya.")
			}
		}
		// antilink is mode-driven (delete/kick/off), not a plain bool; its
		// on/off rides the legacy antilink_mode scalar so old readers agree.
		if token == "antilink" {
			return d.setAntilinkFeature(ctx, cc, turnOn)
		}
		if _, ok := groups.KnownFeature(token); !ok {
			return &dispatch.UsageError{Message: featureListText(prefix, env.Command)}
		}
		// No ghost toggles: a feature whose consumer is not ported refuses the
		// toggle instead of reporting a success nothing acts on.
		if act, _ := groups.KnownFeature(token); !act.Wired {
			return &dispatch.UsageError{Message: "fitur *" + labelFor(groupFeatureLabels, token).title + "* belum bisa dipakai."}
		}
		cur, err := d.DB.GetGroupFeatures(ctx, env.ChatJID)
		if err != nil {
			return fmt.Errorf("on/off read: %w", err)
		}
		already := groups.FeatureEnabled(cur, token)
		if turnOn && already {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, uiBold(labelFor(groupFeatureLabels, token).title)+" udah aktif di sini!")
		}
		if !turnOn && !already {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, uiBold(labelFor(groupFeatureLabels, token).title)+" udah nonaktif di sini!")
		}
		if err := d.DB.SetGroupFeature(ctx, env.ChatJID, func(f *store.GroupFeatures) {
			groups.ApplyGroupFeature(f, token, turnOn)
			// v1: `.on welcome` also enables leave (group.js:575-581).
			if turnOn {
				if act, ok := groups.KnownFeature(token); ok && act.Pair != "" {
					groups.ApplyGroupFeature(f, act.Pair, true)
				}
			}
		}); err != nil {
			return fmt.Errorf("on/off save: %w", err)
		}
		// The welcomer reads the legacy welcome_enabled scalar; keep it in
		// lockstep so `.on welcome` actually enables the notice.
		if token == "welcome" {
			g, err := d.loadSettings(ctx, env.ChatJID)
			if err != nil {
				return err
			}
			g.WelcomeEnabled = turnOn
			g.UpdatedAt = 0
			if err := d.saveSettings(ctx, g); err != nil {
				return err
			}
		}
		cc.MarkEffect()
		label := "nonaktif"
		if turnOn {
			label = "aktif"
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			uiBold(labelFor(groupFeatureLabels, token).title)+" sekarang "+label+".")
	}
}

func (d *Deps) setPrivateAI(ctx context.Context, cc *dispatch.CommandContext, turnOn bool) error {
	jid, ok := credits.PhoneUserJID(cc.Envelope.SenderJID)
	if !ok {
		return &dispatch.UsageError{Message: "preferensi AI pribadi ga tersedia buat identitas WA ini."}
	}
	if d.DB == nil {
		return fmt.Errorf("set private ai: store unavailable")
	}
	value := "Nonaktif"
	if turnOn {
		value = "Aktif"
	}
	if err := d.DB.SetAIInteractiveOverride(ctx, jid, turnOn); err != nil {
		return fmt.Errorf("set private ai: %w", err)
	}
	cc.MarkEffect()
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
		fmt.Sprintf("AI otomatis pribadi: *%s*", value))
}

// setAntilinkFeature flips the antilink mode scalar from `.on/.off antilink`.
// v1 also seeds the group's link filter on activation (group.js:585-586).
func (d *Deps) setAntilinkFeature(ctx context.Context, cc *dispatch.CommandContext, turnOn bool) error {
	env := cc.Envelope
	g, err := d.loadSettings(ctx, env.ChatJID)
	if err != nil {
		return err
	}
	mode := groups.AntilinkOff
	if turnOn {
		mode = groups.AntilinkDelete
	}
	if g.AntilinkMode == mode {
		state := "udah non-aktif"
		if turnOn {
			state = "udah aktif"
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "*antilink* "+state+" di sini!")
	}
	g.AntilinkMode = mode
	g.UpdatedAt = 0 // store stamps it
	if err := d.saveSettings(ctx, g); err != nil {
		return err
	}
	if turnOn {
		if err := d.DB.SetGroupFeature(ctx, env.ChatJID, func(f *store.GroupFeatures) {
			if len(f.Links) == 0 {
				f.Links = []string{defaultAntilinkLink}
			}
		}); err != nil {
			return fmt.Errorf("antilink links: %w", err)
		}
	}
	cc.MarkEffect()
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
		fmt.Sprintf("%s: *antilink*", map[bool]string{true: "Aktif", false: "Nonaktif"}[turnOn]))
}

const defaultAntilinkLink = "chat.whatsapp.com"

func antilinkUsage(prefix string) string {
	return commandUsage("Hapus pesan berisi tautan di grup.", prefix+"antilink on", prefix+"antilink off", prefix+"antilink kick (keluarkan pengirimnya)", prefix+"antilink add <tautan>", prefix+"antilink del <tautan>", prefix+"antilink list")
}

// ── .antilink — v1 group.js:607-652 management + local kick mode. ──────────
func (d *Deps) antilinkCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		words := commandWords(env.RawArgs)
		action, values := "", []string(nil)
		if len(words) > 0 {
			action, values = strings.ToLower(words[0]), words[1:]
		}
		switch action {
		case "on", "off", "kick":
			g, err := d.loadSettings(ctx, env.ChatJID)
			if err != nil {
				return err
			}
			mode := groups.AntilinkOff
			switch action {
			case "kick":
				mode = groups.AntilinkKick
			case "on":
				mode = groups.AntilinkDelete
			}
			if g.AntilinkMode == mode {
				state := "udah non-aktif"
				if mode != groups.AntilinkOff {
					state = "udah aktif"
				}
				return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
					"*antilink* "+state+" di sini!")
			}
			g.AntilinkMode = mode
			g.UpdatedAt = 0 // store stamps it
			if err := d.saveSettings(ctx, g); err != nil {
				return err
			}
			if action == "on" {
				if err := d.DB.SetGroupFeature(ctx, env.ChatJID, func(f *store.GroupFeatures) {
					if len(f.Links) == 0 {
						f.Links = []string{defaultAntilinkLink}
					}
				}); err != nil {
					return fmt.Errorf("antilink links: %w", err)
				}
			}
			cc.MarkEffect()
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				uiFact("Antitautan", map[string]string{groups.AntilinkOff: "Nonaktif", groups.AntilinkKick: "Keluarkan anggota", groups.AntilinkDelete: "Hapus pesan"}[mode]))
		case "add", "del", "delete":
			if len(values) == 0 {
				return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
					"Linknya mana?\n\n"+antilinkUsage(prefix))
			}
			items, err := boundedListValues("link", values)
			if err != nil {
				return err
			}
			add := action == "add"
			if err := updateGroupList(ctx, d.DB, env.ChatJID,
				func(f *store.GroupFeatures) []string { return f.Links },
				func(f *store.GroupFeatures, v []string) { f.Links = v }, items, add); err != nil {
				return fmt.Errorf("antilink list: %w", err)
			}
			cc.MarkEffect()
			verb := "Ditambahkan"
			if !add {
				verb = "Dihapus"
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				uiCard("Tautan "+verb, uiItem(strings.Join(items, "\n- "))))
		case "list":
			f, err := d.DB.GetGroupFeatures(ctx, env.ChatJID)
			if err != nil {
				return fmt.Errorf("antilink list: %w", err)
			}
			// This is the block list the admin manages, not a set of links to open.
			var rows []string
			for _, link := range f.Links {
				link = strings.TrimPrefix(strings.TrimPrefix(link, "https://"), "http://")
				rows = append(rows, uiItem(uiCommand(link)))
			}
			if len(rows) == 0 {
				rows = []string{uiItem("Belum ada")}
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				uiJoin(uiCard("Tautan yang Diblokir", rows...), uiFact("Hapus", uiCommand(prefix+"antilink del <tautan>"))))
		default:
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, antilinkUsage(prefix))
		}
	}
}

// ── .antibot / .antitoxic — direct bool setting. ───────────────────────────

// commandWords mirrors v1 args.split(/[,\s]+/).filter(Boolean).
func commandWords(raw string) []string {
	return strings.Fields(strings.ReplaceAll(raw, ",", " "))
}

// antibotCmd follows v1 group.js:654-683 + toolkit/set/locale/id.js:201:
// no/unknown argument reports state, it never defaults to OFF.
func (d *Deps) antibotCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		g, err := d.loadSettings(ctx, env.ChatJID)
		if err != nil {
			return err
		}
		action := ""
		if words := commandWords(env.RawArgs); len(words) > 0 {
			action = strings.ToLower(words[0])
		}
		if action != "on" && action != "off" {
			state := "nonaktif"
			if g.AntibotEnabled {
				state = "aktif"
			}
			prefix := menuPrefix(env.Prefix)
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, uiJoin(
				uiCard("Antibot",
					uiFact("Status", state),
				),
				uiNote(uiCommand(prefix+"antibot on")+" atau "+uiCommand(prefix+"antibot off")),
			))
		}
		on := action == "on"
		if g.AntibotEnabled == on {
			state := "udah non-aktif"
			if on {
				state = "udah aktif"
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				fmt.Sprintf("*antibot* %s di sini!", state))
		}
		g.AntibotEnabled = on
		if err := d.saveSettings(ctx, g); err != nil {
			return err
		}
		cc.MarkEffect()
		label := "Nonaktif"
		if on {
			label = "Aktif"
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, label+": *antibot*")
	}
}

func antitoxicUsage(prefix string) string {
	return commandUsage("Saring kata kasar di grup.", prefix+"antitoxic on", prefix+"antitoxic off", prefix+"antitoxic add <kata>", prefix+"antitoxic del <kata>", prefix+"antitoxic list")
}

const (
	maxListEntries = 32
	maxLinkBytes   = 256
	maxWordBytes   = 64
)

// boundedListValues mirrors v1's `[,\s]+` word list with trust-boundary caps:
// one entry cannot be unbounded text, and a group cannot hold an unbounded list.
func boundedListValues(kind string, raw []string) ([]string, error) {
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		v, err := validateListValue(kind, item)
		if err != nil {
			return nil, err
		}
		if seen[v] {
			continue
		}
		if len(out) == maxListEntries {
			return nil, &dispatch.UsageError{Message: fmt.Sprintf("maksimal %d entri per daftar", maxListEntries)}
		}
		seen[v] = true
		out = append(out, v)
	}
	return out, nil
}

func validateListValue(kind, value string) (string, error) {
	v := strings.TrimSpace(value)
	limit := maxWordBytes
	if kind == "link" {
		limit = maxLinkBytes
	}
	invalid := v == "" || len(v) > limit || !utf8.ValidString(v) ||
		strings.ContainsAny(v, " \t\r\n") ||
		strings.IndexFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0
	if kind == "link" && !invalid {
		if strings.Contains(v, "://") {
			u, err := url.Parse(v)
			invalid = err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == ""
		} else {
			// v1 also accepts bare fragments/domains such as chat.whatsapp.com.
			invalid = !strings.Contains(v, ".") || strings.ContainsAny(v, "/?#")
		}
	}
	if invalid {
		return "", &dispatch.UsageError{Message: fmt.Sprintf("%s ga valid: %q", kind, value)}
	}
	return v, nil
}

// updateGroupList rewrites one typed list inside features_json, preserving
// unknown keys and skipping a write when the list would not change.
func updateGroupList(ctx context.Context, db *store.DB, groupJID string,
	get func(*store.GroupFeatures) []string, set func(*store.GroupFeatures, []string),
	items []string, add bool) error {
	var changed bool
	err := db.SetGroupFeature(ctx, groupJID, func(f *store.GroupFeatures) {
		next := mergeList(get(f), items, add)
		changed = !equalStrings(get(f), next)
		if changed {
			set(f, next)
		}
	})
	return err
}

func mergeList(current, items []string, add bool) []string {
	seen := make(map[string]bool, len(current)+len(items))
	out := make([]string, 0, len(current)+len(items))
	for _, v := range current {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	if add {
		for _, v := range items {
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
		return out
	}
	remove := make(map[string]bool, len(items))
	for _, v := range items {
		remove[v] = true
	}
	kept := out[:0]
	for _, v := range out {
		if !remove[v] {
			kept = append(kept, v)
		}
	}
	return kept
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ── .antitoxic — v1 group.js:685-730 management. ──────────────────────────
func (d *Deps) antitoxicCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		words := commandWords(env.RawArgs)
		action, values := "", []string(nil)
		if len(words) > 0 {
			action, values = strings.ToLower(words[0]), words[1:]
		}
		switch action {
		case "on", "off":
			on := action == "on"
			f, err := d.DB.GetGroupFeatures(ctx, env.ChatJID)
			if err != nil {
				return fmt.Errorf("antitoxic read: %w", err)
			}
			if f.Antitoxic == on {
				state := "udah non-aktif"
				if on {
					state = "udah aktif"
				}
				return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
					"*antitoxic* "+state+" di sini!")
			}
			if err := d.DB.SetGroupFeature(ctx, env.ChatJID, func(f *store.GroupFeatures) {
				f.Antitoxic = on
			}); err != nil {
				return fmt.Errorf("antitoxic save: %w", err)
			}
			g, err := d.loadSettings(ctx, env.ChatJID)
			if err != nil {
				return err
			}
			g.AntitoxicEnabled = on
			g.UpdatedAt = 0
			if err := d.saveSettings(ctx, g); err != nil {
				return err
			}
			cc.MarkEffect()
			label := "Nonaktif"
			if on {
				label = "Aktif"
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, label+": *antitoxic*")
		case "add", "del", "delete":
			if len(values) == 0 {
				return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
					"Katanya mana?\n\n"+antitoxicUsage(prefix))
			}
			items, err := boundedListValues("kata", values)
			if err != nil {
				return err
			}
			add := action == "add"
			if err := updateGroupList(ctx, d.DB, env.ChatJID,
				func(f *store.GroupFeatures) []string { return f.Badwords },
				func(f *store.GroupFeatures, v []string) { f.Badwords = v }, items, add); err != nil {
				return fmt.Errorf("antitoxic list: %w", err)
			}
			cc.MarkEffect()
			verb := "Ditambahkan"
			if !add {
				verb = "Dihapus"
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				uiCard("Kata "+verb, uiItem(strings.Join(items, "\n- "))))
		case "list":
			f, err := d.DB.GetGroupFeatures(ctx, env.ChatJID)
			if err != nil {
				return fmt.Errorf("antitoxic list: %w", err)
			}
			var rows []string
			for _, word := range f.Badwords {
				rows = append(rows, uiItem(word))
			}
			if len(f.Badwords) == 0 {
				rows = append(rows, uiItem("Belum ada kata yang disimpan"))
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				uiCard("Filter Bahasa", rows...))
		default:
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, antitoxicUsage(prefix))
		}
	}
}

// ── .bancmd / .unbancmd — banned_cmds_json list. ─────────────────────────

// banCmdCmd follows v1 group.js:732-813: `--list` is a substring check on the
// lowercased args (747); words split on `[,\s]+` (752, 784); a token containing
// the typed command name is refused (758-759); unban reports both buckets
// (798-811). The typed command is already lowercased by ingest.
func (d *Deps) banCmdCmd(isBan bool) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		usage := commandUsage("Matikan perintah tertentu di grup ini.", prefix+"bancmd <perintah>", prefix+"unbancmd <perintah>", prefix+"bancmd --list")
		if !isBan {
			usage = commandUsage("Aktifkan lagi perintah yang dimatikan.", prefix+"unbancmd <perintah>")
		}
		words := commandWords(env.RawArgs)
		if len(words) == 0 {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
		g, err := d.loadSettings(ctx, env.ChatJID)
		if err != nil {
			return err
		}
		banned := groups.BannedCmds(g)
		if isBan && strings.Contains(strings.ToLower(env.RawArgs), "--list") {
			rows := make([]string, 0, len(banned))
			for _, b := range banned {
				rows = append(rows, uiItem(b))
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				uiCard("Perintah yang Diblokir", rows...))
		}
		seen := make(map[string]bool, len(words))
		targets := make([]string, 0, len(words))
		skipped := make([]string, 0)
		for _, w := range words {
			t := strings.ToLower(strings.TrimPrefix(w, "."))
			if t == "" {
				continue
			}
			// v1 refuses any token containing the command's own name.
			if isBan && strings.Contains(t, strings.ToLower(env.Command)) {
				skipped = append(skipped, t)
				continue
			}
			if !seen[t] {
				seen[t] = true
				targets = append(targets, t)
			}
		}
		inList := make(map[string]bool, len(banned))
		for _, b := range banned {
			inList[strings.ToLower(b)] = true
		}
		if isBan {
			next := append([]string{}, banned...)
			added := make([]string, 0, len(targets))
			already := make([]string, 0)
			for _, t := range targets {
				if inList[t] {
					already = append(already, t)
					continue
				}
				inList[t] = true
				next = append(next, t)
				added = append(added, t)
			}
			if len(added) == 0 && len(skipped) == 0 {
				return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
					"command *"+strings.Join(already, ", ")+"* udah diblokir di grup ini.")
			}
			if len(added) > 0 {
				g.BannedCmdsJSON = groups.SetBannedCmds(next)
				if err := d.saveSettings(ctx, g); err != nil {
					return err
				}
				cc.MarkEffect()
			}
			parts := make([]string, 0, 4)
			if len(added) > 0 {
				parts = append(parts, "udah gua blokir *"+strings.Join(added, ", ")+"* di grup ini.")
			}
			if len(already) > 0 {
				parts = append(parts, uiItem(uiCommand(strings.Join(already, ", "))+" udah diblokir!"))
			}
			if len(skipped) > 0 {
				parts = append(parts, uiItem(uiCommand(strings.Join(skipped, ", "))+" ga bisa di blokir!"))
			}
			parts = append(parts, uiNote("fitur apa pun yang diblokir ga bakal bisa dipakai di grup ini."))
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, strings.Join(parts, "\n"))
		}
		removed := make([]string, 0, len(targets))
		notfound := make([]string, 0)
		for _, t := range targets {
			if inList[t] {
				removed = append(removed, t)
				delete(inList, t)
			} else {
				notfound = append(notfound, t)
			}
		}
		if len(removed) > 0 {
			drop := make(map[string]bool, len(removed))
			for _, t := range removed {
				drop[t] = true
			}
			next := make([]string, 0, len(banned))
			for _, b := range banned {
				if !drop[strings.ToLower(b)] {
					next = append(next, b)
				}
			}
			g.BannedCmdsJSON = groups.SetBannedCmds(next)
			if err := d.saveSettings(ctx, g); err != nil {
				return err
			}
			cc.MarkEffect()
		}
		parts := make([]string, 0, 2)
		if len(removed) > 0 {
			parts = append(parts, "udah gua buka blokir *"+strings.Join(removed, ", ")+"* di grup ini.")
		}
		if len(notfound) > 0 {
			parts = append(parts, uiItem(uiCommand(strings.Join(notfound, ", "))+" ga ada di daftar blokir!"))
		}
		if len(parts) == 0 {
			parts = append(parts, "ga ada command yang bisa gua buka blokirnya!")
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, strings.Join(parts, "\n"))
	}
}

// ── .setwelcome / .setleave — welcome/leave templates. ────────────────────

// setWelcomeCmd follows v1 group.js:1321-1393 + toolkit/func.js:485-487:
// exact type/tag whitelist, optional text, and a per-chat type that survives
// restarts. Only the text render path exists in Go; other v1 types are stored
// but explicitly refused at send time instead of falling back to text.
var welcomeTemplateTagRe = regexp.MustCompile(`<([^>]+)>`)

const (
	welcomeTypeText        = "text"
	welcomeTypeImage       = "image"
	welcomeTypeLinkPreview = "linkpreview"
	welcomeTypeOrder       = "order"
	welcomeTypeProduct     = "product"
)

func setWelcomeUsage(prefix string) string {
	return uiJoin(
		commandUsage("Atur pesan sambutan dan perpisahan.", prefix+"setwelcome <jenis> [teks]", prefix+"setleave <jenis> [teks]"),
		uiCard("Jenis Pesan",
			uiItem(uiCommand("text")+" · Teks saja"),
			uiItem(uiCommand("image")+" · Teks dengan foto"),
			uiItem(uiCommand("linkpreview")+" · Kartu tautan saluran"),
			uiItem(uiCommand("order")+" · Kartu pesanan"),
			uiItem(uiCommand("product")+" · Kartu produk"),
		),
		uiNote("Penanda yang bisa dipakai: <members>, <subject>, <desc>"),
	)
}

func (d *Deps) setWelcomeCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		usage := setWelcomeUsage(menuPrefix(env.Prefix))
		raw := strings.TrimSpace(env.RawArgs)
		fields := strings.Fields(raw)
		if len(fields) == 0 {
			return &dispatch.UsageError{Message: usage}
		}
		// v1 group.js:1360-1370 validates the first token case-sensitively.
		typeToken := fields[0]
		switch typeToken {
		case welcomeTypeText, welcomeTypeImage, welcomeTypeLinkPreview, welcomeTypeOrder, welcomeTypeProduct:
		default:
			return &dispatch.UsageError{Message: "jenis ga tersedia\n\n" + usage}
		}
		text := strings.TrimSpace(raw[len(fields[0]):])
		var badTags []string
		for _, m := range welcomeTemplateTagRe.FindAllStringSubmatch(text, -1) {
			switch m[1] {
			case "subject", "members", "desc":
			default:
				badTags = append(badTags, m[1])
			}
		}
		if len(badTags) > 0 {
			return &dispatch.UsageError{Message: "tag *" + strings.Join(badTags, ", ") + "* ga valid!\n\ntag yang tersedia:\n- subject\n- members\n- desc"}
		}
		g, err := d.loadSettings(ctx, env.ChatJID)
		if err != nil {
			return err
		}
		// The typed word carries the template (Args are the message text).
		isLeave := strings.EqualFold(env.Command, "setleave")
		if text != "" {
			if isLeave {
				g.LeaveText = text
			} else {
				g.WelcomeText = text
			}
		}
		if !isLeave {
			g.WelcomeEnabled = true
		}
		if err := d.saveSettings(ctx, g); err != nil {
			return err
		}
		if d.DB == nil {
			return fmt.Errorf("setwelcome: group features store unavailable")
		}
		if err := d.DB.SetGroupFeature(ctx, env.ChatJID, func(f *store.GroupFeatures) {
			if isLeave {
				f.LeaveType = typeToken
			} else {
				f.WelcomeType = typeToken
			}
		}); err != nil {
			return fmt.Errorf("setwelcome: save type: %w", err)
		}
		cc.MarkEffect()
		if typeToken == welcomeTypeText {
			label := "pesan sambutan"
			if isLeave {
				label = "pesan perpisahan"
			}
			if text == "" {
				return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
					"udah gua atur, "+label+"-nya teks biasa ya.")
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "udah gua simpan, isinya:\n\n"+text)
		}
		feature := "welcome"
		if isLeave {
			feature = "leave"
		}
		reply := "jenis " + uiCommand(typeToken) + " udah gua simpan. pesannya kekirim kalau " + uiCommand(menuPrefix(env.Prefix)+"on "+feature) + " udah nyala"
		switch typeToken {
		case welcomeTypeImage:
			reply += " dan fotonya bisa diambil"
		case welcomeTypeOrder, welcomeTypeProduct:
			reply += ", fotonya bisa diambil, dan nomor pemilik bot udah diatur"
		case welcomeTypeLinkPreview:
			reply += " dan saluran bot udah diatur"
		}
		reply += " ya."
		if text != "" {
			reply += "\n\nisinya:\n" + text
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, reply)
	}
}

// ── .tagall / .hidetag — mention every member (v1 group.js:452). ───────────

func (d *Deps) tagAllCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if d.GroupLister == nil {
			return &dispatch.UsageError{Message: "fitur grup belum nyala, bentar ya."}
		}
		if d.DB == nil {
			return &dispatch.UsageError{Message: "pengaturan grup belum siap."}
		}
		features, err := d.DB.GetGroupFeatures(ctx, env.ChatJID)
		if err != nil {
			return fmt.Errorf("tagall group features: %w", err)
		}
		if features.Antitagall {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "tagall ga boleh di sini ya.")
		}
		members, err := d.GroupLister.GroupMembers(ctx, env.ChatJID)
		if err != nil {
			return fmt.Errorf("tagall members: %w", err)
		}
		// Fakes/adapters may still hand back device suffixes or non-user JIDs;
		// the mention token, the ContextInfo target and the listed @name must be
		// the same canonical personal JID or the client leaves raw digits.
		members = mention.Targets(members)
		if len(members) == 0 {
			return &dispatch.UsageError{Message: "ga ada member yang bisa di-tag."}
		}
		q := strings.TrimSpace(env.RawArgs)
		// v1: "h" is a shorthand for hidetag, never tagall.
		hidetag := strings.EqualFold(env.Command, "hidetag") || strings.EqualFold(env.Command, "h")
		text := q
		if hidetag {
			// v1 cht.q falls back to the quoted text (utils.js:504); own args win.
			if text == "" {
				var hasMedia bool
				text, hasMedia = hidetagQuoteText(env)
				if text == "" {
					prefix := menuPrefix(env.Prefix)
					if hasMedia {
						return &dispatch.UsageError{Message: "Pesan yang dibales cuma media tanpa caption. Tulis teksnya setelah " + uiCommand(prefix+"h") + " atau bales pesan teks."}
					}
					return &dispatch.UsageError{Message: "Tulis teks setelah " + uiCommand(prefix+"h") + " atau bales pesan teks/caption yang mau dikirim."}
				}
				// Legacy @digits in an old quote must not inherit ping semantics
				// from this send's hidden target list.
				text = mention.Passive(text, ingest.MentionedJIDsOf(env.Quoted.RawQuoted))
			}
		} else {
			label := q
			if label == "" {
				label = "TAG ALL"
			}
			text = "`" + label + "`\n"
			for i, m := range members {
				token := mention.Token(m)
				if token == "" {
					token = mention.Label(m, "")
				}
				text += fmt.Sprintf("\n%d. %s", i+1, token)
			}
		}
		if err := d.GroupLister.SendMentions(ctx, env.ChatJID, env.MessageID, env.SenderJID, text, members); err != nil {
			return fmt.Errorf("tagall send: %w", err)
		}
		cc.MarkEffect()
		return nil
	}
}

// hidetagQuoteText returns the quoted message's own text or media caption for a
// bare .h/.hidetag. Only text the quote actually showed is relayed: button/list
// ids, protocol payloads and view-once/ephemeral content are refused (the
// shared privacy helper also covers a private nested quote).
func hidetagQuoteText(env ingest.Envelope) (text string, hasMedia bool) {
	q := env.Quoted
	if q == nil {
		return "", false
	}
	if q.RawQuoted != nil {
		if ingest.HasPrivateWrapper(q.RawQuoted) {
			return "", false
		}
		text, _ = ingest.ExtractText(q.RawQuoted)
		return strings.TrimSpace(text), q.Media.Kind != ingest.MediaNone
	}
	// A synthesized envelope (no raw leaf) may carry the already-extracted text.
	// Ingest never fills Text without RawQuoted, and the reaction path takes the
	// real text (not a button id), so this is safe to relay.
	return strings.TrimSpace(q.Text), q.Media.Kind != ingest.MediaNone
}

// ── .listgc / .listgroup — owner group list (v1 owner.js:2128). ─────────────

func (d *Deps) listGroupsCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if d.GroupLister == nil {
			return &dispatch.UsageError{Message: "fitur grup belum nyala, bentar ya."}
		}
		groups, err := d.GroupLister.ListGroups(ctx)
		if err != nil {
			if errors.Is(err, ErrGroupListRateLimited) {
				return errors.Join(&dispatch.UsageError{Message: "WhatsApp lagi batasi ambil daftar grup, bentar ya."}, err)
			}
			return fmt.Errorf("listgc: %w", err)
		}
		if len(groups) == 0 {
			return replyText(ctx, cc, "belum ikut grup apa pun.")
		}
		formatCreated := func(t time.Time) string {
			if t.IsZero() {
				return ""
			}
			return uiDate(t.In(wibZone).Format(time.RFC3339))
		}
		choices := make([]RhinAPIChoice, 0, len(groups))
		seen := make(map[string]int)
		fallback := make([]string, 0, len(groups)+1)
		fallback = append(fallback, uiFact("Total", fmt.Sprintf("%d grup", len(groups))))
		for _, gc := range groups {
			name := subjectOr(gc.Subject, "Grup tanpa nama")
			base := name
			seen[base]++
			if seen[base] > 1 {
				name = fmt.Sprintf("%s %d", name, seen[base])
			}
			created := formatCreated(gc.Created)
			rows := []string{uiFact("Nama", name)}
			if created != "" {
				rows = append(rows, uiFact("Dibuat", created))
			}
			fallback = append(fallback, uiItem(name))
			if created != "" {
				fallback = append(fallback, "  "+uiFact("Dibuat", created))
			}
			choices = append(choices, RhinAPIChoice{
				Title:  name,
				Detail: &RhinAPIDetail{Body: uiCard("Detail Grup", rows...)},
			})
		}
		return d.replyRecords(ctx, cc, "Daftar Grup", "Grup", choices, uiCard("Daftar Grup", fallback...))
	}
}

// ── .infogc / .infogroup — group metadata (v1 group.js:353). ────────────────

func (d *Deps) infoGroupCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if d.GroupLister == nil {
			return &dispatch.UsageError{Message: "fitur info grup belum nyala, bentar ya."}
		}
		target := env.ChatJID
		if len(env.Args) > 0 {
			target = strings.TrimSpace(env.Args[0])
		}
		rec, err := d.GroupLister.GroupInfo(ctx, target, env.SenderJID)
		if err != nil {
			return fmt.Errorf("infogc: %w", err)
		}
		adminRows := []string{"Belum ada data"}
		if len(rec.Admins) > 0 {
			adminRows = make([]string, 0, len(rec.Admins))
			for _, a := range rec.Admins {
				adminRows = append(adminRows, uiItem(groupIdentityOr(a, "anggota")))
			}
		}
		about := []string{uiFact("Nama", subjectOr(rec.Subject, "Grup tanpa nama"))}
		if topic := strings.TrimSpace(rec.Topic); topic != "" {
			about = append(about, uiFact("Deskripsi", topic))
		}
		about = append(about,
			uiFact("Jumlah anggota", uiMetric(fmt.Sprint(rec.Size))),
			uiFact("Pembuat grup", groupIdentityOr(rec.Owner, "Tidak diketahui")),
			uiFact("Dibuat pada", jakartaDateTime(rec.Created)),
			uiFact("Bot admin", yesNo(rec.IsBotAdmin)))
		text := uiJoin(
			uiCard("Informasi Grup", about...),
			uiCard("Pengaturan Grup",
				uiFact("Pengirim pesan", adminsOrEveryone(rec.Announce)),
				uiFact("Pengubah info grup", adminsOrEveryone(rec.Locked)),
			),
			uiCard("Daftar Admin", adminRows...),
		)
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, text)
	}
}

// ── .closetime / .opentime — one-shot and weekly group schedules (v1 group.js:1246).

func (d *Deps) scheduledOpenCloseCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		usage := "format durasinya belum bener. contoh: " + uiCommand(menuPrefix(env.Prefix)+"closetime 1 hari 2 jam 30 menit")
		if d.GroupsTransport == nil {
			return &dispatch.UsageError{Message: "fitur grup belum nyala, bentar ya."}
		}
		raw := strings.TrimSpace(env.RawArgs)
		action := "close"
		if strings.EqualFold(env.Command, "opentime") {
			action = "open"
		}
		nowMS := time.Now().UnixMilli()
		zone := store.DefaultGroupTimeZone
		loc := groups.LocationForTimeZone(zone)
		parts := strings.Fields(raw)
		if len(parts) > 0 {
			if hh, mm, valid := groups.ParseHHMM(parts[0]); valid {
				days, ok := scheduledWeekdays(parts[1:], time.UnixMilli(nowMS).In(loc))
				if !ok {
					return &dispatch.UsageError{Message: "nama hari ga valid. pakai senin-minggu, all, atau rentang senin-jumat."}
				}
				schedules := make([]store.GroupSchedule, 0, len(days))
				for _, day := range days {
					id, err := store.NewGroupScheduleID()
					if err != nil {
						return fmt.Errorf("group weekly schedule id: %w", err)
					}
					weekday, _ := groups.ParseWeekday(day)
					next := groups.NextWeeklyRun(time.Now(), weekday, hh, mm, loc)
					schedules = append(schedules, store.GroupSchedule{ScheduleID: id, GroupJID: env.ChatJID, Action: action, Kind: "weekly", TimeHHMM: parts[0], DaysJSON: "[\"" + day + "\"]", TimeZone: zone, NextRunAt: next.UnixMilli(), Status: "pending", CreatedAt: nowMS})
				}
				if err := d.DB.UpsertGroupSchedules(ctx, schedules); err != nil {
					return fmt.Errorf("group weekly schedule save: %w", err)
				}
				cc.MarkEffect()
				return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, fmt.Sprintf("jadwal %s grup tersimpan buat: %s pukul %s", map[string]string{"open": "buka", "close": "tutup"}[action], strings.Join(days, ", "), parts[0]))
			}
		}
		ms, ok := parseDuration(raw)
		if !ok {
			return &dispatch.UsageError{Message: usage}
		}
		id, err := store.NewGroupScheduleID()
		if err != nil {
			return fmt.Errorf("closetime id: %w", err)
		}
		// The stored hh:mm is a wall-clock time in TimeZone; deriving it from the
		// server's UTC clock shifted one-shot schedules by the zone offset.
		hhmm := time.UnixMilli(nowMS + ms).In(loc).Format("15:04")
		s := store.GroupSchedule{
			ScheduleID: id, GroupJID: env.ChatJID, Action: action, Kind: "once",
			TimeHHMM: hhmm, DaysJSON: "[]", TimeZone: store.DefaultGroupTimeZone,
			NextRunAt: nowMS + ms, Status: "pending", CreatedAt: nowMS,
		}
		if err := d.DB.UpsertGroupSchedule(ctx, s); err != nil {
			return fmt.Errorf("closetime save: %w", err)
		}
		cc.MarkEffect()
		label := map[string]string{"close": "ditutup", "open": "dibuka"}[action]
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			fmt.Sprintf("grup ini bakal %s dalam %s ya.", label, durationWords(time.Duration(ms)*time.Millisecond)))
	}
}

func scheduledWeekdays(parts []string, now time.Time) ([]string, bool) {
	if len(parts) == 0 {
		return []string{groups.WeekdayName(now.Weekday())}, true
	}
	if strings.EqualFold(parts[0], "all") {
		return []string{"minggu", "senin", "selasa", "rabu", "kamis", "jumat", "sabtu"}, true
	}
	if len(parts) == 1 && strings.Contains(parts[0], "-") {
		ends := strings.SplitN(parts[0], "-", 2)
		start, ok1 := groups.ParseWeekday(ends[0])
		end, ok2 := groups.ParseWeekday(ends[1])
		if !ok1 || !ok2 {
			return nil, false
		}
		order := []string{"minggu", "senin", "selasa", "rabu", "kamis", "jumat", "sabtu"}
		var out []string
		for i := int(start); ; i = (i + 1) % len(order) {
			out = append(out, order[i])
			if i == int(end) {
				break
			}
		}
		return out, true
	}
	var out []string
	seen := make(map[time.Weekday]bool, len(parts))
	for _, part := range parts {
		day, ok := groups.ParseWeekday(part)
		if !ok {
			return nil, false
		}
		if !seen[day] {
			seen[day] = true
			out = append(out, groups.WeekdayName(day))
		}
	}
	return out, len(out) > 0
}

// ── .leave — bot leaves the group (v1 owner.js:2035, OwnerOnly). ───────────

func (d *Deps) leaveCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if d.GroupLister == nil {
			return &dispatch.UsageError{Message: "fitur grup belum nyala, bentar ya."}
		}
		if !env.IsGroup {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "ini cuma buat di dalam grup ya.")
		}
		if err := d.GroupLister.LeaveGroup(ctx, env.ChatJID); err != nil {
			return fmt.Errorf("leave group: %w", err)
		}
		cc.MarkEffect()
		return nil
	}
}

// ── .schedule — persisted message/open-close schedules (v1 group.js:918). ───

func scheduleUsage(prefix, cmd string) string {
	return uiJoin(
		commandUsage("Jadwalkan pesan atau buka-tutup grup.",
			prefix+cmd+" add <pesan>|<aksi>|<jam>,<zona waktu>",
			prefix+cmd+" delete <hari atau jam>",
			prefix+cmd+" list",
			prefix+cmd+" info"),
		uiCard("Aksi",
			uiItem(uiCommand("tutup")+" · Hanya admin yang bisa kirim pesan"),
			uiItem(uiCommand("buka")+" · Semua anggota bisa kirim pesan"),
			uiItem(uiCommand("none")+" · Kirim pesan saja"),
		),
		uiNote("Contoh: "+uiCommand(prefix+cmd+" add Hai, grup ditutup ya|tutup|22:00,Asia/Jakarta")),
	)
}

func (d *Deps) scheduleCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		args := env.Args
		if len(args) == 0 {
			return &dispatch.UsageError{Message: scheduleUsage(menuPrefix(env.Prefix), env.Command)}
		}
		kind := strings.ToLower(args[0])
		q := strings.TrimSpace(env.RawArgs[len(args[0]):])
		switch kind {
		case "add":
			return d.scheduleAdd(ctx, cc, q)
		case "delete":
			return d.scheduleDelete(ctx, cc, q)
		case "list":
			return d.scheduleList(ctx, cc)
		case "info":
			return d.scheduleInfo(ctx, cc)
		default:
			return &dispatch.UsageError{Message: scheduleUsage(menuPrefix(env.Prefix), env.Command)}
		}
	}
}

// scheduleAdd parses "msg|action|hh:mm,Zone" (v1 group.js:1030) and persists a
// weekly (day-anchored) or daily schedule with a resolved next_run_at.
func (d *Deps) scheduleAdd(ctx context.Context, cc *dispatch.CommandContext, q string) error {
	env := cc.Envelope
	usage := scheduleUsage(menuPrefix(env.Prefix), env.Command)
	fields := strings.SplitN(q, "|", 3)
	if len(fields) != 3 || !strings.Contains(fields[2], ",") {
		return &dispatch.UsageError{Message: usage}
	}
	msg := strings.TrimSpace(fields[0])
	action, ok := groups.ScheduleAction(fields[1])
	if !ok {
		return &dispatch.UsageError{Message: "aksi ga tersedia, cek lagi ya!\n\n" + usage}
	}
	timePart, zone := splitOnce(fields[2], ",")
	zone = strings.TrimSpace(zone)
	if zone == "" {
		return &dispatch.UsageError{Message: "*sertakan zona waktunya!*\n\n" + usage}
	}
	if !groups.ValidTimeZone(zone) {
		return &dispatch.UsageError{Message: "*zona waktu ga valid, cek lagi ya!*\n\n" + usage}
	}
	hh, mm, ok := groups.ParseHHMM(timePart)
	if !ok {
		return &dispatch.UsageError{Message: "*jam ga valid!*\n\n" + usage}
	}
	// Duplicate time guard (v1 group.js:1052).
	existing, err := d.DB.ListGroupSchedules(ctx, env.ChatJID)
	if err != nil {
		return fmt.Errorf("schedule list: %w", err)
	}
	for _, s := range existing {
		if s.Kind == "daily" && s.TimeHHMM == timePart {
			return &dispatch.UsageError{Message: "*jadwal jam " + timePart + " udah ada, pakai jam lain!*"}
		}
	}
	loc := groups.LocationForTimeZone(zone)
	now := time.Now()
	next := groups.NextDailyRun(now, hh, mm, loc)
	id, err := store.NewGroupScheduleID()
	if err != nil {
		return fmt.Errorf("schedule id: %w", err)
	}
	s := store.GroupSchedule{
		ScheduleID: id, GroupJID: env.ChatJID, Message: msg, Action: action, Kind: "daily",
		TimeHHMM: timePart, DaysJSON: "[]", TimeZone: zone,
		NextRunAt: next.UnixMilli(), Status: "pending", CreatedAt: now.UnixMilli(),
	}
	if err := d.DB.UpsertGroupSchedule(ctx, s); err != nil {
		return fmt.Errorf("schedule save: %w", err)
	}
	cc.MarkEffect()
	remH := int(next.Sub(now).Hours())
	remM := int(next.Sub(now).Minutes()) % 60
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, uiJoin(
		uiCard("Jadwal Ditambahkan",
			uiFact("Waktu", timePart+", "+zone),
			uiFact("Aksi", groupScheduleActionLabel(action)),
			uiFact("Pesan", msg),
		),
		uiNote(fmt.Sprintf("%d jam %d menit lagi", remH, remM)),
	))
}

func (d *Deps) scheduleDelete(ctx context.Context, cc *dispatch.CommandContext, q string) error {
	env := cc.Envelope
	if fields := strings.Fields(q); len(fields) > 0 && !strings.Contains(fields[0], ":") {
		dayFields := fields
		action := ""
		if len(fields) > 1 {
			token := strings.ToLower(fields[len(fields)-1])
			if strings.Contains(token, "open") || strings.Contains(token, "buka") || strings.Contains(token, "close") || strings.Contains(token, "tutup") {
				if strings.Contains(token, "open") || strings.Contains(token, "buka") {
					action = "open"
				} else {
					action = "close"
				}
				dayFields = fields[:len(fields)-1]
			}
		}
		days, ok := scheduledWeekdays(dayFields, time.Now())
		if !ok {
			return &dispatch.UsageError{Message: "nama hari ga valid."}
		}
		n, err := d.DB.DeleteWeeklyGroupSchedules(ctx, env.ChatJID, days, action)
		if err != nil {
			return fmt.Errorf("weekly schedule delete: %w", err)
		}
		if n == 0 {
			return &dispatch.UsageError{Message: "ga ada jadwal yang cocok buat dihapus."}
		}
		cc.MarkEffect()
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, fmt.Sprintf("*%d jadwal* udah gua hapus.", n))
	}
	if _, _, ok := groups.ParseHHMM(q); !ok {
		return &dispatch.UsageError{Message: "*jam ga valid!*\n\n" + scheduleUsage(menuPrefix(env.Prefix), env.Command)}
	}
	n, err := d.DB.DeleteGroupScheduleByTime(ctx, env.ChatJID, strings.TrimSpace(q))
	if err != nil {
		return fmt.Errorf("schedule delete: %w", err)
	}
	if n == 0 {
		return &dispatch.UsageError{Message: "jadwal jam itu ga ketemu nih."}
	}
	cc.MarkEffect()
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
		fmt.Sprintf("jadwal jam %s udah gua hapus ya.", strings.TrimSpace(q)))
}

func (d *Deps) scheduleList(ctx context.Context, cc *dispatch.CommandContext) error {
	env := cc.Envelope
	rows, err := d.DB.ListGroupSchedules(ctx, env.ChatJID)
	if err != nil {
		return fmt.Errorf("schedule list: %w", err)
	}
	now := time.Now()
	choices := make([]RhinAPIChoice, 0, len(rows))
	var items []string
	for _, s := range rows {
		if s.Kind != "daily" {
			continue
		}
		next := nextGroupScheduleRun(s, now)
		hours, minutes := scheduleCountdownHM(now, next)
		actionLabel := groupScheduleActionLabel(s.Action)
		detailRows := []string{
			uiFact("Waktu", s.TimeHHMM+", "+s.TimeZone),
			uiFact("Aksi", actionLabel),
			uiFact("Pesan", s.Message),
		}
		fallbackRows := append(append([]string(nil), detailRows...), uiNote(fmt.Sprintf("%d jam %d menit lagi", hours, minutes)))
		items = append(items,
			uiItem(uiCommand(s.TimeHHMM+", "+s.TimeZone)+" · "+actionLabel),
			"  "+uiFact("Pesan", s.Message),
			"  "+uiNote(fmt.Sprintf("%d jam %d menit lagi", hours, minutes)),
		)
		choices = append(choices, RhinAPIChoice{
			Title:  fmt.Sprintf("%s · %s", s.TimeHHMM, actionLabel),
			Detail: &RhinAPIDetail{Body: uiCard("Jadwal Harian", fallbackRows...)},
		})
	}
	if len(choices) == 0 {
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "ga ada jadwal aktif di sini.")
	}
	return d.replyRecords(ctx, cc, "Daftar Jadwal", "Jadwal", choices, uiCard("Daftar Jadwal", items...))
}

func (d *Deps) scheduleInfo(ctx context.Context, cc *dispatch.CommandContext) error {
	env := cc.Envelope
	rows, err := d.DB.ListGroupSchedules(ctx, env.ChatJID)
	if err != nil {
		return fmt.Errorf("schedule info: %w", err)
	}
	now := time.Now()
	groupRows := make([]store.GroupSchedule, 0, len(rows))
	for _, row := range rows {
		if row.Kind == "weekly" || row.Kind == "once" {
			groupRows = append(groupRows, row)
		}
	}
	if len(groupRows) == 0 {
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "ga ada jadwal aktif di sini.")
	}
	var weekly []string
	var soon time.Time
	var soonAction string
	for _, day := range []string{"minggu", "senin", "selasa", "rabu", "kamis", "jumat", "sabtu"} {
		var opens, closes []string
		for i := range groupRows {
			s := &groupRows[i]
			if s.Kind != "weekly" || !scheduleHasWeekday(s.DaysJSON, day) {
				continue
			}
			entry := s.TimeHHMM
			if strings.TrimSpace(s.TimeZone) != "" {
				entry += " (" + s.TimeZone + ")"
			}
			switch s.Action {
			case "open":
				opens = append(opens, entry)
			case "close":
				closes = append(closes, entry)
			}
			if next := nextGroupScheduleRun(*s, now); soon.IsZero() || next.Before(soon) {
				soon, soonAction = next, s.Action
			}
		}
		if len(opens)+len(closes) > 0 {
			weekly = append(weekly, uiItem(strings.ToUpper(day[:1])+day[1:]))
			if len(opens) > 0 {
				weekly = append(weekly, "  buka: "+strings.Join(opens, ", "))
			}
			if len(closes) > 0 {
				weekly = append(weekly, "  tutup: "+strings.Join(closes, ", "))
			}
		}
	}
	var once []string
	for i := range groupRows {
		if groupRows[i].Kind == "once" {
			verb := map[string]string{"open": "Buka", "close": "Tutup", "none": "Jalankan"}[groupRows[i].Action]
			once = append(once, uiItem(verb+" dalam "+scheduleCountdown(now, time.UnixMilli(groupRows[i].NextRunAt))))
			next := time.UnixMilli(groupRows[i].NextRunAt)
			if soon.IsZero() || next.Before(soon) {
				soon, soonAction = next, groupRows[i].Action
			}
		}
	}
	if soon.IsZero() {
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "ga ada jadwal aktif di sini.")
	}
	verb := map[string]string{"open": "dibuka", "close": "ditutup", "none": "dijalankan"}[soonAction]
	var blocks []string
	if len(weekly) > 0 {
		blocks = append(blocks, uiCard("Jadwal Mingguan", weekly...))
	}
	if len(once) > 0 {
		blocks = append(blocks, uiCard("Jadwal Sekali", once...))
	}
	blocks = append(blocks, uiNote("Grup akan "+verb+" dalam "+scheduleCountdown(now, soon)+"."))
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, uiJoin(blocks...))
}

func groupScheduleActionLabel(action string) string {
	switch action {
	case "open":
		return "Buka"
	case "close":
		return "Tutup"
	case "none":
		return "Jalankan"
	default:
		return action
	}
}

func nextGroupScheduleRun(s store.GroupSchedule, now time.Time) time.Time {
	loc := groups.LocationForTimeZone(s.TimeZone)
	hh, mm, ok := groups.ParseHHMM(s.TimeHHMM)
	if !ok {
		return time.UnixMilli(s.NextRunAt)
	}
	if s.Kind == "weekly" {
		var days []string
		if json.Unmarshal([]byte(s.DaysJSON), &days) == nil && len(days) > 0 {
			if wd, ok := groups.ParseWeekday(days[0]); ok {
				return groups.NextWeeklyRun(now, wd, hh, mm, loc)
			}
		}
	}
	return groups.NextDailyRun(now, hh, mm, loc)
}

func scheduleHasWeekday(raw, day string) bool {
	var days []string
	if json.Unmarshal([]byte(raw), &days) != nil {
		return false
	}
	for _, d := range days {
		if d == day {
			return true
		}
	}
	return false
}

func scheduleCountdownHM(now, end time.Time) (int, int) {
	d := max(time.Duration(0), end.Sub(now))
	return int(d.Hours()), int(d.Minutes()) % 60
}

func scheduleCountdown(now, end time.Time) string {
	return durationWords(max(time.Duration(0), end.Sub(now)))
}

// ── .afk — away marker (v1 group.js:818). ──────────────────────────────────

func (d *Deps) afkCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		reason := strings.TrimSpace(env.RawArgs)
		if reason == "" {
			reason = "ga diketahui"
		}
		if err := groups.ValidateAFKReason(reason, env.URLs, env.MentionedJIDs); err != nil {
			return &dispatch.UsageError{Message: err.Error()}
		}
		nowMS := time.Now().UnixMilli()
		if err := d.DB.SetAFK(ctx, env.SenderJID, reason, nowMS); err != nil {
			return fmt.Errorf("afk save: %w", err)
		}
		target := AFKMentionTarget(env)
		name := AFKDisplayName(target, env.PushName)
		when := jakartaDateTime(time.UnixMilli(nowMS))
		// Native mention of the original sender (v1 group.js:836-840 passes
		// mentions:[sender]); the @token and the ContextInfo target share one
		// canonical form so the client resolves it to a name instead of digits.
		if target != "" && d.GroupLister != nil {
			text := afkSetNotice(name, mention.Token(target), reason, when)
			if err := d.GroupLister.SendMentions(ctx, env.ChatJID, env.MessageID, env.SenderJID, text, []string{target}); err != nil {
				return err
			}
			cc.MarkEffect()
			return nil
		}
		// No mention surface: show the readable name only, never a fake @handle
		// the client cannot resolve.
		if err := cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			afkSetNotice(name, "", reason, when)); err != nil {
			return err
		}
		cc.MarkEffect()
		return nil
	}
}

// afkSetNotice renders the AFK confirmation. name is an optional sanitized
// PushName; token is the shared mention token ("@user", empty in the plain
// fallback), never assembled here.
func afkSetNotice(name, token, reason, when string) string {
	head := "Sekarang *AFK!*"
	switch {
	case name != "" && token != "":
		head = name + " (" + token + ") Sekarang *AFK!*"
	case token != "":
		head = token + " Sekarang *AFK!*"
	case name != "":
		head = name + " Sekarang *AFK!*"
	}
	return head + "\n\n- *Alasan*: " + reason + "\n- *Waktu*: " + when
}

// AFKMentionTarget resolves the canonical native mention target for the
// envelope sender: the original group wire address (PN or LID), device suffix
// stripped; a DM uses SenderJID. Empty when the address is not a personal JID.
func AFKMentionTarget(env ingest.Envelope) string {
	raw := env.SenderJID
	if env.IsGroup && strings.TrimSpace(env.SenderAddress) != "" {
		raw = env.SenderAddress
	}
	return mention.Canonical(raw)
}

// AFKDisplayName sanitizes a PushName for one AFK notice: no control chars, no
// '@' (a second mention-looking token), collapsed spaces, bounded length.
func AFKDisplayName(target, raw string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case r < 0x20 || r == 0x7f:
			return -1
		}
		return r
	}, raw)
	name := strings.Join(strings.Fields(cleaned), " ")
	if mention.Label(target, name) != name {
		return ""
	}
	return clampRunes(name, 40)
}

// AFKBackNotice renders v1's afkBack line (locale id.js:507-508) with an
// optional readable name. token is the shared mention token ("@user"); empty
// means the plain fallback, which never prints a fake @handle.
func AFKBackNotice(name, token, duration string) string {
	switch {
	case name != "" && token != "":
		return name + " (" + token + ") balik lagi abis afk selama " + duration
	case token != "":
		return groups.AFKBackText(token, duration)
	case name != "":
		return name + " balik lagi abis afk selama " + duration
	default:
		return "balik lagi abis afk selama " + duration
	}
}

// groupIdentityOr renders one group identity, falling back when it has none.
func groupIdentityOr(jid, fallback string) string {
	if s := groupIdentityDisplay(jid); s != "" {
		return s
	}
	return fallback
}

// groupIdentityDisplay renders one group identity without a raw LID: a phone
// JID stays masked (never a mention), anything else uses the shared neutral
// label. Empty input renders empty.
func groupIdentityDisplay(jid string) string {
	if strings.TrimSpace(jid) == "" {
		return ""
	}
	if strings.HasSuffix(strings.ToLower(jid), "@s.whatsapp.net") {
		return maskJIDUser(jid)
	}
	return mention.Label(jid, "")
}

// jakartaDateTime renders a user-facing timestamp in the schedule zone (WIB)
// with an explicit label; zero stays "-". Logs/protocol stamps stay UTC.
func jakartaDateTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return uiDate(t.UTC().Format(time.RFC3339))
}

// splitOnce splits s on the first sep.
func splitOnce(s, sep string) (string, string) {
	if i := strings.Index(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):]
	}
	return s, ""
}

// jidUser returns the user part of a JID with any device suffix stripped
// ("628xxx:14@s.whatsapp.net" → "628xxx"); invalid labels pass through.
func jidUser(jid string) string {
	if p := credits.SplitJIDParts(jid); p.User != "" {
		return p.User
	}
	return jid
}

func jidUserOr(jid, fallback string) string {
	if jid == "" {
		return fallback
	}
	return jidUser(jid)
}

func subjectOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func adminsOrEveryone(adminsOnly bool) string {
	if adminsOnly {
		return "Hanya admin"
	}
	return "Semua anggota"
}

func yesNo(b bool) string {
	if b {
		return "Ya"
	}
	return "Tidak"
}

// parseDuration parses v1 parseTimeString input ("1 hari 2 jam 30 menit",
// "10m", "1h") into milliseconds. Only the units v1 recognized are accepted;
// an unrecognized/empty string returns ok=false. (v1 func.js:675.)
func parseDuration(s string) (int64, bool) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0, false
	}
	units := map[string]int64{
		"s": 1000, "second": 1000, "seconds": 1000, "detik": 1000,
		"m": 60000, "minute": 60000, "minutes": 60000, "menit": 60000,
		"h": 3600000, "hour": 3600000, "hours": 3600000, "jam": 3600000,
		"d": 86400000, "day": 86400000, "days": 86400000, "hari": 86400000,
		"w": 604800000, "week": 604800000, "weeks": 604800000, "minggu": 604800000,
		"mo": 2592000000, "month": 2592000000, "bulan": 2592000000,
		"y": 31536000000, "year": 31536000000, "tahun": 31536000000,
	}
	var total int64
	found := false
	for i := 0; i < len(s); {
		// skip non-digit separators
		for i < len(s) && (s[i] < '0' || s[i] > '9') {
			i++
		}
		if i >= len(s) {
			break
		}
		n := int64(0)
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			n = n*10 + int64(s[i]-'0')
			i++
		}
		for i < len(s) && s[i] == ' ' {
			i++
		}
		j := i
		for j < len(s) && s[j] >= 'a' && s[j] <= 'z' {
			j++
		}
		unit := s[i:j]
		i = j
		mult, ok := units[unit]
		if !ok {
			return 0, false
		}
		total += n * mult
		found = true
	}
	if !found {
		return 0, false
	}
	return total, true
}
