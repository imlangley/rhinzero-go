// manual_warn.go — group-only manual warning family (.warn/.warnlist/.unwarn/
// .resetwarn plus the hidden .warn_confirm click). Admin-only; .warn and the
// confirm click additionally require the bot to still be admin, matching .kick.
// The dispatcher's owner-only bypass never replaces a real group-admin/bot-admin
// check here. Counters are persisted per group+member (store.ManualWarnType) and
// NEVER auto-kick: the third warning only OFFERS kick/forgive/cancel as a native
// one-tap prompt (manual_warn_confirm.go owns the opaque tokens).
package commands

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const manualWarnListPage = 10

// warnGroupState is one live group metadata read used for target resolution and
// the protected-target check.
type warnGroupState struct {
	detail  GroupDetail
	members []GroupMemberName
}

// warnGroupState reads detail+roster in ONE IQ when the lister supports the
// snapshot surface; otherwise it falls back to two reads. Metadata for a
// different group is refused, never trusted.
func (d *Deps) warnGroupState(ctx context.Context, chatJID string) (warnGroupState, error) {
	if d == nil || d.GroupLister == nil {
		return warnGroupState{}, &dispatch.UsageError{Message: "metadata grup belum siap, coba lagi nanti."}
	}
	if snap, ok := d.GroupLister.(GroupSnapshotter); ok {
		s, err := snap.GroupSnapshot(ctx, chatJID, "")
		if err != nil {
			return warnGroupState{}, fmt.Errorf("warn metadata: %w", err)
		}
		if err := warnSameGroup(s.Detail.JID, chatJID); err != nil {
			return warnGroupState{}, err
		}
		return warnGroupState{detail: s.Detail, members: s.Members}, nil
	}
	detail, err := d.GroupLister.GroupInfo(ctx, chatJID, "")
	if err != nil {
		return warnGroupState{}, fmt.Errorf("warn metadata: %w", err)
	}
	if err := warnSameGroup(detail.JID, chatJID); err != nil {
		return warnGroupState{}, err
	}
	raw, err := d.GroupLister.GroupMembers(ctx, chatJID)
	if err != nil {
		return warnGroupState{}, fmt.Errorf("warn members: %w", err)
	}
	members := make([]GroupMemberName, 0, len(raw))
	for _, jid := range raw {
		members = append(members, GroupMemberName{JID: jid})
	}
	return warnGroupState{detail: detail, members: members}, nil
}

// warnSameGroup fails closed when the metadata read names another group (or no
// group at all): a wrong-group roster must never authorize a mutation.
func warnSameGroup(detailJID, chatJID string) error {
	if strings.TrimSpace(detailJID) != strings.TrimSpace(chatJID) {
		return &dispatch.UsageError{Message: "metadata grup gak cocok, coba lagi ya."}
	}
	return nil
}

// warnMatchMember finds the roster member matching any verified form. Identity
// is compared namespace-preserving (credits.CanonicalUserJID), never by digits.
func warnMatchMember(members []GroupMemberName, forms ...string) (GroupMemberName, bool) {
	for _, m := range members {
		for _, f := range forms {
			if f == "" {
				continue
			}
			if sameUserJID(m.JID, f) || (m.AltJID != "" && sameUserJID(m.AltJID, f)) {
				return m, true
			}
		}
	}
	return GroupMemberName{}, false
}

// warnSameMember reports whether two roster entries are the same person across
// both verified PN/LID forms.
func warnSameMember(a, b GroupMemberName) bool {
	for _, fa := range []string{a.JID, a.AltJID} {
		for _, fb := range []string{b.JID, b.AltJID} {
			if fa != "" && fb != "" && sameUserJID(fa, fb) {
				return true
			}
		}
	}
	return false
}

// warnTargetHint is the command-specific target hint; unwarn/reset never tell
// the admin to add another .warn.
func warnTargetHint(prefix, example string) string {
	return "reply pesan orangnya atau tag satu member dulu ya. contoh: " + uiCommand(menuPrefix(prefix)+example)
}

// warnQuoteTarget resolves the replied participant, failing closed when the
// quoted sender is not a current member.
func warnQuoteTarget(env ingest.Envelope, st warnGroupState) (GroupMemberName, bool, error) {
	if env.Quoted == nil || env.Quoted.Participant == "" {
		return GroupMemberName{}, false, nil
	}
	m, ok := warnMatchMember(st.members, env.QuotedParticipantAlt, env.Quoted.Participant)
	if !ok {
		return GroupMemberName{}, false, &dispatch.UsageError{Message: "target yang lu reply bukan member grup ini sekarang."}
	}
	return m, true, nil
}

