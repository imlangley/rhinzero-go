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

// ── .on / .off — master fitur grup (v1 group.js .on/.off). ─────────────────

func (d *Deps) onOffCmd() dispatch.HandlerFunc {
	const usage = "⚙️ `.on|.off <welcome|antilink|antibot|antitoxic>`"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if len(env.Args) == 0 {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
		// The typed word carries the polarity (v1: let isOn = cht.cmd == "on").
		turnOn := !strings.EqualFold(env.Command, "off")
		g, err := d.loadSettings(ctx, env.ChatJID)
		if err != nil {
			return err
		}
		feature := strings.ToLower(env.Args[0])
		welcome := feature == "welcome"
		antilink := feature == "antilink"
		antibot := feature == "antibot"
		antitoxic := feature == "antitoxic"
		if !welcome && !antilink && !antibot && !antitoxic {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
		switch {
		case welcome:
			g.WelcomeEnabled = turnOn
		case antilink:
			if turnOn {
				g.AntilinkMode = groups.AntilinkDelete
			} else {
				g.AntilinkMode = groups.AntilinkOff
			}
		case antibot:
			g.AntibotEnabled = turnOn
		case antitoxic:
			g.AntitoxicEnabled = turnOn
		}
		g.UpdatedAt = 0 // store stamps it
		if err := d.saveSettings(ctx, g); err != nil {
			return err
		}
		state := "OFF"
		if turnOn {
			state = "ON"
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, fmt.Sprintf("✅ fitur *%s* sekarang *%s*", feature, state))
	}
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
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, usage)
		}
		action := "close"
		if strings.EqualFold(env.Command, "opentime") {
			action = "open"
		}
		label := map[string]string{"close": "ditutup", "open": "dibuka"}[action]
		if err := cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			fmt.Sprintf("✅ Grup akan %s dalam %s", label, raw)); err != nil {
			return err
		}
		chat := env.ChatJID
		locked := action == "close"
		// v1 used setTimeout; the schedule lives only as long as the process.
		go func() {
			time.Sleep(time.Duration(ms) * time.Millisecond)
			_ = d.GroupsTransport.GroupSetOpen(context.Background(), chat, locked)
		}()
		return nil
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
