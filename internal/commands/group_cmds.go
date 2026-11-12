// group_cmds.go — Milestone M6: group & admin command family. All commands
// declare GroupOnly (a private DM can never manage a group), and every
// enforcement action additionally requires AdminOnly (+ BotAdminRequired for
// the mutations that need the bot to hold admin).
package commands

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
)

func registerGroupCommands(reg *dispatch.Registry, deps *Deps) error {
	specs := []dispatch.RouteSpec{
		{Name: "group", Aliases: []string{"resetlink", "open", "close", "linkgc", "setppgc"},
			Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true,
			Description: "Managemen grup (link/open/close)",
			Handler:     deps.groupCmd()},
		{Name: "kick", Aliases: []string{"add"},
			Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true,
			Description: "Kick/tambah member",
			Handler:     deps.kickCmd()},
		{Name: "promote", Aliases: []string{"demote"},
			Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true,
			Description: "Promote/demote admin",
			Handler:     deps.promoteCmd()},
		{Name: "on", Aliases: []string{"off"},
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Aktif/aktif-kan fitur grup (welcome/antilink/…)",
			Handler:     deps.onOffCmd()},
		{Name: "antilink",
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Anti-link on/off/kick",
			Handler:     deps.antilinkCmd()},
		{Name: "antibot",
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Deteksi akun bot on/off",
			Handler:     deps.boolToggleCmd(func(g *store.GroupSettings, on bool) { g.AntibotEnabled = on })},
		{Name: "antitoxic",
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Filter kata toxic on/off",
			Handler:     deps.boolToggleCmd(func(g *store.GroupSettings, on bool) { g.AntitoxicEnabled = on })},
		{Name: "bancmd",
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Blokir command di grup",
			Handler:     deps.banCmdCmd(true)},
		{Name: "unbancmd",
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Buka blokir command",
			Handler:     deps.banCmdCmd(false)},
		{Name: "setwelcome", Aliases: []string{"setleave"},
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Template welcome/leave (type+text)",
			Handler:     deps.setWelcomeCmd()},
		{Name: "tagall", Aliases: []string{"tag", "hidetag", "h"},
			Category: "group", GroupOnly: true, AdminOnly: true,
			Description: "Tag semua member (hidetag: tanpa list nama)",
			Handler:     deps.tagAllCmd()},
		{Name: "listgc", Aliases: []string{"listgroup"},
			Category: "group", OwnerOnly: true,
			Description: "Daftar grup yang bot ikuti",
			Handler:     deps.listGroupsCmd()},
		{Name: "infogc", Aliases: []string{"infogroup"},
			Category: "group", GroupOnly: true,
			Description: "Info grup (member, admin, pengaturan)",
			Handler:     deps.infoGroupCmd()},
		{Name: "closetime", Aliases: []string{"opentime"},
			Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true,
			Description: "Jadwal tutup/buka grup (durasi)",
			Handler:     deps.scheduledOpenCloseCmd()},
		{Name: "leave", Aliases: []string{"keluar"},
			Category: "group", OwnerOnly: true,
			Description: "Bot keluar dari grup",
			Handler:     deps.leaveCmd()},
		{Name: "schedule", Aliases: []string{"schedules"},
			Category: "group", GroupOnly: true, AdminOnly: true, BotAdminRequired: true,
			Description: "Jadwal pesan & buka/tutup grup (add/list/delete/info)",
			Handler:     deps.scheduleCmd()},
		{Name: "afk",
			Category: "group", GroupOnly: true,
			Description: "Tandai sedang AFK dengan alasan",
			Handler:     deps.afkCmd()},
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

// ── .group (resetlink, open, close, linkgc, setppgc) ───────────────────────

func (d *Deps) groupCmd() dispatch.HandlerFunc {
	const usage = "👥 `.group <resetlink|open|close|linkgc>`"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		sub := "linkgc"
		if len(env.Args) > 0 {
			sub = strings.ToLower(env.Args[0])
		}
		if d.GroupsTransport == nil {
			_ = cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "adapter grup belum siap — sub-command grup butuh koneksi WA aktif 🤖")
			return nil
		}
		switch sub {
		case "resetlink":
			link, err := d.GroupsTransport.GroupInviteLink(ctx, env.ChatJID, true)
			if err != nil {
				return fmt.Errorf("group resetlink: %w", err)
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "🔗 Link baru: "+link)
		case "open":
			if err := d.GroupsTransport.GroupSetOpen(ctx, env.ChatJID, false); err != nil {
				return fmt.Errorf("group open: %w", err)
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "🔓 grup dibuka")
		case "close":
			if err := d.GroupsTransport.GroupSetOpen(ctx, env.ChatJID, true); err != nil {
				return fmt.Errorf("group close: %w", err)
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "🔒 grup ditutup")
		case "linkgc", "link":
			link, err := d.GroupsTransport.GroupInviteLink(ctx, env.ChatJID, false)
			if err != nil {
				return fmt.Errorf("group linkgc: %w", err)
			}
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "🔗 "+link)
		default:
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
	}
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
	const usage = "🦶 `.kick @user` / `.add @user` atau reply pesannya"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		target := targetMemberJID(cc)
		if target == "" {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
		if d.GroupsTransport == nil {
			_ = cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "adapter grup belum siap — .kick butuh koneksi WA aktif 🤖")
			return nil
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
		if add {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "✅ udah ditambahin ke grup")
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "✅ udah dikeluarin dari grup")
	}
}

