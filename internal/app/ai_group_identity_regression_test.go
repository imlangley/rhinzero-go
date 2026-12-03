// ai_group_identity_regression_test.go — device regression for group info,
// group stats, leaderboard and self info under LID-addressed rosters.
//
// WhatsApp authenticates a stanza with the sender's PN plus the verified LID
// (SenderAlt), while a group roster lists one form per participant. The app
// backend may therefore answer with the sender's own PN form only when the
// matched reply frame proves that exact pair for that exact chat. Everything
// else — outsiders, stale/foreign frames, missing pairs, foreign tags — stays
// fail-closed, and PN/LID forms are never equated by their digits.

package app

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// scriptedToolProvider answers the planning round with one tool call and plain
// text afterwards, recording every request so the test reads the exact tool
// result the model was handed.
type scriptedToolProvider struct {
	mu    sync.Mutex
	tool  string
	args  string
	reply string
	reqs  []ai.ChatRequest
	calls int
}

func (p *scriptedToolProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reqs = append(p.reqs, req)
	p.calls++
	if p.calls == 1 {
		return ai.ChatResponse{Model: "fake-tools", ToolCalls: []ai.ToolCall{{
			ID: "call-1", Name: p.tool, Arguments: json.RawMessage(p.args),
		}}}, nil
	}
	return ai.ChatResponse{Model: "fake-tools", Text: p.reply}, nil
}

func (p *scriptedToolProvider) toolTexts() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, req := range p.reqs {
		for _, msg := range req.Messages {
			if msg.Role == ai.RoleTool && msg.Name == p.tool {
				out = append(out, msg.Text)
			}
		}
	}
	return out
}

// groupFrame builds a group text frame with the stanza's verified PN/LID pair.
func groupFrame(id, chat, phone, lid, text string) *events.Message {
	chatJID, _ := types.ParseJID(chat)
	senderJID, _ := types.ParseJID(phone)
	info := types.MessageInfo{
		MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID, IsGroup: true},
		ID:            id,
		PushName:      "member",
	}
	if lid != "" {
		if alt, err := types.ParseJID(lid); err == nil {
			info.SenderAlt = alt
		}
	}
	return &events.Message{Info: info, Message: &waE2E.Message{Conversation: proto.String(text)}}
}

