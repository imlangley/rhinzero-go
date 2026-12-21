package commands

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

type broadcastPickerRow struct {
	Title string `json:"title"`
	ID    string `json:"id"`
}

type broadcastPickerSection struct {
	Title          string               `json:"title"`
	HighlightLabel string               `json:"highlight_label"`
	Rows           []broadcastPickerRow `json:"rows"`
}

type broadcastPickerParams struct {
	Title    string                   `json:"title"`
	Sections []broadcastPickerSection `json:"sections"`
}

func broadcastInteractiveLeaf(t *testing.T, msg *waE2E.Message) *waE2E.InteractiveMessage {
	t.Helper()
	if leaf := msg.GetInteractiveMessage(); leaf != nil {
		return leaf
	}
	leaf := msg.GetViewOnceMessage().GetMessage().GetInteractiveMessage()
	if leaf == nil {
		t.Fatalf("message has no interactive leaf: %v", msg)
	}
	return leaf
}

func broadcastQuickReplyIDs(t *testing.T, msg *waE2E.Message) map[string]string {
	t.Helper()
	ids := make(map[string]string)
	for _, button := range broadcastInteractiveLeaf(t, msg).GetNativeFlowMessage().GetButtons() {
		if button.GetName() != "quick_reply" {
			continue
		}
		var params struct {
			DisplayText string `json:"display_text"`
			ID          string `json:"id"`
		}
		if err := json.Unmarshal([]byte(button.GetButtonParamsJSON()), &params); err != nil {
			t.Fatalf("quick reply params: %v", err)
		}
		ids[params.ID] = params.DisplayText
	}
	return ids
}

func broadcastListSection(t *testing.T, msg *waE2E.Message) broadcastPickerSection {
	t.Helper()
	for _, button := range broadcastInteractiveLeaf(t, msg).GetNativeFlowMessage().GetButtons() {
		if button.GetName() != "single_select" {
			continue
		}
		var params broadcastPickerParams
		if err := json.Unmarshal([]byte(button.GetButtonParamsJSON()), &params); err != nil {
			continue
		}
		if len(params.Sections) == 1 {
			return params.Sections[0]
		}
	}
	t.Fatalf("message has no single-select section: %v", msg)
	return broadcastPickerSection{}
}

func TestBroadcastTargetListPickerShape(t *testing.T) {
	targets := make([]broadcastTarget, 0, 60)
	for i := 0; i < 60; i++ {
		subject := "Grup " + itoaBroadcast(i)
		if i == 0 {
			subject = strings.Repeat("Grup panjang ", 8)
		}
		targets = append(targets, broadcastTarget{JID: broadcastTestGroupJID(i), Subject: subject})
	}
	sess := broadcastSession{mode: broadcastModeChat, groups: targets}
	rows, buttons := broadcastTargetPageActions("!", sess, 1)
	if len(rows) != broadcastMaxDisplayed {
		t.Fatalf("rows = %d, want %d", len(rows), broadcastMaxDisplayed)
	}
	if rows[0].RowID != "!broadcast target 1" || rows[49].RowID != "!broadcast target 50" {
		t.Fatalf("row ids = %q ... %q", rows[0].RowID, rows[49].RowID)
	}
	if got := len([]rune(rows[0].Title)); got != broadcastTargetRowRunes {
		t.Fatalf("clamped title runes = %d, want %d", got, broadcastTargetRowRunes)
	}
	ids := make(map[string]string, len(buttons))
	for _, button := range buttons {
		ids[button.ID] = button.Title
	}
	for _, want := range []string{
		"!broadcast target semua", "!broadcast target selesai",
		"!broadcast target reset", "!broadcast batal", "!broadcast target page 2",
	} {
		if _, ok := ids[want]; !ok {
			t.Fatalf("missing target action %q in %v", want, ids)
		}
	}
	if body := renderBroadcastTargetPage(sess, 1); !strings.Contains(body, "halaman") || !strings.Contains(body, "1/2") {
		t.Fatalf("target body lost the page fact: %q", body)
	}
}

func TestBroadcastModePickerOffersSWGCOnlyWhenWired(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := h.runArgs("halo"); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("mode interactive sends = %d, want 1", len(sent))
	}
	ids := broadcastQuickReplyIDs(t, sent[0])
	if _, ok := ids[".broadcast mode chat"]; !ok {
		t.Fatalf("missing chat mode reply: %v", ids)
	}
	if _, ok := ids[".broadcast mode swgc"]; ok {
		t.Fatalf("swgc offered without a status sender: %v", ids)
	}
	if _, ok := ids[".broadcast batal"]; !ok {
		t.Fatalf("missing cancel reply: %v", ids)
	}

	h2 := newBroadcastHarness(t)
	h2.seedGroups(1)
	h2.deps.Media = &fakeGroupStatusSender{msgr: h2.msgr}
	var swgcSent []*waE2E.Message
	h2.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		swgcSent = append(swgcSent, msg)
		return nil
	})
	if err := h2.runArgs("halo"); err != nil {
		t.Fatalf("swgc draft: %v", err)
	}
	if ids := broadcastQuickReplyIDs(t, swgcSent[0]); ids[".broadcast mode swgc"] == "" {
		t.Fatalf("swgc reply missing when sender is wired: %v", ids)
	}
	if err := h2.runArgs("mode swgc"); err != nil {
		t.Fatalf("mode swgc: %v", err)
	}
	// One complete message per step: the mode picker, then the target picker.
	// The SWGC target step MUST be interactive like chat mode (v1 parity).
	if len(swgcSent) != 2 {
		t.Fatalf("SW grup wizard sent %d interactive messages, want mode + target", len(swgcSent))
	}
	if section := broadcastListSection(t, swgcSent[1]); len(section.Rows) != 1 {
		t.Fatalf("SWGC target rows = %d, want 1", len(section.Rows))
	}
	if body := broadcastInteractiveLeaf(t, swgcSent[1]).GetBody().GetText(); !strings.Contains(body, "SW grup") {
		t.Fatalf("SWGC target body lost the mode fact: %q", body)
	}
}