// ── .promote (demote) ──────────────────────────────────────────────────────

func (d *Deps) promoteCmd() dispatch.HandlerFunc {
	const usage = "🛡️ `.promote @user` / `.demote @user` atau reply pesannya"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		target := targetMemberJID(cc)
		if target == "" {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
		if d.GroupsTransport == nil {
			_ = cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "adapter grup belum siap — .promote butuh koneksi WA aktif 🤖")
			return nil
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
		if demote {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "✅ demote sukses")
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "✅ promote sukses")
	}
}

// ── .on / .off — master fitur grup (v1 group.js:484-605). ───────────────────

// featureListText renders the v1 available-actions hint (group.js:516).
func featureListText(prefix, cmd string) string {
	tokens := make([]string, 0, len(groups.FeatureActions))
	for _, f := range groups.FeatureActions {
		tokens = append(tokens, f.Name)
	}
	return "Opsi yang tersedia:\n\n- " + strings.Join(tokens, "\n- ") +
		"\n\n> Contoh:\n> " + prefix + cmd + " welcome"
}

func (d *Deps) onOffCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		pole := "on"
		if strings.EqualFold(env.Command, "off") {
			pole = "off"
		}
		if len(env.Args) == 0 {
			return &dispatch.UsageError{Message: featureListText(env.Prefix, env.Command)}
		}
		turnOn := pole == "on"
		token := strings.ToLower(env.Args[0])
		// antilink is mode-driven (delete/kick/off), not a plain bool; its
		// on/off rides the legacy antilink_mode scalar so old readers agree.
		if token == "antilink" {
			return d.setAntilinkFeature(ctx, cc, turnOn)
		}
		if _, ok := groups.KnownFeature(token); !ok {
			return &dispatch.UsageError{Message: featureListText(env.Prefix, env.Command)}
		}
		// No ghost toggles: a feature whose consumer is not ported refuses the
		// toggle instead of reporting a success nothing acts on.
		if act, _ := groups.KnownFeature(token); !act.Wired {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				"fitur *"+token+"* belum tersedia di versi ini 🙏")
		}
		cur, err := d.DB.GetGroupFeatures(ctx, env.ChatJID)
		if err != nil {
			return fmt.Errorf("on/off read: %w", err)
		}
		already := groups.FeatureEnabled(cur, token)
		if turnOn && already {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "*"+token+"* sudah aktif disini!")
		}
		if !turnOn && !already {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "*"+token+"* sudah non-aktif disini!")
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
		// v1 wording: "Aktif: *welcome*" / "Nonaktif: *welcome*".
		label := "Nonaktif"
		if turnOn {
			label = "Aktif"
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			fmt.Sprintf("%s: *%s*", label, token))
	}
}

// setAntilinkFeature flips the antilink mode scalar from `.on/.off antilink`.
func (d *Deps) setAntilinkFeature(ctx context.Context, cc *dispatch.CommandContext, turnOn bool) error {
	env := cc.Envelope
	g, err := d.loadSettings(ctx, env.ChatJID)
	if err != nil {
		return err
	}
	if turnOn {
		g.AntilinkMode = groups.AntilinkDelete
	} else {
		g.AntilinkMode = groups.AntilinkOff
	}
	g.UpdatedAt = 0 // store stamps it
	if err := d.saveSettings(ctx, g); err != nil {
		return err
	}
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
		fmt.Sprintf("%s: *antilink*", map[bool]string{true: "Aktif", false: "Nonaktif"}[turnOn]))
}

