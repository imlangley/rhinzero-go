// group_transport.go — narrow WhatsApp group surfaces the read-only group
// commands need beyond GroupActionTransport: joined-group listing (.listgc),
// group metadata (.infogc), member listing (.tagall/.hidetag) and group leave
// (.leave). The joined-group cache/coalescing state lives in adapter.go; this
// file owns the fetch/cache logic that reads it.
package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/mention"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// groupListCacheTTL bounds how often the joined-group IQ repeats. The query is
// server-side and answers 429 when tapped repeatedly; one batch already carries
// every subject, so no per-group info call is needed. The same TTL bounds the
// 429 cooldown: a rate-limited refusal is cached (as an error) so repeated taps
// share it instead of re-issuing the IQ.
const groupListCacheTTL = 10 * time.Minute

// groupListFetchTimeout bounds the detached shared fetch so a coalesced owner
// cancellation can never leave the fetch goroutine alive past shutdown.
const groupListFetchTimeout = 30 * time.Second

// groupListCall is one coalesced joined-group fetch. done closes once the owner
// has written groups/err under groupListMu, so waiters read them unlocked after
// <-done (channel close is the happens-before edge).
type groupListCall struct {
	done   chan struct{}
	groups []commands.GroupSummary
	err    error
}

// isCommunity reports a community itself or its announcement channel. WhatsApp
// lists both like groups, but no feature may treat them as one; the ordinary
// groups inside a community are groups.
func isCommunity(gi *types.GroupInfo) bool {
	return gi.IsParent || gi.IsDefaultSubGroup
}

