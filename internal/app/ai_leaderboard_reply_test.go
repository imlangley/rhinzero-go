// ai_leaderboard_reply_test.go — one real group turn end to end: a .rhin
// command through ingest → dispatcher → PEL engine → get_group_leaderboard →
// second model round → aiMentionReply → waAdapter.SendMentions, inspecting the
// exact outbound proto. The scripted provider is pipeline evidence (what the
// model was handed and what it returned), not model cognition.
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// leaderboardRuntimeLister is the trusted GroupLister the app already probes:
// fixed metadata + a verified LID-primary/PN-alt roster, while SendMentions goes
// through the REAL waAdapter (injected sendProto, no WA socket).
type leaderboardRuntimeLister struct {
	commands.GroupLister
	detail  commands.GroupDetail
	roster  []commands.GroupMemberName
	adapter *waAdapter
}

func (l leaderboardRuntimeLister) GroupInfo(context.Context, string, string) (commands.GroupDetail, error) {
	return l.detail, nil
}

func (l leaderboardRuntimeLister) GroupMembers(context.Context, string) ([]string, error) {
	out := make([]string, 0, len(l.roster))
	for _, m := range l.roster {
		out = append(out, m.JID)
	}
	return out, nil
}

func (l leaderboardRuntimeLister) GroupMemberNames(context.Context, string) ([]commands.GroupMemberName, error) {
	return l.roster, nil
}

func (l leaderboardRuntimeLister) SendMentions(ctx context.Context, chat, quotedID, quotedSender, text string, mentions []string) error {
	return l.adapter.SendMentions(ctx, chat, quotedID, quotedSender, text, mentions)
}

// leaderboardReplyProvider calls the leaderboard on the first round, then reads
// the exact tool result the engine handed back and answers with a synthetic
// ranked list of the mention handles.
type leaderboardReplyProvider struct {
	mu        sync.Mutex
	reqs      []ai.ChatRequest
	calls     int
	observed  []leaderboardReplyEntry
	total     int
	answer    string
	parseErr  string
	handleFor func(i int, e leaderboardReplyEntry) string
}

type leaderboardReplyEntry struct {
	JID      string `json:"jid"`
	Name     string `json:"name"`
	Mention  string `json:"mention"`
	Messages int64  `json:"messages"`
}

type leaderboardToolPage struct {
	Data struct {
		TotalEntries int                     `json:"totalEntries"`
		Entries      []leaderboardReplyEntry `json:"entries"`
	} `json:"data"`
}

func (p *leaderboardReplyProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reqs = append(p.reqs, req)
	p.calls++
	if p.calls == 1 {
		return ai.ChatResponse{Model: "fake-leaderboard", ToolCalls: []ai.ToolCall{{
			ID: "lb-call-1", Name: "get_group_leaderboard",
			Arguments: json.RawMessage(`{"metric":"messages","limit":5}`),
		}}}, nil
	}
	if p.answer == "" {
		p.parseErr = ""
		p.rankFromToolResult(req)
	}
	text := p.answer
	if text == "" {
		text = "belum ada data leaderboard."
	}
	return ai.ChatResponse{Model: "fake-leaderboard", Text: text}, nil
}

// rankFromToolResult records the leaderboard page the model actually received and
// builds the reply from it in the same order.
func (p *leaderboardReplyProvider) rankFromToolResult(req ai.ChatRequest) {
	var toolText string
	for _, msg := range req.Messages {
		if msg.Role == ai.RoleTool && msg.Name == "get_group_leaderboard" {
			toolText = msg.Text
		}
	}
	if toolText == "" {
		// A text-only tool batch is synthesized directly: the result arrives as
		// the engine's bounded evidence block, not as a second tool-role round.
		const marker = "[TOOL RESULT: get_group_leaderboard]\n"
		for _, msg := range req.Messages {
			if i := strings.Index(msg.Text, marker); i >= 0 {
				toolText = strings.TrimSpace(msg.Text[i+len(marker):])
				// The evidence block may append later facts; the leaderboard JSON
				// itself is one line.
				if j := strings.IndexByte(toolText, '\n'); j >= 0 {
					toolText = strings.TrimSpace(toolText[:j])
				}
			}
		}
	}
	if toolText == "" {
		var seen []string
		for _, msg := range req.Messages {
			seen = append(seen, string(msg.Role)+":"+msg.Name)
		}
		p.parseErr = "leaderboard tool result missing; messages=" + strings.Join(seen, ",")
		return
	}
	var parsed leaderboardToolPage
	if err := json.Unmarshal([]byte(toolText), &parsed); err != nil {
		p.parseErr = fmt.Sprintf("decode tool result: %v", err)
		return
	}
	p.observed = parsed.Data.Entries
	p.total = parsed.Data.TotalEntries
	parts := make([]string, 0, len(p.observed))
	for i, e := range p.observed {
		label := e.Name
		if label == "" {
			label = "member"
		}
		handle := e.Mention
		if p.handleFor != nil {
			handle = p.handleFor(i, e)
		}
		parts = append(parts, fmt.Sprintf("%d. %s %s", i+1, label, handle))
	}
	p.answer = "Top chat grup: " + strings.Join(parts, "; ")
}