// warnMentionTarget resolves the trusted mentions. An unknown mention or more
// than one distinct member is refused instead of silently picking one.
func warnMentionTarget(env ingest.Envelope, st warnGroupState) (GroupMemberName, bool, error) {
	if len(env.MentionedJIDs) == 0 {
		return GroupMemberName{}, false, nil
	}
	seen := make(map[string]GroupMemberName, len(env.MentionedJIDs))
	for _, raw := range env.MentionedJIDs {
		m, ok := warnMatchMember(st.members, raw)
		if !ok {
			return GroupMemberName{}, false, &dispatch.UsageError{Message: "ada tag yang bukan member grup ini. tag satu member aja ya."}
		}
		seen[m.JID] = m
	}
	if len(seen) != 1 {
		return GroupMemberName{}, false, &dispatch.UsageError{Message: "tag-nya kebanyakan. satu member aja per warn ya."}
	}
	for _, m := range seen {
		return m, true, nil
	}
	return GroupMemberName{}, false, nil
}

// warnResolveTarget picks one member from a reply and/or trusted mentions. A
// quote wins only when it agrees with the mention; a quote+mention mismatch,
// unknown mention or ambiguous tag fails closed.
func warnResolveTarget(env ingest.Envelope, st warnGroupState, hint string) (GroupMemberName, error) {
	quote, hasQuote, err := warnQuoteTarget(env, st)
	if err != nil {
		return GroupMemberName{}, err
	}
	mention, hasMention, err := warnMentionTarget(env, st)
	if err != nil {
		return GroupMemberName{}, err
	}
	switch {
	case hasQuote && hasMention:
		if !warnSameMember(quote, mention) {
			return GroupMemberName{}, &dispatch.UsageError{Message: "target di reply sama yang di-tag beda. satu aja ya."}
		}
		return quote, nil
	case hasQuote:
		return quote, nil
	case hasMention:
		return mention, nil
	}
	return GroupMemberName{}, &dispatch.UsageError{Message: hint}
}

// warnTargetProtected refuses the bot owner (once, with both verified forms),
// the bot, the group owner, group admins and the actor themselves as targets.
func (d *Deps) warnTargetProtected(m GroupMemberName, detail GroupDetail, actorJID string) bool {
	if d.OwnerCheck != nil && d.OwnerCheck(m.JID, m.AltJID) {
		return true
	}
	for _, form := range []string{m.JID, m.AltJID} {
		if form == "" {
			continue
		}
		if sameUserJID(form, actorJID) || sameUserJID(form, d.BotJID) {
			return true
		}
		if sameUserJID(form, detail.Owner) {
			return true
		}
		for _, admin := range detail.Admins {
			if sameUserJID(form, admin) {
				return true
			}
		}
	}
	return false
}

// warnActorGuard closes the dispatcher's owner-only bypass for this family: the
// actor must really be a group admin, and the bot must really be admin when the
// mutation needs it.
func warnActorGuard(cc *dispatch.CommandContext, needBot bool) error {
	if cc == nil || !cc.IsGroupAdmin {
		return &dispatch.UsageError{Message: "command ini khusus admin grup."}
	}
	if needBot && !cc.IsBotGroupAdmin {
		return &dispatch.UsageError{Message: "jadikan bot admin dulu di group ini."}
	}
	return nil
}

// manualWarnReason keeps an optional, sanitized reason for the notice/prompt
// only; it is never persisted. Mention/JID tokens are dropped so a tag is not
// echoed as free text, and control characters cannot forge layout.
func manualWarnReason(raw string) string {
	words := strings.Fields(raw)
	kept := words[:0]
	for _, w := range words {
		if strings.HasPrefix(w, "@") || strings.Contains(w, "@s.whatsapp.net") || strings.Contains(w, "@lid") {
			continue
		}
		kept = append(kept, w)
	}
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case r == '*' || r == '_' || r == '~' || r == '`':
			return -1
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case r < 0x20 || r == 0x7f:
			return -1
		}
		return r
	}, strings.Join(kept, " "))
	return clampRunes(strings.Join(strings.Fields(cleaned), " "), 120)
}

// warnSendNotice sends the counted warning as ONE native mention bubble. The
// token and target list come from the shared renderer, so the 1/3 notice and
// the 3/3 prompt tag exactly the same verified identity.
func (d *Deps) warnSendNotice(ctx context.Context, cc *dispatch.CommandContext, m GroupMemberName, count int, reason string) error {
	env := cc.Envelope
	say := func(who string) string {
		text := fmt.Sprintf("%s, ini peringatan %d/%d ya. jangan diulang lagi.", who, count, store.ManualWarnMax)
		if reason != "" {
			text += "\n_alasan: " + reason + "_"
		}
		return text
	}
	token := mention.Token(m.JID)
	targets := mention.Targets([]string{m.JID})
	if d.GroupLister == nil || token == "" || len(targets) == 0 {
		// No native mention available: a bare @number without context is not
		// a mention, so fall back to the safe label.
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, say(mention.Label(m.JID, m.Name)))
	}
	if err := d.GroupLister.SendMentions(ctx, env.ChatJID, env.MessageID, env.SenderJID, say(token), targets); err != nil {
		return fmt.Errorf("warn notice: %w", err)
	}
	cc.MarkEffect()
	return nil
}

