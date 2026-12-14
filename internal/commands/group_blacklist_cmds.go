// group_blacklist_cmds.go — v1's per-group `.blacklist` / `.unblacklist`
// (helpers/Events/group.js:264-307). A group admin's "mute by deletion": a
// blacklisted member's every message is deleted by the bot.
//
// v1 excluded group admins and configured owners from add/remove and reported
// them; it filtered the sender silently. This port reports every excluded class
// (admins, owners, the sender, the bot), then persists the surviving member JIDs
// into the SAME features_json.blacklist list the migrator fills, so migrated v1
// data takes effect on the first message.
package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/store"
)

func (d *Deps) blacklistCmd(isOwnerJID OwnerVerifier, remove bool) dispatch.HandlerFunc {
	verb := "blacklist"
	if remove {
		verb = "unblacklist"
	}
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		prefix := menuPrefix(env.Prefix)
		usage := "Format: " + uiCommand(prefix+"blacklist @user") + " - blacklist member & hapus pesan otomatis."
		if remove {
			usage = "Format: " + uiCommand(prefix+"unblacklist @user") + " - cabut member dari blacklist."
		}
		// v1 `isMention: true`: an explicit mention is required (not a quote).
		if len(env.MentionedJIDs) == 0 {
			return &dispatch.UsageError{Message: usage}
		}
		if d.DB == nil {
			return &dispatch.UsageError{Message: "Pengaturan grup belum tersedia."}
		}
		if d.GroupLister == nil {
			return &dispatch.UsageError{Message: "Fitur grup belum siap, coba lagi nanti."}
		}
		// Adding needs the owner verifier to exclude configured owners; with it
		// unavailable we fail closed (never silently add an owner).
		if !remove && isOwnerJID == nil {
			return &dispatch.UsageError{Message: "Verifikasi owner tidak tersedia, coba lagi nanti."}
		}
		// Trust comes from live group metadata. The route guard lets an owner
		// bypass BotAdminRequired, but a delete cannot happen without bot admin,
		// so the mutation itself requires it regardless of sender.
		detail, err := d.GroupLister.GroupInfo(ctx, env.ChatJID, env.SenderJID)
		if err != nil {
			return &dispatch.UsageError{Message: "Gagal baca data grup, coba lagi nanti."}
		}
		if !detail.IsBotAdmin {
			return &dispatch.UsageError{Message: "Jadikan bot admin dulu di grup ini."}
		}

		// ADD validates membership; unblacklist intentionally accepts stale
		// entries (a member who left, or was promoted after being blacklisted)
		// so a group can always be unmuted.
		var members map[string]bool
		if !remove {
			list, err := d.GroupLister.GroupMembers(ctx, env.ChatJID)
			if err != nil {
				return &dispatch.UsageError{Message: "gagal baca member grup, coba lagi nanti."}
			}
			members = make(map[string]bool, len(list))
			for _, m := range list {
				if k := credits.CanonicalUserJID(m); k != "" {
					members[k] = true
				}
			}
		}
		current, err := d.DB.GetGroupFeatures(ctx, env.ChatJID)
		if err != nil {
			return fmt.Errorf("blacklist read: %w", err)
		}
		cur := make(map[string]bool, len(current.Blacklist))
		for _, e := range current.Blacklist {
			if k := credits.CanonicalUserJID(e); k != "" {
				cur[k] = true
			}
		}

		senderKey := credits.CanonicalUserJID(env.SenderJID)
		botKey := credits.CanonicalUserJID(d.BotJID)

		var changed []string
		var notes []string
		seen := map[string]bool{}
		for _, m := range env.MentionedJIDs {
			key := credits.CanonicalUserJID(m)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			// Only real 1:1 identities (phone or LID) can be blacklisted; a group
			// JID or other server is refused, never derived from digits.
			if !isPersonalJIDKey(key) {
				notes = append(notes, uiItem(groupIdentityOr(m, "anggota")+" bukan JID pengguna"))
				continue
			}
			if remove {
				if cur[key] {
					changed = append(changed, key)
				}
				continue
			}
			var roles []string
			if memberIn(detail.Admins, m) {
				roles = append(roles, "admin")
			}
			if isOwnerJID(m, "") {
				roles = append(roles, "owner")
			}
			if botKey != "" && key == botKey {
				roles = append(roles, "bot")
			}
			if senderKey != "" && key == senderKey {
				roles = append(roles, "lu sendiri")
			}
			if len(roles) > 0 {
				notes = append(notes, uiItem(fmt.Sprintf("%s tidak di-%s karena dia adalah %s",
					groupIdentityOr(m, "anggota"), verb, strings.Join(roles, " & "))))
				continue
			}
			if !members[key] {
				notes = append(notes, uiItem(groupIdentityOr(m, "anggota")+" bukan member grup"))
				continue
			}
			if cur[key] {
				continue // already blacklisted: nothing changed
			}
			changed = append(changed, key)
		}

		if len(changed) > 0 {
			err := updateGroupList(ctx, d.DB, env.ChatJID,
				func(f *store.GroupFeatures) []string { return f.Blacklist },
				func(f *store.GroupFeatures, v []string) { f.Blacklist = v },
				changed, !remove)
			if err != nil {
				return fmt.Errorf("blacklist update: %w", err)
			}
		}

		text := blacklistReply(remove, changed, notes)
		// Mention exactly the targets the body renders as @user. Excluded
		// mentions (owner/bot/admin/self/invalid/non-member) are notes without an
		// @token, so they are never tagged; passing the raw inbound list here used
		// to tag people the body said were skipped.
		if err := d.GroupLister.SendMentions(ctx, env.ChatJID, env.MessageID, env.SenderJID, text, mention.Targets(changed)); err != nil {
			return fmt.Errorf("blacklist send: %w", err)
		}
		cc.MarkEffect()
		return nil
	}
}

// isPersonalJIDKey reports whether a canonical JID is a 1:1 identity (phone or
// LID). Group/newsletter/broadcast servers are not blacklistable.
func isPersonalJIDKey(key string) bool {
	return strings.HasSuffix(key, "@s.whatsapp.net") || strings.HasSuffix(key, "@lid")
}

// blacklistReply renders the result truthfully: only members that were actually
// added/removed are named as such; excluded mentions carry their reason.
func blacklistReply(remove bool, filtered, notes []string) string {
	mentions := make([]string, 0, len(filtered))
	for _, key := range filtered {
		token := mention.Token(key)
		if token == "" {
			token = mention.Label(key, "")
		}
		mentions = append(mentions, token)
	}
	var b strings.Builder
	switch {
	case len(filtered) == 0:
		if remove {
			b.WriteString("*Tidak ada* yang dicabut dari blacklist.")
		} else {
			b.WriteString("*Tidak ada* yang di-blacklist.")
		}
	case remove:
		b.WriteString("*Berhasil* menghapus dari blacklist: " + strings.Join(mentions, ", "))
	default:
		b.WriteString("*Berhasil* memblacklist: " + strings.Join(mentions, ", "))
	}
	for _, n := range notes {
		b.WriteString("\n" + n)
	}
	if !remove && len(filtered) > 0 {
		b.WriteString("\n\n_Pesan apa pun dari member blacklist akan dihapus otomatis._")
	}
	return b.String()
}

// memberIn reports whether jid matches any entry in list, using the
// namespace-preserving user-JID comparison (device suffix stripped; a LID never
// matches a phone JID by shared digits).
func memberIn(list []string, jid string) bool {
	for _, e := range list {
		if sameUserJID(e, jid) {
			return true
		}
	}
	return false
}