// groupAI wires a headless app with an LID-addressed roster and the persona
// cache the AI turns need.
func groupAI(t *testing.T, a *App, chat, lid string) {
	t.Helper()
	a.pending.cmdDeps.GroupLister = fakeToolGroupLister{
		info: commands.GroupDetail{
			JID: chat, Subject: "Regresi", Size: 2, Admins: []string{lid},
		},
		members: []string{lid, "6282222222222@s.whatsapp.net"},
	}
	cache, err := composer.NewPersonaCache("../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	a.pending.cmdDeps.AI.Prompt.Cache = cache
}

// ingestEnvelopeFor is the frame facts the dispatcher would attach to ctx.
func ingestEnvelopeFor(t *testing.T, chat, phone, lid string) ingest.Envelope {
	t.Helper()
	return ingest.Envelope{ChatJID: chat, SenderJID: phone, SenderLID: lid, IsGroup: true}
}

func TestGroupIdentityToolsUseVerifiedStanzaPair(t *testing.T) {
	a, _ := e2eApp(t)
	const group = "120363000000000777@g.us"
	const phone = "6281111111111@s.whatsapp.net"
	const lid = "99000000000077@lid"
	if _, err := a.Store.GetOrCreateProfile(context.Background(), phone, "Rhin"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	groupAI(t, a, group, lid)

	cases := []struct {
		name   string
		tool   string
		args   string
		want   []string
		reject []string
	}{
		{
			name: "group_info", tool: "get_group_info", args: `{}`,
			want:   []string{"Group: Regresi", "Members: 2", phone},
			reject: []string{"Tool failed", "membership not verified", lid},
		},
		{
			name: "group_stats", tool: "get_group_stats", args: `{}`,
			want:   []string{`"ok":true`, `"memberCount":2`},
			reject: []string{"Tool failed", "not verified", "credits", "plan"},
		},
		{
			name: "leaderboard", tool: "get_group_leaderboard", args: `{"metric":"messages"}`,
			want:   []string{`"ok":true`, `"metric":"messages"`},
			reject: []string{"Tool failed", "not verified", "credits"},
		},
		{
			name: "self_info", tool: "get_user_info", args: `{"user_tag":"` + phone + `"}`,
			want:   []string{"User: @6281111111111", "Role: admin", "Rhin"},
			reject: []string{"Tool failed", "not verified", lid},
		},
	}
	for i, tc := range cases {
		p := &scriptedToolProvider{tool: tc.tool, args: tc.args, reply: "oke"}
		a.pending.cmdDeps.AI.Provider = p
		evt := groupFrame("pair-"+string(rune('a'+i)), group, phone, lid, ".rhin cek")
		if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
			t.Fatalf("%s inbound = %v", tc.name, got)
		}
		out := p.toolTexts()
		if len(out) != 1 {
			t.Fatalf("%s tool results = %v", tc.name, out)
		}
		for _, want := range tc.want {
			if !strings.Contains(out[0], want) {
				t.Fatalf("%s missing %q: %s", tc.name, want, out[0])
			}
		}
		for _, bad := range tc.reject {
			if strings.Contains(out[0], bad) {
				t.Fatalf("%s contains %q: %s", tc.name, bad, out[0])
			}
		}
	}

	// Same digits, other namespace: an explicit tag never resolves to the
	// viewer, even with a verified pair.
	p := &scriptedToolProvider{tool: "get_user_info", args: `{"user_tag":"6281111111111@lid"}`, reply: "oke"}
	a.pending.cmdDeps.AI.Provider = p
	if got := a.HandleInboundMessage(context.Background(), groupFrame("pair-cross", group, phone, lid, ".rhin cek")); got != dispatch.ResultOK {
		t.Fatalf("cross-namespace inbound = %v", got)
	}
	if out := p.toolTexts(); len(out) != 1 || !strings.Contains(out[0], "not verified") {
		t.Fatalf("cross-namespace tag must stay denied: %v", out)
	}
}

func TestGroupIdentityToolsAllowCurrentFrameButDenyForeignTargets(t *testing.T) {
	a, _ := e2eApp(t)
	const group = "120363000000000778@g.us"
	const phone = "6281111111111@s.whatsapp.net"
	const lid = "99000000000078@lid"
	groupAI(t, a, group, lid)

	// The admitted group frame itself is enough for current-group metadata; a
	// missing cross-namespace pair must not turn a group-wide read into a false
	// membership denial. No identity is inferred from matching digits.
	p := &scriptedToolProvider{tool: "get_group_info", args: `{}`, reply: "oke"}
	a.pending.cmdDeps.AI.Provider = p
	if got := a.HandleInboundMessage(context.Background(), groupFrame("no-pair", group, phone, "", ".rhin cek")); got != dispatch.ResultOK {
		t.Fatalf("no-pair inbound = %v", got)
	}
	if out := p.toolTexts(); len(out) != 1 || !strings.Contains(out[0], "Group:") {
		t.Fatalf("current group metadata should use the admitted chat: %v", out)
	}

	// Group-wide activity is visible to every admitted participant, but an
	// explicit foreign profile lookup still requires roster verification.
	p = &scriptedToolProvider{tool: "get_user_info", args: `{"user_tag":"6289999999999@s.whatsapp.net"}`, reply: "oke"}
	a.pending.cmdDeps.AI.Provider = p
	outsider := groupFrame("outsider", group, "6289999999999@s.whatsapp.net", "99000000000099@lid", ".rhin cek")
	if got := a.HandleInboundMessage(context.Background(), outsider); got != dispatch.ResultOK {
		t.Fatalf("outsider inbound = %v", got)
	}
	if out := p.toolTexts(); len(out) != 1 || !strings.Contains(out[0], "not verified") {
		t.Fatalf("outsider must stay denied: %v", out)
	}
}

func TestGroupIdentityBackendRejectsMismatchedFrame(t *testing.T) {
	a, _ := e2eApp(t)
	const group = "120363000000000779@g.us"
	const phone = "6281111111111@s.whatsapp.net"
	const lid = "99000000000079@lid"
	deps := &commands.Deps{GroupLister: fakeToolGroupLister{
		info:    commands.GroupDetail{JID: group, Size: 2, Admins: []string{lid}},
		members: []string{lid, "6282222222222@s.whatsapp.net"},
	}}

	// Envelope for another chat: the pair proves nothing here.
	other := ingestEnvelopeFor(t, "120363000000000999@g.us", phone, lid)
	info, err := a.aiGroupInfoBackend(dispatch.WithReplyEnvelope(context.Background(), other), deps, group, phone)
	if err != nil {
		t.Fatalf("group info: %v", err)
	}
	if strings.Contains(strings.Join(info.Members, ","), phone) || info.AdminCount != 1 {
		t.Fatalf("foreign frame normalized the roster: %+v", info)
	}

	// Envelope for another sender: the viewer is not the authenticated actor.
	foreignSender := ingestEnvelopeFor(t, group, "6282222222222@s.whatsapp.net", "99000000000022@lid")
	info, err = a.aiGroupInfoBackend(dispatch.WithReplyEnvelope(context.Background(), foreignSender), deps, group, phone)
	if err != nil {
		t.Fatalf("group info: %v", err)
	}
	if strings.Contains(strings.Join(info.Members, ","), phone) {
		t.Fatalf("foreign sender normalized the viewer: %+v", info)
	}

	// A roster that already lists both forms collapses to one PN entry and the
	// admin count does not double.
	deps.GroupLister = fakeToolGroupLister{
		info:    commands.GroupDetail{JID: group, Size: 3, Admins: []string{lid, phone}},
		members: []string{lid, phone, "6282222222222@s.whatsapp.net"},
	}
	matched := ingestEnvelopeFor(t, group, phone, lid)
	info, err = a.aiGroupInfoBackend(dispatch.WithReplyEnvelope(context.Background(), matched), deps, group, phone)
	if err != nil {
		t.Fatalf("group info: %v", err)
	}
	seen := 0
	for _, m := range info.Members {
		if m == phone {
			seen++
		}
	}
	if seen != 1 || info.AdminCount != 1 || len(info.Admins) != 1 || info.Admins[0] != phone {
		t.Fatalf("pair collapse duplicated the viewer: %+v", info)
	}
}