// warnCmd counts one manual warning. The third counted warning (and every
// repeat at 3) sends exactly ONE native decision prompt instead of a notice.
func (d *Deps) warnCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if d.DB == nil {
			return &dispatch.UsageError{Message: "database belum siap, coba lagi nanti."}
		}
		if err := warnActorGuard(cc, true); err != nil {
			return err
		}
		hint := warnTargetHint(env.Prefix, "warn @member spam")
		if env.Quoted == nil && len(env.MentionedJIDs) == 0 {
			return &dispatch.UsageError{Message: hint}
		}
		st, err := d.warnGroupState(ctx, env.ChatJID)
		if err != nil {
			return err
		}
		target, err := warnResolveTarget(env, st, hint)
		if err != nil {
			return err
		}
		if d.warnTargetProtected(target, st.detail, env.SenderJID) {
			return &dispatch.UsageError{Message: "owner, bot, admin grup, dan diri sendiri ga bisa dikasih warn manual."}
		}
		tokens := d.warnStore()
		if !tokens.claim(env.ChatJID, target.JID) {
			return &dispatch.UsageError{Message: "aksi warn buat member ini lagi diproses, sabar ya."}
		}
		defer tokens.release(env.ChatJID, target.JID)
		reason := manualWarnReason(env.RawArgs)
		count, err := d.DB.ManualWarnCount(ctx, env.ChatJID, target.JID)
		if err != nil {
			return fmt.Errorf("warn count: %w", err)
		}
		if count >= store.ManualWarnMax {
			return d.warnOffer(ctx, cc, target, reason)
		}
		count, err = d.DB.ManualWarnAdd(ctx, env.ChatJID, target.JID, time.Now().UnixMilli())
		if err != nil {
			return fmt.Errorf("warn save: %w", err)
		}
		// The counter write is already a real effect: a failed/ambiguous notice
		// send must never replay the increment.
		cc.MarkEffect()
		if count >= store.ManualWarnMax {
			return d.warnOffer(ctx, cc, target, reason)
		}
		return d.warnSendNotice(ctx, cc, target, count, reason)
	}
}

// warnRosterIndex maps each verified PN/LID form (canonical, device stripped)
// to its roster member from ONE optional group read; nil when metadata is
// unavailable. A snapshot is used only when it names this group; use the
// directory only on adapters without snapshots. GroupMembers is never queried:
// it carries no names. Never one read per row.
func (d *Deps) warnRosterIndex(ctx context.Context, chatJID string) map[string]GroupMemberName {
	if d == nil || d.GroupLister == nil {
		return nil
	}
	var members []GroupMemberName
	if snap, ok := d.GroupLister.(GroupSnapshotter); ok {
		if s, err := snap.GroupSnapshot(ctx, chatJID, ""); err == nil && warnSameGroup(s.Detail.JID, chatJID) == nil {
			members = s.Members
		}
	} else if dir, ok := d.GroupLister.(GroupMemberDirectory); ok {
		if m, err := dir.GroupMemberNames(ctx, chatJID); err == nil {
			members = m
		}
	}
	idx := make(map[string]GroupMemberName, len(members))
	for _, m := range members {
		for _, form := range []string{m.JID, m.AltJID} {
			if c := mention.Canonical(form); c != "" {
				if _, dup := idx[c]; !dup {
					idx[c] = m
				}
			}
		}
	}
	return idx
}

// warnListIdentity resolves one stored ledger JID to a verified roster member.
// An active mention uses the roster's primary sendable JID; when mentions are
// unavailable or the row is unverified it returns only a safe display label.
func warnListIdentity(rowJID string, idx map[string]GroupMemberName, mentionsOK bool) (label, target string) {
	m, ok := idx[mention.Canonical(rowJID)]
	if !ok {
		return "", ""
	}
	if mentionsOK {
		if token := mention.Token(m.JID); token != "" {
			if targets := mention.Targets([]string{m.JID}); len(targets) == 1 {
				return token, targets[0]
			}
		}
	}
	if name := mention.Label(m.JID, m.Name); name != "anggota" {
		return name, ""
	}
	return "", ""
}

