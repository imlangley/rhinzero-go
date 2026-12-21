package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// privacyGroups fakes both the dispatcher's GroupInspector and the commands'
// GroupLister/GroupStatusSender so a real .upswgc dispatch passes its guards
// and reaches the replay-provenance check with a working publish seam.
type privacyGroups struct {
	sent []commands.GroupStatusSpec
}

func (p *privacyGroups) IsGroupAdmin(context.Context, string, string) (bool, bool, error) {
	return true, true, nil
}
func (p *privacyGroups) IsCommandBanned(context.Context, string, string) (bool, error) {
	return false, nil
}
func (p *privacyGroups) ListGroups(context.Context) ([]commands.GroupSummary, error) {
	return nil, nil
}
func (p *privacyGroups) GroupInfo(context.Context, string, string) (commands.GroupDetail, error) {
	return commands.GroupDetail{IsUserAdmin: true, IsBotAdmin: true}, nil
}
func (p *privacyGroups) GroupMembers(context.Context, string) ([]string, error) {
	return nil, nil
}
func (p *privacyGroups) LeaveGroup(context.Context, string) error { return nil }
func (p *privacyGroups) SendMentions(context.Context, string, string, string, string, []string) error {
	return nil
}
func (p *privacyGroups) SendGroupStatus(_ context.Context, _ string, spec commands.GroupStatusSpec) error {
	p.sent = append(p.sent, spec)
	return nil
}

// seedViewOnceCache writes one retained leaf through the live cache.
func seedViewOnceCache(t *testing.T, a *App, chat, id string, leaf *waE2E.Message) {
	t.Helper()
	a.mu.Lock()
	c := a.pending.viewOnce
	a.mu.Unlock()
	if err := c.remember(context.Background(), chat, id, leaf, time.Now()); err != nil {
		t.Fatalf("seed cache: %v", err)
	}
}

// quotedEvent builds a text command whose only media is a stanza-id quote.
func quotedEvent(base func(id, chat, sender, text string) *events.Message, id, chat, sender, text, target string) *events.Message {
	evt := base(id, chat, sender, text)
	evt.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String(text),
		ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String(target)},
	}}
	return evt
}

// TestViewOnceCachedWrapperRefusedByGroupStatus proves the retrieval wrapper is
// seen by .upswgc's replay guard: the retained leaf has NO view-once flag, yet
// the hydrated quote is refused before any download or publication.
func TestViewOnceCachedWrapperRefusedByGroupStatus(t *testing.T) {
	a, replies := e2eApp(t)
	pg := &privacyGroups{}
	a.mu.Lock()
	a.pending.dispatcher.Groups = pg
	a.pending.cmdDeps.GroupLister = pg
	a.mu.Unlock()
	cap, _ := wireViewOnceSticker(t, a, bridgePNG(t))

	group := "6282222222222@g.us"
	sender := "6283333333333@s.whatsapp.net"
	leaf := &waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/vo-private", "")}
	seedViewOnceCache(t, a, group, "VO-PRIV", leaf)

	evt := quotedEvent(groupEvent, "GC-1", group, sender, ".upswgc", "VO-PRIV")
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK (usage)", got)
	}
	if len(pg.sent) != 0 {
		t.Fatalf("status published %d times, want 0", len(pg.sent))
	}
	if len(cap.leaves) != 0 {
		t.Fatalf("downloads = %d, want 0", len(cap.leaves))
	}
	if !strings.Contains(strings.Join(replies.texts, " "), "sekali lihat") {
		t.Fatalf("replies = %q, want the replay refusal", replies.texts)
	}
}

// TestViewOnceCachedWrapperRefusedBySetResponse proves .setrespon cannot persist
// the hydrated view-once wrapper as a custom response.
func TestViewOnceCachedWrapperRefusedBySetResponse(t *testing.T) {
	a, replies := e2eApp(t)
	a.Env.BotOwnerNumbers = []string{"6281111111111"}
	wireViewOnceSticker(t, a, bridgePNG(t))

	dm := "6281111111111@s.whatsapp.net"
	leaf := &waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/vo-private", "")}
	seedViewOnceCache(t, a, dm, "VO-PRIV", leaf)

	evt := quotedEvent(dmEvent, "SR-1", dm, dm, ".setrespon halo", "VO-PRIV")
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK (usage)", got)
	}
	keys, err := a.Store.ListCustomResponseKeys(context.Background(), dm)
	if err != nil {
		t.Fatalf("list custom responses: %v", err)
	}
	if len(keys) != 0 {
		t.Fatalf("custom response persisted: %v", keys)
	}
	if !strings.Contains(strings.Join(replies.texts, " "), "sekali lihat") {
		t.Fatalf("replies = %q, want the custom refusal", replies.texts)
	}
}

// TestViewOnceRvoRoutesCachedWrapper proves .rvo recognizes the retrieval
// wrapper directly (no second lookup needed) and downloads the retained leaf.
func TestViewOnceRvoRoutesCachedWrapper(t *testing.T) {
	a, _ := e2eApp(t)
	a.Env.BotOwnerNumbers = []string{"6281111111111"}
	cap, _ := wireViewOnceSticker(t, a, bridgePNG(t))

	dm := "6281111111111@s.whatsapp.net"
	leaf := &waE2E.Message{ImageMessage: viewOnceLeafImage("/v1/media/vo-rvo", "")}
	seedViewOnceCache(t, a, dm, "VO-RVO", leaf)

	evt := dmEvent("RVO-1", dm, dm, ".rvo")
	evt.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String(".rvo"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:    proto.String("VO-RVO"),
			Participant: proto.String(dm),
		},
	}}
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	if len(cap.leaves) != 1 {
		t.Fatalf("downloads = %d, want 1", len(cap.leaves))
	}
	assertImageLeaf(t, cap.leaves[0], "/v1/media/vo-rvo")
	if cap.sendCalls != 1 {
		t.Fatalf("sends = %d, want 1", cap.sendCalls)
	}
}