// ListGroups returns every group the bot is a participant in, no communities
// (whatsmeow GetJoinedGroups; v1 listgc equivalent). Concurrent callers share
// one in-flight fetch; a 429 is cached for one TTL; every other failure (and
// the caller's own cancellation) is never cached.
func (w *waAdapter) ListGroups(ctx context.Context) ([]commands.GroupSummary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	w.groupListMu.Lock()
	if cached, ok := w.cachedGroupsLocked(); ok {
		w.groupListMu.Unlock()
		return cached, nil
	}
	if err, ok := w.cachedGroupErrorLocked(); ok {
		w.groupListMu.Unlock()
		return nil, err
	}
	if call := w.groupListInflight; call != nil {
		w.groupListMu.Unlock()
		select {
		case <-call.done:
			if call.err != nil {
				return nil, call.err
			}
			return append([]commands.GroupSummary(nil), call.groups...), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	fetch := w.joinedGroups
	if fetch == nil {
		if w.client == nil {
			w.groupListMu.Unlock()
			return nil, fmt.Errorf("wa adapter: list groups: no whatsmeow client")
		}
		fetch = w.client.GetJoinedGroups
	}
	call := &groupListCall{done: make(chan struct{})}
	w.groupListInflight = call
	w.groupListMu.Unlock()

	// The shared fetch outlives the FIRST caller: if that caller's context is
	// canceled, coalesced waiters with live contexts still get the result. The
	// fetch keeps its own timeout; waiters leave on their own ctx below.
	go func() {
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), groupListFetchTimeout)
		defer cancel()
		infos, err := fetch(fctx)
		if err != nil {
			if errors.Is(err, whatsmeow.ErrIQRateOverLimit) {
				err = fmt.Errorf("%w: wa adapter: list groups: %w", commands.ErrGroupListRateLimited, err)
			} else {
				err = fmt.Errorf("wa adapter: list groups: %w", err)
			}
			w.groupListMu.Lock()
			if errors.Is(err, commands.ErrGroupListRateLimited) {
				// Cache the refusal for one TTL; drop any expired success.
				w.groupListErr = err
				w.groupListErrAt = time.Now()
				w.groupListAt = time.Time{}
				w.groupListData = nil
			}
			w.finishGroupCallLocked(call, nil, err)
			w.groupListMu.Unlock()
			return
		}

		out := make([]commands.GroupSummary, 0, len(infos))
		for _, gi := range infos {
			if isCommunity(gi) {
				continue
			}
			out = append(out, commands.GroupSummary{
				JID: gi.JID.String(), Subject: gi.Name, Created: gi.GroupCreated,
				Members: len(gi.Participants), IsBotAdmin: w.isBotAdmin(gi),
			})
		}
		w.groupListMu.Lock()
		w.groupListAt = time.Now()
		w.groupListData = append([]commands.GroupSummary(nil), out...)
		w.groupListErr = nil
		w.groupListErrAt = time.Time{}
		w.finishGroupCallLocked(call, out, nil)
		w.groupListMu.Unlock()
	}()

	select {
	case <-call.done:
		if call.err != nil {
			return nil, call.err
		}
		return append([]commands.GroupSummary(nil), call.groups...), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// isBotAdmin compares every identity of the bot with every admin identity.
func (w *waAdapter) isBotAdmin(gi *types.GroupInfo) bool {
	admins := adminIdentities(gi)
	own, ownLID := w.ownJIDs()
	for _, id := range []types.JID{parseJID(w.botJID), own, ownLID} {
		if _, ok := admins[id.ToNonAD()]; ok && !id.IsEmpty() {
			return true
		}
	}
	return false
}

// finishGroupCallLocked publishes one fetch outcome to waiters and releases the
// in-flight slot. Caller holds groupListMu.
func (w *waAdapter) finishGroupCallLocked(call *groupListCall, groups []commands.GroupSummary, err error) {
	call.groups = append([]commands.GroupSummary(nil), groups...)
	call.err = err
	w.groupListInflight = nil
	close(call.done)
}

func (w *waAdapter) cachedGroupsLocked() ([]commands.GroupSummary, bool) {
	if w.groupListAt.IsZero() || time.Since(w.groupListAt) > groupListCacheTTL {
		return nil, false
	}
	return append([]commands.GroupSummary(nil), w.groupListData...), true
}

func (w *waAdapter) cachedGroupErrorLocked() (error, bool) {
	if w.groupListErr == nil || w.groupListErrAt.IsZero() || time.Since(w.groupListErrAt) > groupListCacheTTL {
		return nil, false
	}
	return w.groupListErr, true
}

// groupDetailFromInfo is the pure GroupInfo -> GroupDetail mapping: one
// GetGroupInfo read already carries the live ephemeral timer (SECONDS) and the
// parsed join-approval state, so neither is ever inferred. A nil info or empty
// viewer leaves the corresponding fields unset instead of guessing.
func groupDetailFromInfo(gi *types.GroupInfo, botJID, viewerJID string) commands.GroupDetail {
	if gi == nil {
		return commands.GroupDetail{}
	}
	rec := commands.GroupDetail{
		JID:              gi.JID.String(),
		Subject:          gi.Name,
		Topic:            gi.Topic,
		Created:          gi.GroupCreated,
		Size:             gi.ParticipantCount,
		Announce:         gi.IsAnnounce,
		Locked:           gi.IsLocked,
		EphemeralSeconds: gi.DisappearingTimer,
		JoinApproval:     gi.IsJoinApprovalRequired,
	}
	if !gi.OwnerJID.IsZero() {
		rec.Owner = gi.OwnerJID.String()
	}
	for _, p := range gi.Participants {
		if p.IsAdmin || p.IsSuperAdmin {
			rec.Admins = append(rec.Admins, p.JID.String())
		}
	}
	// A LID-addressed group lists members by LID while the bot knows itself by
	// phone number, so every identity of each admin counts.
	admins := adminIdentities(gi)
	_, rec.IsBotAdmin = admins[parseJID(botJID).ToNonAD()]
	_, rec.IsUserAdmin = admins[parseJID(viewerJID).ToNonAD()]
	return rec
}

// GroupInfo fetches one group's metadata, tagged with the bot's + viewer's
// admin status (v1 infogc renders both). whatsmeow's GetGroupInfo always issues
// the group IQ (no local metadata cache), so the disappearing timer (SECONDS)
// and parsed join-approval state are live values, not stale defaults.
func (w *waAdapter) GroupInfo(ctx context.Context, groupJID, viewerJID string) (commands.GroupDetail, error) {
	gi, err := w.groupInfo(ctx, parseJID(groupJID))
	if err != nil {
		return commands.GroupDetail{}, fmt.Errorf("wa adapter: group info: %w", err)
	}
	return groupDetailFromInfo(gi, w.botJID, viewerJID), nil
}

// cachedGroupInfo is GroupInfo from the admin cache, which any group change
// drops. It informs the AI's prompt; commands and guards read GroupInfo.
func (w *waAdapter) cachedGroupInfo(ctx context.Context, groupJID, viewerJID string) (commands.GroupDetail, error) {
	entry, err := w.admins.lookup(ctx, parseJID(groupJID), w.groupInfo)
	if err != nil {
		return commands.GroupDetail{}, err
	}
	return groupDetailFromInfo(entry.info, w.botJID, viewerJID), nil
}

// GroupMembers returns every participant of one group as the canonical primary
// personal JID (device suffix stripped, non-user identities dropped, deduped,
// bounded). Every live consumer (.tagall/.hidetag/.blacklist/AI roster/join
// notice) needs the sendable form, not the raw stanza JID.
func (w *waAdapter) GroupMembers(ctx context.Context, groupJID string) ([]string, error) {
	gi, err := w.groupInfo(ctx, parseJID(groupJID))
	if err != nil {
		return nil, fmt.Errorf("wa adapter: group members: %w", err)
	}
	return groupMemberJIDs(gi), nil
}

// groupMemberJIDs is the pure GroupMembers mapping over one info read.
func groupMemberJIDs(gi *types.GroupInfo) []string {
	roster := groupRosterFromInfo(gi)
	out := make([]string, 0, len(roster))
	for _, m := range roster {
		out = append(out, m.JID)
	}
	return out
}

// groupRosterMax bounds one roster read; WhatsApp caps a group well below this.
const groupRosterMax = 1024

// groupRosterFromInfo maps participants to the bounded AI roster: device
// suffixes stripped, only s.whatsapp.net / lid identities kept and deduped. No
// About, phone or profile fields are read. One info read serves detail+roster.
// AltJID is the stanza's own second form (PhoneNumber/LID) for the same
// participant; a participant carrying only one form keeps AltJID empty.
func groupRosterFromInfo(gi *types.GroupInfo) []commands.GroupMemberName {
	if gi == nil {
		return nil
	}
	out := make([]commands.GroupMemberName, 0, len(gi.Participants))
	seen := make(map[string]struct{}, len(gi.Participants))
	for _, p := range gi.Participants {
		j := p.JID.ToNonAD()
		if j.User == "" || (j.Server != types.DefaultUserServer && j.Server != types.HiddenUserServer) {
			continue
		}
		s := j.String()
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, commands.GroupMemberName{JID: s, AltJID: participantAltJID(p, s), Name: p.DisplayName})
		if len(out) >= groupRosterMax {
			break
		}
	}
	return out
}

// participantAltJID returns the participant's other verified form when the
// stanza carries one: PhoneNumber first, then LID, device-stripped and only
// for user servers. Empty when absent or identical to the primary JID.
func participantAltJID(p types.GroupParticipant, primary string) string {
	for _, raw := range []types.JID{p.PhoneNumber, p.LID} {
		j := raw.ToNonAD()
		if j.User == "" || (j.Server != types.DefaultUserServer && j.Server != types.HiddenUserServer) {
			continue
		}
		if s := j.String(); s != primary {
			return s
		}
	}
	return ""
}

// fillRosterAlts completes a roster read with the device's own PN/LID pairing
// for participants whose stanza carried only the LID form. Bounded to the
// roster already read; an unpaired or nil store leaves the roster untouched.
func (w *waAdapter) fillRosterAlts(ctx context.Context, roster []commands.GroupMemberName) []commands.GroupMemberName {
	if w == nil || w.client == nil || w.client.Store == nil || w.client.Store.LIDs == nil {
		return roster
	}
	for i := range roster {
		if roster[i].AltJID != "" || !strings.HasSuffix(roster[i].JID, "@lid") {
			continue
		}
		j, err := types.ParseJID(roster[i].JID)
		if err != nil || j.User == "" {
			continue
		}
		paired, err := w.client.Store.GetAltJID(ctx, j)
		if err != nil || paired.IsEmpty() {
			continue
		}
		if alt := participantAltJID(types.GroupParticipant{JID: j, PhoneNumber: paired}, roster[i].JID); alt != "" {
			roster[i].AltJID = alt
		}
	}
	return roster
}

// GroupMemberNames returns one bounded roster with optional display names
// (whatsmeow GroupParticipant.DisplayName).
func (w *waAdapter) GroupMemberNames(ctx context.Context, groupJID string) ([]commands.GroupMemberName, error) {
	gi, err := w.groupInfo(ctx, parseJID(groupJID))
	if err != nil {
		return nil, fmt.Errorf("wa adapter: group member names: %w", err)
	}
	return w.fillRosterAlts(ctx, groupRosterFromInfo(gi)), nil
}

// GroupSnapshot returns one group's detail plus roster from ONE GetGroupInfo
// IQ, so the AI tools never pay two metadata round-trips for one answer.
func (w *waAdapter) GroupSnapshot(ctx context.Context, groupJID, viewerJID string) (commands.GroupSnapshot, error) {
	gi, err := w.groupInfo(ctx, parseJID(groupJID))
	if err != nil {
		return commands.GroupSnapshot{}, fmt.Errorf("wa adapter: group snapshot: %w", err)
	}
	return commands.GroupSnapshot{
		Detail:  groupDetailFromInfo(gi, w.botJID, viewerJID),
		Members: w.fillRosterAlts(ctx, groupRosterFromInfo(gi)),
	}, nil
}

// SendMentions sends text with ContextInfo mentions (v1 sendMessage {text,
// mentions}); quotedID quotes the invoking command when non-empty. The quote
// (leaf + participant) is resolved from the dispatch envelope via quoteFor so a
// mention reply bubbles under the real message, not a fabricated one.
func (w *waAdapter) SendMentions(ctx context.Context, chatJID, quotedID, quotedSender, text string, mentions []string) error {
	// Only an admitted hidetag may notify members absent from the body.
	env, ok := dispatch.ReplyEnvelope(ctx)
	if ok && env.IsGroup && env.ChatJID == chatJID && quotedID != "" && env.MessageID == quotedID &&
		(env.Command == "h" || env.Command == "hidetag") {
		mentions = mention.Targets(mentions)
	} else {
		mentions = mention.Visible(text, mentions)
	}
	ci := &waE2E.ContextInfo{MentionedJID: mentions}
	if quote := w.quoteFor(ctx, chatJID, quotedID, quotedSender); quote != nil {
		// Reuse the shared builder so the quote shape stays owned by wa.
		qci := wapkg.QuoteContextInfo(*quote)
		ci.StanzaID = qci.StanzaID
		ci.Participant = qci.Participant
		ci.QuotedMessage = qci.QuotedMessage
	}
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String(text),
		ContextInfo: ci,
	}}
	_, err := w.sendProtoEffect(ctx, parseJID(chatJID), msg, nil)
	return err
}