// warnListCmd lists a group's manual warnings with bounded paging.
func (d *Deps) warnListCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if d.DB == nil {
			return &dispatch.UsageError{Message: "database belum siap, coba lagi nanti."}
		}
		if err := warnActorGuard(cc, false); err != nil {
			return err
		}
		page := 1
		if len(env.Args) > 0 {
			n, err := strconv.Atoi(strings.TrimSpace(env.Args[0]))
			if err != nil || n < 1 {
				return &dispatch.UsageError{Message: "nomor halaman harus angka mulai 1."}
			}
			page = n
		}
		rows, total, err := d.DB.ManualWarnList(ctx, env.ChatJID, manualWarnListPage, (page-1)*manualWarnListPage)
		if err != nil {
			return fmt.Errorf("warn list: %w", err)
		}
		pages := (total + manualWarnListPage - 1) / manualWarnListPage
		if pages == 0 {
			pages = 1
		}
		if page > pages {
			page = pages
			if rows, _, err = d.DB.ManualWarnList(ctx, env.ChatJID, manualWarnListPage, (page-1)*manualWarnListPage); err != nil {
				return fmt.Errorf("warn list: %w", err)
			}
		}
		if total == 0 {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				"belum ada member yang kena warn manual di grup ini.")
		}
		roster := d.warnRosterIndex(ctx, env.ChatJID)
		mentionsOK := d.GroupLister != nil
		targets := make([]string, 0, len(rows))
		items := []string{uiFact("Total", fmt.Sprintf("%d member", total))}
		for i, row := range rows {
			who, target := warnListIdentity(row.MemberJID, roster, mentionsOK)
			if target != "" {
				targets = append(targets, target)
			}
			if who == "" {
				// No verified member/name: an index keeps rows distinguishable,
				// unlike a bare number or LID.
				who = fmt.Sprintf("anggota %d", (page-1)*manualWarnListPage+i+1)
			}
			items = append(items, uiItem(fmt.Sprintf("%s — %d/%d", who, row.Count, store.ManualWarnMax)))
		}
		if pages > 1 {
			items = append(items, uiNote(fmt.Sprintf("halaman %d/%d", page, pages)))
		}
		text := uiCard("WARN MANUAL", items...)
		if len(targets) > 0 {
			if err := d.GroupLister.SendMentions(ctx, env.ChatJID, env.MessageID, env.SenderJID, text, mention.Targets(targets)); err != nil {
				return fmt.Errorf("warn list: %w", err)
			}
			cc.MarkEffect()
			return nil
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, text)
	}
}

// unwarnCmd lowers one member's manual count by one (never below zero).
func (d *Deps) unwarnCmd() dispatch.HandlerFunc { return d.warnAdjustCmd(false) }

// resetWarnCmd clears one member's manual count entirely.
func (d *Deps) resetWarnCmd() dispatch.HandlerFunc { return d.warnAdjustCmd(true) }

// warnAdjustCmd is the shared unwarn/reset handler: one claim per chat+target
// serializes it with .warn and a confirm tap.
func (d *Deps) warnAdjustCmd(clear bool) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if d.DB == nil {
			return &dispatch.UsageError{Message: "database belum siap, coba lagi nanti."}
		}
		if err := warnActorGuard(cc, false); err != nil {
			return err
		}
		example := "unwarn @member"
		if clear {
			example = "resetwarn @member"
		}
		hint := warnTargetHint(env.Prefix, example)
		if env.Quoted == nil && len(env.MentionedJIDs) == 0 {
			return &dispatch.UsageError{Message: hint}
		}
		st, err := d.warnGroupState(ctx, env.ChatJID)
		if err != nil {
			return err
		}
		target, err := warnResolveTarget(env, st, hint)
		if err != nil {
			return err
		}
		tokens := d.warnStore()
		if !tokens.claim(env.ChatJID, target.JID) {
			return &dispatch.UsageError{Message: "aksi warn buat member ini lagi diproses, sabar ya."}
		}
		defer tokens.release(env.ChatJID, target.JID)
		count, err := d.DB.ManualWarnCount(ctx, env.ChatJID, target.JID)
		if err != nil {
			return fmt.Errorf("warn adjust count: %w", err)
		}
		if count == 0 {
			return &dispatch.UsageError{Message: "member ini belum punya warn manual."}
		}
		if clear {
			if err := d.DB.ManualWarnClear(ctx, env.ChatJID, target.JID); err != nil {
				return fmt.Errorf("warn reset: %w", err)
			}
			count = 0
		} else {
			count, err = d.DB.ManualWarnDecrement(ctx, env.ChatJID, target.JID, time.Now().UnixMilli())
			if err != nil {
				return fmt.Errorf("warn adjust: %w", err)
			}
		}
		// The mutation already happened; a failed reply must not replay it.
		cc.MarkEffect()
		d.warnInvalidate(env, target.JID)
		if count == 0 {
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				"warn "+mention.Label(target.JID, target.Name)+" udah bersih.")
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			fmt.Sprintf("warn %s dikurangi, sekarang %d/%d.", mention.Label(target.JID, target.Name), count, store.ManualWarnMax))
	}
}
