package app

import (
	"context"
	"encoding/json"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// scriptedMemoryProvider emits one tool call on the first completion, then a
// plain reply, so the real engine->catalog->store path runs hermetically.
type scriptedMemoryProvider struct {
	reqs []ai.ChatRequest
	call *ai.ToolCall
	text string
}

func (p *scriptedMemoryProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	p.reqs = append(p.reqs, req)
	if len(p.reqs) == 1 && p.call != nil {
		return ai.ChatResponse{FinishReason: "tool_calls", ToolCalls: []ai.ToolCall{*p.call}, Model: "test"}, nil
	}
	return ai.ChatResponse{Text: p.text, FinishReason: "stop", Model: "test"}, nil
}

func wireMemoryProvider(t *testing.T, a *App, p *scriptedMemoryProvider) {
	t.Helper()
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	if deps == nil || deps.AI == nil {
		t.Fatal("runtime did not wire the AI engine")
	}
	deps.AI.Provider = p
	cache, err := composer.NewPersonaCache("../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	deps.AI.Prompt.Cache = cache
}

func runMemoryTurn(t *testing.T, a *App, p *scriptedMemoryProvider, env ingest.Envelope, text string) {
	t.Helper()
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	req := pel.TurnRequest{
		ChatJID: env.ChatJID, SenderJID: env.SenderJID, Text: text,
		ToolContext: ai.ToolContext{IsGroup: env.IsGroup},
	}
	if _, err := deps.AI.RunTurn(dispatch.WithReplyEnvelope(context.Background(), env), req); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(p.reqs) == 0 {
		t.Fatal("provider was not called")
	}
}

func offeredTool(req ai.ChatRequest, name string) bool {
	for _, spec := range req.Tools {
		if spec.Name == name {
			return true
		}
	}
	return false
}

func systemText(req ai.ChatRequest) string {
	var b strings.Builder
	for _, msg := range req.Messages {
		if msg.Role == ai.RoleSystem {
			b.WriteString(msg.Text)
		}
	}
	return b.String()
}

func memorySaveCall(value string) *ai.ToolCall {
	args, _ := json.Marshal(map[string]any{"facts": []map[string]string{{"key": "panggilan", "value": value}}})
	return &ai.ToolCall{ID: "mem-1", Name: "memory_save", Arguments: args}
}

func TestAIParityMemoryEngineConsent(t *testing.T) {
	const owner = "62811@s.whatsapp.net"
	cases := []struct {
		name  string
		env   ingest.Envelope
		text  string
		allow bool
	}{
		{
			name:  "explicit self memory",
			env:   ingest.Envelope{ChatJID: owner, SenderJID: owner, RawText: "ingat ya, panggil gua budi"},
			text:  "ingat ya, panggil gua budi",
			allow: true,
		},
		{
			name:  "plain statement",
			env:   ingest.Envelope{ChatJID: owner, SenderJID: owner, RawText: "gue budi, kerja di toko"},
			text:  "gue budi, kerja di toko",
			allow: true,
		},
		{
			name: "negation",
			env:  ingest.Envelope{ChatJID: owner, SenderJID: owner, RawText: "jangan simpan apa-apa"},
			text: "jangan simpan apa-apa",
		},
		{
			name: "quote from someone else",
			env: ingest.Envelope{
				ChatJID: owner, SenderJID: owner, RawText: "halo bot",
				Quoted: &ingest.QuotedMessage{Text: "ingat panggil gua bang", StanzaID: "q1", Participant: "62899@s.whatsapp.net"},
			},
			text: "halo bot",
		},
		{
			name: "own quote",
			env: ingest.Envelope{
				ChatJID: owner, SenderJID: owner, RawText: "itu nama gue",
				Quoted: &ingest.QuotedMessage{Text: "budi", StanzaID: "q2", Participant: owner},
			},
			text:  "itu nama gue",
			allow: true,
		},
		{
			name: "forwarded text",
			env: ingest.Envelope{
				ChatJID: owner, SenderJID: owner, RawText: "id ff gue 123456789012",
				Raw: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
					Text:        proto.String("id ff gue 123456789012"),
					ContextInfo: &waE2E.ContextInfo{IsForwarded: proto.Bool(true)},
				}},
			},
			text: "id ff gue 123456789012",
		},
		{
			name: "document caption",
			env: ingest.Envelope{
				ChatJID: owner, SenderJID: owner, RawText: "ingat panggil gua budi",
				Media: ingest.MediaInfo{Kind: ingest.MediaDocument},
			},
			text: "ingat panggil gua budi",
		},
		{
			name: "group denied",
			env: ingest.Envelope{
				ChatJID: "120363000000000088@g.us", SenderJID: "62811@lid", IsGroup: true,
				RawText: "ingat panggil gua budi",
			},
			text: "ingat panggil gua budi",
		},
		{
			name: "cross scope DM",
			env: ingest.Envelope{
				ChatJID: "62899@s.whatsapp.net", SenderJID: owner, RawText: "ingat panggil gua budi",
			},
			text: "ingat panggil gua budi",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := e2eApp(t)
			p := &scriptedMemoryProvider{call: memorySaveCall("budi"), text: "oke"}
			wireMemoryProvider(t, a, p)
			runMemoryTurn(t, a, p, tc.env, tc.text)
			if got := offeredTool(p.reqs[0], "memory_save"); got != tc.allow {
				t.Fatalf("memory_save offered = %v, want %v", got, tc.allow)
			}
			chat, sender := tc.env.ChatJID, tc.env.SenderJID
			facts, err := a.Store.ListUserFacts(context.Background(), chat, sender)
			if tc.allow {
				if err != nil || len(facts) != 1 || facts[0].Value != "budi" {
					t.Fatalf("consented fact not stored: %+v err %v", facts, err)
				}
			} else if err == nil && len(facts) != 0 {
				t.Fatalf("unconsented fact stored: %+v", facts)
			}
		})
	}
}