// ── .antilink — explicit on/off/kick mode. ─────────────────────────────────

func (d *Deps) antilinkCmd() dispatch.HandlerFunc {
	const usage = "🔗 `.antilink <on|off|kick>`"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		mode := "off"
		if len(env.Args) > 0 {
			mode = strings.ToLower(env.Args[0])
		}
		switch mode {
		case "on", "delete":
			mode = groups.AntilinkDelete
		case "kick":
			mode = groups.AntilinkKick
		case "off":
			mode = groups.AntilinkOff
		default:
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
		g, err := d.loadSettings(ctx, env.ChatJID)
		if err != nil {
			return err
		}
		g.AntilinkMode = mode
		if err := d.saveSettings(ctx, g); err != nil {
			return err
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, fmt.Sprintf("✅ antilink mode: *%s*", mode))
	}
}

// ── .antibot / .antitoxic — direct bool setting. ───────────────────────────

func (d *Deps) boolToggleCmd(apply func(*store.GroupSettings, bool)) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		on := len(env.Args) > 0 && strings.EqualFold(env.Args[0], "on")
		g, err := d.loadSettings(ctx, env.ChatJID)
		if err != nil {
			return err
		}
		apply(&g, on)
		if err := d.saveSettings(ctx, g); err != nil {
			return err
		}
		state := "OFF"
		if on {
			state = "ON"
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, fmt.Sprintf("✅ *%s* sekarang *%s*", env.Command, state))
	}
}

// ── .bancmd / .unbancmd — banned_cmds_json list. ─────────────────────────

func (d *Deps) banCmdCmd(isBan bool) dispatch.HandlerFunc {
	const usage = "🚫 `.bancmd <cmd>` / `.unbancmd <cmd>`"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if len(env.Args) == 0 {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
		target := strings.TrimPrefix(strings.ToLower(env.Args[0]), ".")
		g, err := d.loadSettings(ctx, env.ChatJID)
		if err != nil {
			return err
		}
		banned := groups.BannedCmds(g)
		next := make([]string, 0, len(banned)+1)
		found := false
		for _, b := range banned {
			if strings.EqualFold(b, target) {
				found = true
				continue
			}
			next = append(next, b)
		}
		if isBan {
			if found {
				return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "command *"+target+"* udah diblokir di grup ini 🙂")
			}
			next = append(next, target)
		} else if !found {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "command *"+target+"* emang ga diblokir di grup ini 🤷")
		}
		g.BannedCmdsJSON = groups.SetBannedCmds(next)
		if err := d.saveSettings(ctx, g); err != nil {
			return err
		}
		if isBan {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "✅ command *"+target+"* diblokir di grup ini")
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "✅ blokir command *"+target+"* dibuka")
	}
}

// ── .setwelcome / .setleave — welcome/leave templates. ────────────────────

func (d *Deps) setWelcomeCmd() dispatch.HandlerFunc {
	const usage = "👋 `.setwelcome <teks>` / `.setleave <teks>` (reply milestones: @user di ganti ke mention)"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		text := strings.TrimSpace(env.RawArgs)
		if text == "" {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
		g, err := d.loadSettings(ctx, env.ChatJID)
		if err != nil {
			return err
		}
		// The typed word carries the template (Args are the message text).
		isLeave := strings.EqualFold(env.Command, "setleave")
		if isLeave {
			g.LeaveText = text
		} else {
			g.WelcomeText = text
			g.WelcomeEnabled = true
		}
		if err := d.saveSettings(ctx, g); err != nil {
			return err
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "✅ template tersimpan, preview:\n"+text)
	}
}

// ── .tagall / .hidetag — mention every member (v1 group.js:452). ───────────

