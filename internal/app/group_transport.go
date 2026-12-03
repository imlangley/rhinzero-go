// group_transport.go — narrow WhatsApp group surfaces the read-only group
// commands need beyond GroupActionTransport: joined-group listing (.listgc),
// group metadata (.infogc), member listing (.tagall/.hidetag) and group leave
// (.leave). Implemented on waAdapter in the same package; adapter.go is a
// separate lane's file and is never edited here.
package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// groupListCacheTTL bounds how often the joined-group IQ repeats. The query is
// server-side and answers 429 when tapped repeatedly; one batch already carries
// every subject, so no per-group info call is needed.
const groupListCacheTTL = 10 * time.Minute

// ListGroups returns every group the bot is a participant in
// (whatsmeow GetJoinedGroups; v1 listgc equivalent).
func (w *waAdapter) ListGroups(ctx context.Context) ([]commands.GroupSummary, error) {
	if cached, ok := w.cachedGroups(); ok {
		return cached, nil
	}
	fetch := w.joinedGroups
	if fetch == nil {
		if w.client == nil {
			return nil, fmt.Errorf("wa adapter: list groups: no whatsmeow client")
		}
		fetch = w.client.GetJoinedGroups
	}
	infos, err := fetch(ctx)
	if err != nil {
		if errors.Is(err, whatsmeow.ErrIQRateOverLimit) {
			return nil, fmt.Errorf("%w: wa adapter: list groups: %w", commands.ErrGroupListRateLimited, err)
		}
		return nil, fmt.Errorf("wa adapter: list groups: %w", err)
	}
	out := make([]commands.GroupSummary, 0, len(infos))
	for _, gi := range infos {
		out = append(out, commands.GroupSummary{JID: gi.JID.String(), Subject: gi.Name, Created: gi.GroupCreated})
	}
	w.storeGroups(out)
	return out, nil
}

func (w *waAdapter) cachedGroups() ([]commands.GroupSummary, bool) {
	w.groupListMu.Lock()
	defer w.groupListMu.Unlock()
	if w.groupListAt.IsZero() || time.Since(w.groupListAt) > groupListCacheTTL {
		return nil, false
	}
	return append([]commands.GroupSummary(nil), w.groupListData...), true
}

func (w *waAdapter) storeGroups(groups []commands.GroupSummary) {
	w.groupListMu.Lock()
	defer w.groupListMu.Unlock()
	w.groupListAt = time.Now()
	w.groupListData = append([]commands.GroupSummary(nil), groups...)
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
		if p.JID.String() == botJID {
			rec.IsBotAdmin = p.IsAdmin || p.IsSuperAdmin
		}
		if viewerJID != "" && p.JID.String() == viewerJID {
			rec.IsUserAdmin = p.IsAdmin || p.IsSuperAdmin
		}
	}
	return rec
}

// GroupInfo fetches one group's metadata, tagged with the bot's + viewer's
// admin status (v1 infogc renders both). whatsmeow's GetGroupInfo always issues
// the group IQ (no local metadata cache), so the disappearing timer (SECONDS)
// and parsed join-approval state are live values, not stale defaults.
func (w *waAdapter) GroupInfo(ctx context.Context, groupJID, viewerJID string) (commands.GroupDetail, error) {
	gi, err := w.client.GetGroupInfo(ctx, parseJID(groupJID))
	if err != nil {
		return commands.GroupDetail{}, fmt.Errorf("wa adapter: group info: %w", err)
	}
	return groupDetailFromInfo(gi, w.botJID, viewerJID), nil
}

// GroupMembers returns every participant JID of one group.
func (w *waAdapter) GroupMembers(ctx context.Context, groupJID string) ([]string, error) {
	gi, err := w.client.GetGroupInfo(ctx, parseJID(groupJID))
	if err != nil {
		return nil, fmt.Errorf("wa adapter: group members: %w", err)
	}
	out := make([]string, 0, len(gi.Participants))
	for _, p := range gi.Participants {
		out = append(out, p.JID.String())
	}
	return out, nil
}

// groupRosterMax bounds one roster read; WhatsApp caps a group well below this.
const groupRosterMax = 1024

// GroupMemberNames returns one bounded roster with optional display names
// (whatsmeow GroupParticipant.DisplayName). Device suffixes are stripped and
// only s.whatsapp.net / lid identities are kept; no About, phone or profile
// fields are read.
func (w *waAdapter) GroupMemberNames(ctx context.Context, groupJID string) ([]commands.GroupMemberName, error) {
	gi, err := w.client.GetGroupInfo(ctx, parseJID(groupJID))
	if err != nil {
		return nil, fmt.Errorf("wa adapter: group member names: %w", err)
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
		out = append(out, commands.GroupMemberName{JID: s, Name: p.DisplayName})
		if len(out) >= groupRosterMax {
			break
		}
	}
	return out, nil
}

// SendMentions sends text with ContextInfo mentions (v1 sendMessage {text,
// mentions}); quotedID quotes the invoking command when non-empty. The quote
// (leaf + participant) is resolved from the dispatch envelope via quoteFor so a
// mention reply bubbles under the real message, not a fabricated one.
func (w *waAdapter) SendMentions(ctx context.Context, chatJID, quotedID, quotedSender, text string, mentions []string) error {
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
var _ commands.GroupDetailsTransport = (*waAdapter)(nil)