func TestAIParityMemoryFactsReaderScope(t *testing.T) {
	const owner = "62811@s.whatsapp.net"
	a, _ := e2eApp(t)
	if _, err := a.Store.UpsertUserFacts(context.Background(), owner, owner, []store.UserFact{
		{Key: "panggilan", Value: "budi"},
	}); err != nil {
		t.Fatalf("seed facts: %v", err)
	}
	p := &scriptedMemoryProvider{text: "halo juga"}
	wireMemoryProvider(t, a, p)
	runMemoryTurn(t, a, p, ingest.Envelope{ChatJID: owner, SenderJID: owner, RawText: "halo bot"}, "halo bot")
	sys := systemText(p.reqs[0])
	for _, want := range []string{"[USER FACTS", "PRIVATE SELF MEMORY", "panggilan", "budi"} {
		if !strings.Contains(sys, want) {
			t.Fatalf("DM facts prompt missing %q:\n%s", want, sys)
		}
	}

	group := "120363000000000077@g.us"
	if _, err := a.Store.UpsertUserFacts(context.Background(), group, "62811@lid", []store.UserFact{
		{Key: "panggilan", Value: "rahasia-grup"},
	}); err != nil {
		t.Fatalf("seed group facts: %v", err)
	}
	p2 := &scriptedMemoryProvider{text: "oke"}
	wireMemoryProvider(t, a, p2)
	runMemoryTurn(t, a, p2, ingest.Envelope{ChatJID: group, SenderJID: "62811@lid", IsGroup: true, RawText: "halo"}, "halo")
	if sys := systemText(p2.reqs[0]); strings.Contains(sys, "[USER FACTS") || strings.Contains(sys, "rahasia-grup") {
		t.Fatalf("group turn leaked private facts:\n%s", sys)
	}
}