// LeaveGroup makes the bot exit one group (whatsmeow LeaveGroup; v1 .leave).
func (w *waAdapter) LeaveGroup(ctx context.Context, groupJID string) error {
	leave := w.leaveGroup
	if leave == nil && w.client != nil {
		leave = w.client.LeaveGroup
	}
	if leave == nil {
		return fmt.Errorf("wa adapter: leave group: no whatsmeow client")
	}
	if err := leave(ctx, parseJID(groupJID)); err != nil {
		return fmt.Errorf("wa adapter: leave group: %w", err)
	}
	dispatch.RecordEffect(ctx)
	return nil
}

// groupSetEffect parses the trusted group JID, applies one mutation and records
// the dispatch effect only after the host accepted it.
func (w *waAdapter) groupSetEffect(ctx context.Context, groupJID string, apply func(types.JID) error) error {
	jid, err := types.ParseJID(groupJID)
	if err != nil || jid.Server != types.GroupServer || jid.User == "" {
		return fmt.Errorf("wa adapter: parse group jid: invalid group jid")
	}
	if apply == nil {
		return fmt.Errorf("wa adapter: group mutation unavailable")
	}
	if err := apply(jid); err != nil {
		return err
	}
	dispatch.RecordEffect(ctx)
	return nil
}

// GroupSetName updates the group subject through the pinned
// whatsmeow Client.SetGroupName IQ (subject SET). Effect is recorded only on
// success; the caller's context is passed straight through.
func (w *waAdapter) GroupSetName(ctx context.Context, groupJID, name string) error {
	if err := w.groupSetEffect(ctx, groupJID, func(jid types.JID) error {
		if w.client == nil {
			return fmt.Errorf("no whatsmeow client")
		}
		return w.client.SetGroupName(ctx, jid, name)
	}); err != nil {
		return fmt.Errorf("wa adapter: set group name: %w", err)
	}
	return nil
}

// GroupSetDescription updates the group topic/description through the pinned
// whatsmeow Client.SetGroupDescription, which fetches the previous topic id
// itself (SetGroupTopic previousID=""). Effect is recorded only on success.
func (w *waAdapter) GroupSetDescription(ctx context.Context, groupJID, description string) error {
	if err := w.groupSetEffect(ctx, groupJID, func(jid types.JID) error {
		if w.client == nil {
			return fmt.Errorf("no whatsmeow client")
		}
		return w.client.SetGroupTopic(ctx, jid, "", "", description)
	}); err != nil {
		return fmt.Errorf("wa adapter: set group description: %w", err)
	}
	return nil
}

var _ commands.GroupLister = (*waAdapter)(nil)
var _ commands.GroupMemberDirectory = (*waAdapter)(nil)
var _ commands.GroupSnapshotter = (*waAdapter)(nil)
var _ commands.GroupDetailsTransport = (*waAdapter)(nil)