func (d *Deps) tagAllCmd() dispatch.HandlerFunc {
	const usage = "📣 `.tagall <teks>` / `.hidetag <teks>`"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if d.GroupLister == nil {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "adapter grup belum siap — butuh koneksi WA aktif 🤖")
		}
		members, err := d.GroupLister.GroupMembers(ctx, env.ChatJID)
		if err != nil {
			return fmt.Errorf("tagall members: %w", err)
		}
		if len(members) == 0 {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "ga ada member yang bisa di-tag 🤔")
		}
		q := strings.TrimSpace(env.RawArgs)
		// v1: "h" is a shorthand for hidetag, never tagall.
		hidetag := strings.EqualFold(env.Command, "hidetag") || strings.EqualFold(env.Command, "h")
		text := q
		if !hidetag {
			label := q
			if label == "" {
				label = "TAG ALL"
			}
			text = "`" + label + "`\n"
			for i, m := range members {
				text += fmt.Sprintf("\n%d. @%s", i+1, jidUser(m))
			}
		}
		if err := d.GroupLister.SendMentions(ctx, env.ChatJID, env.MessageID, env.SenderJID, text, members); err != nil {
			return fmt.Errorf("tagall send: %w", err)
		}
		return nil
	}
}

// ── .listgc / .listgroup — owner group list (v1 owner.js:2128). ─────────────

func (d *Deps) listGroupsCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if d.GroupLister == nil {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "adapter grup belum siap — butuh koneksi WA aktif 🤖")
		}
		groups, err := d.GroupLister.ListGroups(ctx)
		if err != nil {
			return fmt.Errorf("listgc: %w", err)
		}
		g := "*LIST GROUP*\n"
		for i, gc := range groups {
			name := gc.Subject
			if name == "" {
				name = gc.JID
			}
			g += fmt.Sprintf("\n%d. %s\n   %s", i+1, name, gc.JID)
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, g)
	}
}

// ── .infogc / .infogroup — group metadata (v1 group.js:353). ────────────────

func (d *Deps) infoGroupCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if d.GroupLister == nil {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "adapter grup belum siap — butuh koneksi WA aktif 🤖")
		}
		target := env.ChatJID
		if len(env.Args) > 0 {
			target = strings.TrimSpace(env.Args[0])
		}
		rec, err := d.GroupLister.GroupInfo(ctx, target, env.SenderJID)
		if err != nil {
			return fmt.Errorf("infogc: %w", err)
		}
		text := fmt.Sprintf(`📌 *%s*

🆔 *ID Grup:* %s
📝 *Topik:* %s
👥 *Jumlah Member:* %d
👑 *Pembuat Grup:* %s
📅 *Dibuat pada:* %s

*isBotAdmin*: %s

⚙️ *Pengaturan Grup:*
- Announce (Hanya Admin Bisa Chat): %s
- Restrict (Hanya Admin Bisa Edit): %s

*List Admin*:
%s`,
			subjectOr(rec.Subject, "Tanpa Subjek"), rec.JID, topicOr(rec.Topic), rec.Size,
			jidUserOr(rec.Owner, "Tak diketahui"), rec.Created.Format("2006-01-02 15:04:05"),
			boolMark(rec.IsBotAdmin), yesNo(rec.Announce), yesNo(rec.Locked), adminList(rec.Admins))
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, text)
	}
}

// ── .closetime / .opentime — schedule open/close by duration (v1 ───────────
// group.js:1246 duration branch; the weekly-cron branch is not ported yet).

// ── .closetime / .opentime — schedule once by duration (v1 group.js:1246
// duration branch). Persisted as a one-shot group_schedule row so the shared
// janitor fires it; no per-timer goroutine survives a restart. The weekly
// 20:00 form lives in `.schedule` (v1 group.js:918).

func (d *Deps) scheduledOpenCloseCmd() dispatch.HandlerFunc {
	const usage = "⚠️ Format durasi salah. Contoh: 1 hari 2 jam 30 menit"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if d.GroupsTransport == nil {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "adapter grup belum siap — butuh koneksi WA aktif 🤖")
		}
		raw := strings.TrimSpace(env.RawArgs)
		ms, ok := parseDuration(raw)
		if !ok {
			return &dispatch.UsageError{Message: usage}
		}
		action := "close"
		if strings.EqualFold(env.Command, "opentime") {
			action = "open"
		}
		nowMS := time.Now().UnixMilli()
		id, err := store.NewGroupScheduleID()
		if err != nil {
			return fmt.Errorf("closetime id: %w", err)
		}
		hhmm := time.Now().Add(time.Duration(ms) * time.Millisecond).Format("15:04")
		s := store.GroupSchedule{
			ScheduleID: id, GroupJID: env.ChatJID, Action: action, Kind: "once",
			TimeHHMM: hhmm, DaysJSON: "[]", TimeZone: store.DefaultGroupTimeZone,
			NextRunAt: nowMS + ms, Status: "pending", CreatedAt: nowMS,
		}
		if err := d.DB.UpsertGroupSchedule(ctx, s); err != nil {
			return fmt.Errorf("closetime save: %w", err)
		}
		label := map[string]string{"close": "ditutup", "open": "dibuka"}[action]
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			fmt.Sprintf("✅ Grup akan %s dalam %s", label, raw))
	}
}