// leaderboardFrame builds the inbound group command with a verified LID/PN pair
// and an unrelated inbound mention that must never ride the outbound reply.
func leaderboardFrame(id, chat, lid, phone, text, inboundMention string) *events.Message {
	chatJID, _ := types.ParseJID(chat)
	senderJID, _ := types.ParseJID(lid)
	info := types.MessageInfo{
		MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID, IsGroup: true},
		ID:            id,
		PushName:      "member",
	}
	if alt, err := types.ParseJID(phone); err == nil {
		info.SenderAlt = alt
	}
	leaf := &waE2E.ExtendedTextMessage{Text: proto.String(text)}
	if inboundMention != "" {
		leaf.ContextInfo = &waE2E.ContextInfo{MentionedJID: []string{inboundMention}}
	}
	return &events.Message{Info: info, Message: &waE2E.Message{ExtendedTextMessage: leaf}}
}

// TestAILeaderboardReplyMentionsRankedMembers is the user-visible regression:
// five members recorded under phone stats with a LID-primary roster, one real
// .rhin turn, one ranked answer that tags exactly those five people in order.
func TestAILeaderboardReplyMentionsRankedMembers(t *testing.T) {
	const group = "120363000000000888@g.us"
	const inboundID = "LB-REPLY-1"
	const inboundMention = "6287777777777@s.whatsapp.net"

	type member struct {
		lid, phone, name string
		messages         int64
	}
	// Ranking order is deliberately different from roster order; the asker is
	// last (their own command adds +1 message before the tool reads).
	members := []member{
		{lid: "99000000000001@lid", phone: "6281100000001@s.whatsapp.net", name: "Satu", messages: 50},
		{lid: "99000000000002@lid", phone: "6281100000002@s.whatsapp.net", name: "Dua", messages: 40},
		{lid: "99000000000003@lid", phone: "6281100000003@s.whatsapp.net", name: "Tiga", messages: 30},
		{lid: "99000000000004@lid", phone: "6281100000004@s.whatsapp.net", name: "Empat", messages: 20},
		{lid: "99000000000005@lid", phone: "6281100000005@s.whatsapp.net", name: "Lima", messages: 10},
	}
	unrelated := member{lid: "99000000000099@lid", phone: "6289999999999@s.whatsapp.net", name: "Bukan Ranking"}
	asker := members[len(members)-1]

	a, replies := nativeApp(t)
	nativeSeedUser(t, a, asker.phone)
	for _, m := range members {
		if err := a.Store.FlushGroupMemberStats(context.Background(), []store.GroupMemberStat{{
			GroupJID: group, MemberJID: m.phone, MsgCount: m.messages, LastSeenAt: 1764400000000,
		}}); err != nil {
			t.Fatalf("seed %s: %v", m.name, err)
		}
	}

	var sent []*waE2E.Message
	adapter := &waAdapter{db: a.Store, logger: a.Logger,
		sendProto: func(_ context.Context, _ types.JID, msg *waE2E.Message, _ *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
			sent = append(sent, msg)
			return wapkg.SendResult{ID: types.MessageID("wamid.lb-reply")}, nil
		}}

	roster := make([]commands.GroupMemberName, 0, len(members)+1)
	for _, m := range members {
		roster = append(roster, commands.GroupMemberName{JID: m.lid, AltJID: m.phone, Name: m.name})
	}
	roster = append(roster, commands.GroupMemberName{JID: unrelated.lid, AltJID: unrelated.phone, Name: unrelated.name})
	// Roster order is shuffled so a stable "roster order" answer cannot pass.
	roster[0], roster[2] = roster[2], roster[0]

	a.pending.cmdDeps.GroupLister = leaderboardRuntimeLister{
		detail: commands.GroupDetail{
			JID: group, Subject: "Ranking", Size: len(roster), Admins: []string{members[0].lid},
		},
		roster:  roster,
		adapter: adapter,
	}
	a.pending.cmdDeps.AIMentionReply = a.aiMentionReply
	// The scripted model answers with the phone form a human would recognize,
	// not the LID primary the tool reported: the mention lane must rewrite it.
	provider := &leaderboardReplyProvider{handleFor: func(i int, _ leaderboardReplyEntry) string {
		return "@" + strings.Split(members[i].phone, "@")[0]
	}}
	a.pending.cmdDeps.AI.Provider = provider

	frame := leaderboardFrame(inboundID, group, asker.lid, asker.phone, ".rhin mana top chat 1-5", inboundMention)
	if got := a.HandleInboundMessage(context.Background(), frame); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v", got)
	}

	// What the model was handed: all five ranked members, in order, with handles.
	if provider.parseErr != "" {
		t.Fatal(provider.parseErr)
	}
	if len(provider.observed) != 5 || provider.total != 5 {
		t.Fatalf("observed entries = %d total %d, want 5/5: %+v", len(provider.observed), provider.total, provider.observed)
	}
	for i, m := range members {
		got := provider.observed[i]
		if got.JID != m.lid || got.Mention != "@"+strings.Split(m.lid, "@")[0] || got.Name != m.name {
			t.Fatalf("observed %d = %+v, want %s/%s", i, got, m.lid, m.name)
		}
	}
	if want := int64(11); provider.observed[4].Messages != want {
		t.Fatalf("asker messages = %d, want %d (seeded 10 + this command)", provider.observed[4].Messages, want)
	}

	// The final answer was delivered exactly once, through the mention send.
	if len(replies.texts) != 0 {
		t.Fatalf("plain-text fallback also delivered: %v", replies.texts)
	}
	if len(sent) != 1 {
		t.Fatalf("outbound sends = %d, want exactly one mention reply", len(sent))
	}
	ext := sent[0].GetExtendedTextMessage()
	if ext == nil {
		t.Fatalf("outbound is not extended text: %+v", sent[0])
	}
	// The model wrote phone-form handles; the sent body must carry the primary
	// LID handles that MentionedJID tags, in the same ranked order.
	wantParts := make([]string, 0, len(members))
	for i, m := range members {
		wantParts = append(wantParts, fmt.Sprintf("%d. %s @%s", i+1, m.name, strings.Split(m.lid, "@")[0]))
	}
	wantText := "Top chat grup: " + strings.Join(wantParts, "; ")
	if got := ext.GetText(); got != wantText {
		t.Fatalf("outbound text = %q, want the rewritten ranked answer %q", got, wantText)
	}
	if !strings.Contains(provider.answer, "@"+strings.Split(members[0].phone, "@")[0]) {
		t.Fatalf("scripted answer did not use a phone form: %q", provider.answer)
	}
	for _, m := range members {
		if strings.Contains(ext.GetText(), "@"+strings.Split(m.phone, "@")[0]) {
			t.Fatalf("phone form stayed in the tag body: %q", ext.GetText())
		}
	}

	ci := ext.GetContextInfo()
	if ci == nil {
		t.Fatal("mention reply carries no ContextInfo")
	}
	wantMentions := make([]string, 0, len(members))
	for _, m := range members {
		wantMentions = append(wantMentions, m.lid)
	}
	if got := strings.Join(ci.GetMentionedJID(), ","); got != strings.Join(wantMentions, ",") {
		t.Fatalf("MentionedJID = %v, want the five ranked primaries %v", ci.GetMentionedJID(), wantMentions)
	}
	// Exact body <-> MentionedJID match: every tagged JID owns one @token, and
	// the body carries no other @token.
	for _, jid := range ci.GetMentionedJID() {
		if !strings.Contains(ext.GetText(), "@"+strings.Split(jid, "@")[0]) {
			t.Fatalf("MentionedJID %q has no matching body token: %q", jid, ext.GetText())
		}
	}
	if got := strings.Count(ext.GetText(), "@"); got != len(wantMentions) {
		t.Fatalf("body @tokens = %d, want %d: %q", got, len(wantMentions), ext.GetText())
	}
	for _, jid := range ci.GetMentionedJID() {
		if jid == unrelated.lid || jid == unrelated.phone || jid == inboundMention {
			t.Fatalf("MentionedJID copied an unrelated/inbound identity: %q", jid)
		}
	}

	// The quote points at the invoking command's own wire identity, and the
	// embedded leaf carries no copied ContextInfo/mention list.
	if ci.GetStanzaID() != inboundID || ci.GetParticipant() != asker.lid {
		t.Fatalf("quote key = %q/%q, want %q/%q", ci.GetStanzaID(), ci.GetParticipant(), inboundID, asker.lid)
	}
	quoted := ci.GetQuotedMessage()
	if quoted == nil || quoted.GetExtendedTextMessage() == nil {
		t.Fatalf("quoted leaf = %+v", quoted)
	}
	if quoted.GetExtendedTextMessage().GetContextInfo() != nil || quoted.GetMessageContextInfo() != nil {
		t.Fatalf("quoted leaf kept an inbound ContextInfo: %+v", quoted)
	}
	if got := quoted.GetExtendedTextMessage().GetText(); got != ".rhin mana top chat 1-5" {
		t.Fatalf("quoted leaf text = %q", got)
	}

	nativeAssertOneCharge(t, a)
}