func TestBroadcastInteractiveStepsAreOneCompleteMessage(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(3)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})

	steps := []struct{ raw, bodyWant string }{
		{"halo", "draft-nya udah siap ya"},
		{"mode chat", "pilih target ya:"},
		{"target 1", "Target terpilih: 1."},
		{"target selesai", "cek broadcast"},
	}
	for i, step := range steps {
		beforeReplies := h.msgr.replyCount()
		if err := h.runArgs(step.raw); err != nil {
			t.Fatalf("%s: %v", step.raw, err)
		}
		if len(sent) != i+1 {
			t.Fatalf("%s interactive sends = %d, want exactly 1 for this step", step.raw, len(sent)-i)
		}
		if h.msgr.replyCount() != beforeReplies {
			t.Fatalf("%s sent a separate text reply beside its interactive message", step.raw)
		}
		body := broadcastInteractiveLeaf(t, sent[i]).GetBody().GetText()
		if !strings.Contains(body, step.bodyWant) {
			t.Fatalf("%s body = %q, want it to contain %q", step.raw, body, step.bodyWant)
		}
	}
	if got := len(h.msgr.sent()); got != 0 {
		t.Fatalf("wizard steps sent %d broadcast payloads, want 0 before confirm", got)
	}
	ids := broadcastQuickReplyIDs(t, sent[3])
	for _, want := range []string{".broadcast confirm y", ".broadcast batal"} {
		if _, ok := ids[want]; !ok {
			t.Fatalf("confirm action %q missing: %v", want, ids)
		}
	}
}

func TestBroadcastInteractiveSendFailureReturnsCauseWithoutReplay(t *testing.T) {
	sendErr := errors.New("interactive send failed")
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	h.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
		return sendErr
	})
	err := h.runArgs("halo")
	if !errors.Is(err, sendErr) {
		t.Fatalf("draft send error = %v, want the send cause", err)
	}
	if got := h.msgr.replyCount(); got != 0 {
		t.Fatalf("failed interactive send replayed %d text replies", got)
	}
	if got := len(h.msgr.sent()); got != 0 {
		t.Fatalf("failed wizard send produced %d broadcast payloads", got)
	}
}

func TestBroadcastTargetPickerPaginatesAllGroups(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(broadcastMaxDisplayed + 1)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := h.runArgs("halo"); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if err := h.runArgs("mode chat"); err != nil {
		t.Fatalf("mode: %v", err)
	}
	section := broadcastListSection(t, sent[len(sent)-1])
	if len(section.Rows) != broadcastMaxDisplayed {
		t.Fatalf("page 1 rows = %d, want %d", len(section.Rows), broadcastMaxDisplayed)
	}
	if last := section.Rows[len(section.Rows)-1].ID; last != ".broadcast target 50" {
		t.Fatalf("page 1 last row id = %q", last)
	}
	ids := broadcastQuickReplyIDs(t, sent[len(sent)-1])
	if ids[".broadcast target page 2"] == "" {
		t.Fatalf("page 1 has no next-page action: %v", ids)
	}

	// The exact id emitted by the picker routes through ingest as command text.
	_, tapID := ingest.ExtractText(&waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
		InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
			NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
				ParamsJSON: proto.String(`{"id":".broadcast target page 2"}`),
			},
		},
	}})
	if tapID != ".broadcast target page 2" {
		t.Fatalf("page tap id = %q", tapID)
	}
	if err := h.runArgs(strings.TrimPrefix(strings.TrimPrefix(tapID, "."), "broadcast ")); err != nil {
		t.Fatalf("page 2 tap: %v", err)
	}
	section = broadcastListSection(t, sent[len(sent)-1])
	if len(section.Rows) != 1 || section.Rows[0].ID != ".broadcast target 51" {
		t.Fatalf("page 2 rows = %v, want the stable 51st target", section.Rows)
	}
	ids = broadcastQuickReplyIDs(t, sent[len(sent)-1])
	if ids[".broadcast target page 1"] == "" {
		t.Fatalf("page 2 has no previous-page action: %v", ids)
	}
	if body := broadcastInteractiveLeaf(t, sent[len(sent)-1]).GetBody().GetText(); !strings.Contains(body, "2/2") {
		t.Fatalf("page 2 body lost the page fact: %q", body)
	}
}