// ── .leave — bot leaves the group (v1 owner.js:2035, OwnerOnly). ───────────

func (d *Deps) leaveCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if d.GroupLister == nil {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "adapter grup belum siap — butuh koneksi WA aktif 🤖")
		}
		if !env.IsGroup {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "command ini cuma buat di dalam grup 🙏")
		}
		if err := d.GroupLister.LeaveGroup(ctx, env.ChatJID); err != nil {
			return fmt.Errorf("leave group: %w", err)
		}
		return nil
	}
}

// ── .schedule — persisted message/open-close schedules (v1 group.js:918). ───

func scheduleUsage(prefix, cmd string) string {
	return fmt.Sprintf("Format: .%s type msg|action|hh:mm,Time/Zone\n`Type`: add, delete, list, info\n\n"+
		"# *MENAMBAH SCHEDULE*\n- format: .%s add msg|action|hh:mm,Time/Zone\n"+
		"> _Contoh: .%s add Hai, grup ditutup ya|tutup|22:00,Asia/Jakarta_\n"+
		"`action`: close,tutup,open,buka,none,silent,-", cmd, cmd, cmd)
}

func (d *Deps) scheduleCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		args := env.Args
		if len(args) == 0 {
			return &dispatch.UsageError{Message: scheduleUsage(env.Prefix, env.Command)}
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
			return &dispatch.UsageError{Message: scheduleUsage(env.Prefix, env.Command)}
		}
	}
}

// scheduleAdd parses "msg|action|hh:mm,Zone" (v1 group.js:1030) and persists a
// weekly (day-anchored) or daily schedule with a resolved next_run_at.
func (d *Deps) scheduleAdd(ctx context.Context, cc *dispatch.CommandContext, q string) error {
	env := cc.Envelope
	usage := scheduleUsage(env.Prefix, env.Command)
	fields := strings.SplitN(q, "|", 3)
	if len(fields) != 3 || !strings.Contains(fields[2], ",") {
		return &dispatch.UsageError{Message: usage}
	}
	msg := strings.TrimSpace(fields[0])
	action, ok := groups.ScheduleAction(fields[1])
	if !ok {
		return &dispatch.UsageError{Message: "Action tidak tersedia, silahkan baca lagi!\n\n" + usage}
	}
	timePart, zone := splitOnce(fields[2], ",")
	zone = strings.TrimSpace(zone)
	if zone == "" {
		return &dispatch.UsageError{Message: "*Harap sertakan Zona waktunya!*\n\n" + usage}
	}
	if !groups.ValidTimeZone(zone) {
		return &dispatch.UsageError{Message: "*Zona waktu tidak valid, harap baca kembali!* \n\n" + usage}
	}
	hh, mm, ok := groups.ParseHHMM(timePart)
	if !ok {
		return &dispatch.UsageError{Message: "*Time tidak valid!*\n\n" + usage}
	}
	// Duplicate time guard (v1 group.js:1052).
	existing, err := d.DB.ListGroupSchedules(ctx, env.ChatJID)
	if err != nil {
		return fmt.Errorf("schedule list: %w", err)
	}
	for _, s := range existing {
		if s.TimeHHMM == timePart {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				"*Schedule dengan waktu "+timePart+" sudah ada, harap gunakan waktu lain!*")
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
	remH := int(next.Sub(now).Hours())
	remM := int(next.Sub(now).Minutes()) % 60
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
		fmt.Sprintf("✅ success menambahkan schedule!  \n\n🕒 Waktu: %s, %s  \n⚡ Action: %s  \n💬 Pesan: %s  \n\n_⏳ %d jam %d menit lagi._",
			timePart, zone, action, msg, remH, remM))
}

