// group_transport.go — narrow WhatsApp group surfaces the read-only group
// commands need beyond GroupActionTransport: joined-group listing (.listgc),
// group metadata (.infogc), member listing (.tagall/.hidetag) and group leave
// (.leave). Implemented on waAdapter in the same package; adapter.go is a
// separate lane's file and is never edited here.
package app

import (
	"context"
	"fmt"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// ListGroups returns every group the bot is a participant in
// (whatsmeow GetJoinedGroups; v1 listgc equivalent).
func (w *waAdapter) ListGroups(ctx context.Context) ([]commands.GroupSummary, error) {
	infos, err := w.client.GetJoinedGroups(ctx)
	if err != nil {
		return nil, fmt.Errorf("wa adapter: list groups: %w", err)
	}
	out := make([]commands.GroupSummary, 0, len(infos))
	for _, gi := range infos {
		out = append(out, commands.GroupSummary{JID: gi.JID.String(), Subject: gi.Name, Created: gi.GroupCreated})
	}
	return out, nil
}

// GroupInfo fetches one group's metadata, tagged with the bot's + viewer's
// admin status (v1 infogc renders both).
func (w *waAdapter) GroupInfo(ctx context.Context, groupJID, viewerJID string) (commands.GroupDetail, error) {
	gi, err := w.client.GetGroupInfo(ctx, parseJID(groupJID))
	if err != nil {
		return commands.GroupDetail{}, fmt.Errorf("wa adapter: group info: %w", err)
	}
	rec := commands.GroupDetail{
		JID:      gi.JID.String(),
		Subject:  gi.Name,
		Topic:    gi.Topic,
		Created:  gi.GroupCreated,
		Size:     gi.ParticipantCount,
		Announce: gi.IsAnnounce,
		Locked:   gi.IsLocked,
	}
	if !gi.OwnerJID.IsZero() {
		rec.Owner = gi.OwnerJID.String()
	}
	for _, p := range gi.Participants {
		if p.IsAdmin || p.IsSuperAdmin {
			rec.Admins = append(rec.Admins, p.JID.String())
		}
		if p.JID.String() == w.botJID {
			rec.IsBotAdmin = p.IsAdmin || p.IsSuperAdmin
		}
		if viewerJID != "" && p.JID.String() == viewerJID {
			rec.IsUserAdmin = p.IsAdmin || p.IsSuperAdmin
		}
	}
	return rec, nil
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

var _ commands.GroupLister = (*waAdapter)(nil)
