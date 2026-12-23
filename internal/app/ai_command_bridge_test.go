package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestAIParityCommandBridgeRuntimeWiring(t *testing.T) {
	a, replies := e2eApp(t)
	wirePassive(t, a, "unused", false)
	p := &scriptedMemoryProvider{call: &ai.ToolCall{ID: "action-one", Name: "action_checklist",
		Arguments: json.RawMessage(`{"action":"add","title":"Belanja","items":["beras","telur"]}`)}}
	wireMemoryProvider(t, a, p)
	event := dmEvent("bridge-checklist", passiveUser, passiveUser, "bikin checklist belanja beras dan telur")
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultOK {
		t.Fatalf("dispatch=%v", got)
	}
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_checklist") {
		t.Fatal("actual action was not offered or synthesis ran after delivery")
	}
	lists, err := a.Store.ListChecklists(context.Background(), passiveUser, 10)
	if err != nil || len(lists) != 1 || len(lists[0].Items) != 2 {
		t.Fatalf("checklists=%+v err=%v", lists, err)
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "checklist-nya udah gua simpan") {
		t.Fatalf("terminal reply=%q", replies.texts)
	}
	ledger := passiveLedger(t, a)
	if len(ledger) != 2 {
		t.Fatalf("ledger=%+v", ledger)
	}
	for _, row := range ledger {
		if row.Cost != 1 || row.Status != "committed" {
			t.Fatalf("additive lease=%+v", row)
		}
	}
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("replay=%v", got)
	}
	lists, _ = a.Store.ListChecklists(context.Background(), passiveUser, 10)
	if len(lists) != 1 || len(passiveLedger(t, a)) != 2 || len(replies.texts) != 1 {
		t.Fatal("redelivery replayed the action or charged again")
	}
}

func TestAIParityActionSourceBoundaries(t *testing.T) {
	env := ingest.Envelope{ChatJID: "group@g.us", SenderJID: "requester@lid", MentionedJIDs: []string{"123@lid", "456@s.whatsapp.net"}, URLs: []string{"https://example.com/exact"},
		Quoted: &ingest.QuotedMessage{Participant: "quoted@lid", Text: "https://example.com/quoted"}}
	for _, hint := range []string{"123", "123@s.whatsapp.net", "789@s.whatsapp.net", "requester@lid"} {
		if _, ok := aiTrustedTarget(env, hint); ok {
			t.Fatalf("unverified hint=%s authorized", hint)
		}
	}
	for _, hint := range []string{"123@lid", "456", "@456", "quoted@lid"} {
		if _, ok := aiTrustedTarget(env, hint); !ok {
			t.Fatalf("trusted hint=%s rejected", hint)
		}
	}
	if !aiURLInSource(env, "https://example.com/exact") || !aiURLInSource(env, "https://example.com/quoted") || aiURLInSource(env, "https://example.com/forged") {
		t.Fatal("URL source check failed")
	}
}