func (d *Deps) scheduleDelete(ctx context.Context, cc *dispatch.CommandContext, q string) error {
	env := cc.Envelope
	if _, _, ok := groups.ParseHHMM(q); !ok {
		return &dispatch.UsageError{Message: "*Time tidak valid!*\n\n" + scheduleUsage(env.Prefix, env.Command)}
	}
	n, err := d.DB.DeleteGroupScheduleByTime(ctx, env.ChatJID, strings.TrimSpace(q))
	if err != nil {
		return fmt.Errorf("schedule delete: %w", err)
	}
	if n == 0 {
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "*Schedule dengan waktu tersebut tidak ditemukan!*")
	}
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "✅ success menghapus schedule!\n🕒 Waktu: "+strings.TrimSpace(q))
}

func (d *Deps) scheduleList(ctx context.Context, cc *dispatch.CommandContext) error {
	env := cc.Envelope
	rows, err := d.DB.ListGroupSchedules(ctx, env.ChatJID)
	if err != nil {
		return fmt.Errorf("schedule list: %w", err)
	}
	if len(rows) == 0 {
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "Tidak ada schedule yang aktif disini!")
	}
	var b strings.Builder
	b.WriteString("*[ LIST SCHEDULE ]*\n")
	now := time.Now()
	for _, s := range rows {
		loc := groups.LocationForTimeZone(s.TimeZone)
		hh, mm, _ := groups.ParseHHMM(s.TimeHHMM)
		next := groups.NextDailyRun(now, hh, mm, loc)
		b.WriteString(fmt.Sprintf("\n# `%s, %s`\n- ⚡ Action: %s\n- 💬 Pesan: %s\n_⏳ %d jam %d menit lagi._\n",
			s.TimeHHMM, s.TimeZone, s.Action, s.Message, int(next.Sub(now).Hours()), int(next.Sub(now).Minutes())%60))
	}
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, b.String())
}

func (d *Deps) scheduleInfo(ctx context.Context, cc *dispatch.CommandContext) error {
	env := cc.Envelope
	rows, err := d.DB.ListGroupSchedules(ctx, env.ChatJID)
	if err != nil {
		return fmt.Errorf("schedule info: %w", err)
	}
	now := time.Now()
	var soon *store.GroupSchedule
	for i := range rows {
		if soon == nil || rows[i].NextRunAt < soon.NextRunAt {
			soon = &rows[i]
		}
	}
	if soon == nil {
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, "Tidak ada schedule yang aktif disini!")
	}
	diff := time.UnixMilli(soon.NextRunAt).Sub(now)
	verb := map[string]string{"open": "dibuka", "close": "ditutup", "none": "dijalankan"}[soon.Action]
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
		fmt.Sprintf("⏳ Grup akan %s dalam %d jam %d menit %d detik.", verb, int(diff.Hours()), int(diff.Minutes())%60, int(diff.Seconds())%60))
}

// ── .afk — away marker (v1 group.js:818). ──────────────────────────────────

func (d *Deps) afkCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		reason := strings.TrimSpace(env.RawArgs)
		if reason == "" {
			reason = "Tidak diketahui"
		}
		if err := groups.ValidateAFKReason(reason, env.URLs, env.MentionedJIDs); err != nil {
			return &dispatch.UsageError{Message: err.Error()}
		}
		nowMS := time.Now().UnixMilli()
		if err := d.DB.SetAFK(ctx, env.SenderJID, reason, nowMS); err != nil {
			return fmt.Errorf("afk save: %w", err)
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			fmt.Sprintf("@%s Sekarang *AFK!*\n\n- Dengan alasan: %s\n- Waktu: %s",
				jidUser(env.SenderJID), reason, time.UnixMilli(nowMS).Format("2006-01-02 15:04:05 MST")))
	}
}

// splitOnce splits s on the first sep.
func splitOnce(s, sep string) (string, string) {
	if i := strings.Index(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):]
	}
	return s, ""
}

// jidUser returns the user part of a JID ("628xxx@s.whatsapp.net" → "628xxx").
func jidUser(jid string) string {
	if i := strings.IndexByte(jid, '@'); i >= 0 {
		return jid[:i]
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

func topicOr(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func boolMark(b bool) string {
	if b {
		return "👑"
	}
	return "❌"
}

func yesNo(b bool) string {
	if b {
		return "✅ Ya"
	}
	return "❌ Tidak"
}

func adminList(admins []string) string {
	if len(admins) == 0 {
		return "- (belum ada data)"
	}
	var b strings.Builder
	for i, a := range admins {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("- " + jidUser(a))
	}
	return b.String()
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
