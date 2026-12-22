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
	rows, buttons := broadcastTargetActions("!", sess)
	if len(rows) != len(targets) {
		t.Fatalf("rows = %d, want all %d targets in one full list", len(rows), len(targets))
	}
	if rows[0].RowID != "!broadcast target 1" || rows[49].RowID != "!broadcast target 50" || rows[59].RowID != "!broadcast target 60" {
		t.Fatalf("row ids = %q ... %q", rows[0].RowID, rows[len(rows)-1].RowID)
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
		"!broadcast target reset", "!broadcast batal",
	} {
		if _, ok := ids[want]; !ok {
			t.Fatalf("missing target action %q in %v", want, ids)
		}
	}
	for id := range ids {
		if strings.Contains(id, " page ") {
			t.Fatalf("target picker kept a page button: %q", id)
		}
	}
	if body := renderBroadcastTargets(sess); strings.Contains(strings.ToLower(body), "halaman") || !strings.Contains(body, "60. Grup 59") {
		t.Fatalf("target body lost the complete list or kept page copy: %q", body)
	}
}

func TestBroadcastTargetOverflowRejectsWholeListBeforePicker(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(broadcastMaxTargets + 1)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := h.runArgs("pengumuman"); err != nil {
		t.Fatal(err)
	}
	before := len(sent)
	usage := requireUsage(t, h.runArgs("mode chat"))
	if !strings.Contains(usage.Message, "terlalu banyak") || !strings.Contains(usage.Message, "200") {
		t.Fatalf("overflow hint = %q, want explicit resource limit", usage.Message)
	}
	if len(sent) != before || len(h.msgr.sent()) != 0 {
		t.Fatalf("overflow sent partial picker or broadcast: picker=%d payload=%d", len(sent)-before, len(h.msgr.sent()))
	}
	if _, ok := h.state.get(broadcastTestKey(), h.now); ok {
		t.Fatal("overflow left a partial broadcast draft reachable")
	}
}

func TestBroadcastTargetBoundAppliesAfterIdentityFiltering(t *testing.T) {
	groups := make([]GroupSummary, broadcastMaxTargets)
	for i := range groups {
		groups[i] = GroupSummary{JID: broadcastTestGroupJID(i), Subject: "Grup"}
	}
	groups = append(groups, groups[0], GroupSummary{JID: "123@lid"}, GroupSummary{JID: "123@s.whatsapp.net"})
	targets, overflow := broadcastTargets(groups)
	if overflow || len(targets) != broadcastMaxTargets {
		t.Fatalf("valid unique targets=%d overflow=%v, want %d/false", len(targets), overflow, broadcastMaxTargets)
	}
	groups = append(groups, GroupSummary{JID: broadcastTestGroupJID(broadcastMaxTargets), Subject: "Extra"})
	if targets, overflow := broadcastTargets(groups); !overflow || len(targets) != 0 {
		t.Fatalf("overflow returned %d partial targets, flag=%v", len(targets), overflow)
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
		{"mode chat", "Pilih target ya:"},
		{"target 1", "*Target terpilih*: 1."},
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

func TestBroadcastTargetPickerListsAllGroups(t *testing.T) {
	h := newBroadcastHarness(t)
	const totalGroups = 60
	h.seedGroups(totalGroups)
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
	if len(section.Rows) != totalGroups {
		t.Fatalf("target picker rows = %d, want all %d groups", len(section.Rows), totalGroups)
	}
	if last := section.Rows[len(section.Rows)-1].ID; last != ".broadcast target 60" {
		t.Fatalf("last row id = %q, want the stable 60th target", last)
	}
	if section.HighlightLabel != "" {
		t.Fatalf("target list carries aggregate highlight %q, want none", section.HighlightLabel)
	}
	ids := broadcastQuickReplyIDs(t, sent[len(sent)-1])
	for id := range ids {
		if strings.Contains(id, " page ") {
			t.Fatalf("target picker kept page action %q", id)
		}
	}
	if ids[".broadcast target selesai"] == "" {
		t.Fatalf("target picker lost Selesai action: %v", ids)
	}
	if body := broadcastInteractiveLeaf(t, sent[len(sent)-1]).GetBody().GetText(); strings.Contains(strings.ToLower(body), "halaman") || !strings.Contains(body, "60. "+section.Rows[59].Title) {
		t.Fatalf("target body lost full list or kept page copy: %q", body)
	}

	// Old page tap is a harmless no-op returning the same complete list.
	before := len(sent)
	if err := h.runArgs("target page 2"); err != nil {
		t.Fatalf("legacy page tap: %v", err)
	}
	if len(sent) != before+1 {
		t.Fatalf("legacy page tap sent %d messages, want 1 full list", len(sent)-before)
	}
	if again := broadcastListSection(t, sent[len(sent)-1]); len(again.Rows) != totalGroups {
		t.Fatalf("legacy page tap rows = %d, want full %d", len(again.Rows), totalGroups)
	}

	// The exact id emitted by the picker routes through ingest as command text.
	_, tapID := ingest.ExtractText(&waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
		InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
			NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
				ParamsJSON: proto.String(`{"id":".broadcast target 51"}`),
			},
		},
	}})
	if tapID != ".broadcast target 51" {
		t.Fatalf("row tap id = %q", tapID)
	}
	if err := h.runArgs(strings.TrimPrefix(strings.TrimPrefix(tapID, "."), "broadcast ")); err != nil {
		t.Fatalf("51st target tap: %v", err)
	}
	if body := broadcastInteractiveLeaf(t, sent[len(sent)-1]).GetBody().GetText(); !strings.Contains(body, "* 51. "+section.Rows[50].Title) || !strings.Contains(body, "*Target terpilih*: 1.") {
		t.Fatalf("51st target tap did not select the stable target: %q", body)
	}
}
