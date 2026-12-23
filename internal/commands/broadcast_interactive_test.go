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
	Title       string `json:"title"`
	Description string `json:"description"`
	ID          string `json:"id"`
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

func broadcastListSections(t *testing.T, msg *waE2E.Message) []broadcastPickerSection {
	t.Helper()
	for _, button := range broadcastInteractiveLeaf(t, msg).GetNativeFlowMessage().GetButtons() {
		if button.GetName() != "single_select" {
			continue
		}
		var params broadcastPickerParams
		if err := json.Unmarshal([]byte(button.GetButtonParamsJSON()), &params); err != nil {
			continue
		}
		if len(params.Sections) > 0 {
			return params.Sections
		}
	}
	t.Fatalf("message has no single-select sections: %v", msg)
	return nil
}

func broadcastTargetRows(t *testing.T, msg *waE2E.Message, want int) []broadcastPickerRow {
	t.Helper()
	sections := broadcastListSections(t, msg)
	if len(sections) != want {
		t.Fatalf("target sections = %d, want %d", len(sections), want)
	}
	seen := make(map[string]bool, len(sections))
	rows := make([]broadcastPickerRow, 0, len(sections))
	for _, section := range sections {
		if len(section.Rows) != 1 {
			t.Fatalf("section %q has %d rows, want one target row", section.Title, len(section.Rows))
		}
		if section.Title == "" || seen[section.Title] {
			t.Fatalf("target section title missing or repeated: %q", section.Title)
		}
		seen[section.Title] = true
		for _, ch := range section.Title {
			if ch > 127 {
				t.Fatalf("target section title %q must be ASCII/emoji-free", section.Title)
			}
		}
		if section.HighlightLabel != "" {
			t.Fatalf("target section %q carries aggregate highlight %q, want none", section.Title, section.HighlightLabel)
		}
		row := section.Rows[0]
		if section.Title == row.Title || (row.Description != "" && section.Title == row.Description) {
			t.Fatalf("target section heading duplicates row identity: %q / %+v", section.Title, row)
		}
		rows = append(rows, row)
	}
	return rows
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
	sess := broadcastSession{mode: broadcastModeChat, groups: targets, selected: []int{0, 59}}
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
	if !strings.Contains(rows[0].Description, "Terpilih") || !strings.Contains(rows[0].Description, targets[0].Subject) {
		t.Fatalf("selected long target lost its state or full subject: %q", rows[0].Description)
	}
	if !strings.Contains(rows[59].Description, "Terpilih") || strings.Contains(rows[1].Description, "Terpilih") {
		t.Fatalf("selection state leaked or missing: selected=%q other=%q", rows[59].Description, rows[1].Description)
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
	if rows := broadcastTargetRows(t, swgcSent[1], 1); len(rows) != 1 || rows[0].ID != ".broadcast target 1" {
		t.Fatalf("SWGC target rows = %+v, want one stable target row", rows)
	}
	if body := broadcastInteractiveLeaf(t, swgcSent[1]).GetBody().GetText(); !strings.Contains(body, "Status grup") {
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
		{"halo", "Draf siap. Pilih cara pengiriman."},
		{"mode chat", "0 dari "},
		{"target 1", "1 dari "},
		{"target selesai", "*Isi*: halo"},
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
	rows := broadcastTargetRows(t, sent[len(sent)-1], totalGroups)
	if len(rows) != totalGroups {
		t.Fatalf("target picker rows = %d, want all %d groups", len(rows), totalGroups)
	}
	if last := rows[len(rows)-1].ID; last != ".broadcast target 60" {
		t.Fatalf("last row id = %q, want the stable 60th target", last)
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
	if body := broadcastInteractiveLeaf(t, sent[len(sent)-1]).GetBody().GetText(); strings.Contains(strings.ToLower(body), "halaman") || strings.Contains(body, rows[59].Title) || !strings.Contains(body, "60 grup") {
		t.Fatalf("target body echoed the sheet or lost total: %q", body)
	}

	// Old page tap is a harmless no-op returning the same complete list.
	before := len(sent)
	if err := h.runArgs("target page 2"); err != nil {
		t.Fatalf("legacy page tap: %v", err)
	}
	if len(sent) != before+1 {
		t.Fatalf("legacy page tap sent %d messages, want 1 full list", len(sent)-before)
	}
	if again := broadcastTargetRows(t, sent[len(sent)-1], totalGroups); len(again) != totalGroups {
		t.Fatalf("legacy page tap rows = %d, want full %d", len(again), totalGroups)
	}

	// The exact id emitted by the picker routes through ingest as command text.
	targetID := rows[50].ID
	if targetID != ".broadcast target 51" {
		t.Fatalf("51st emitted row id = %q, want the stable 51st target", targetID)
	}
	_, tapID := ingest.ExtractText(&waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
		InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
			NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
				ParamsJSON: proto.String(`{"id":"` + targetID + `"}`),
			},
		},
	}})
	if tapID != targetID {
		t.Fatalf("row tap id = %q, want %q", tapID, targetID)
	}
	if err := h.runArgs(strings.TrimPrefix(strings.TrimPrefix(tapID, "."), "broadcast ")); err != nil {
		t.Fatalf("51st target tap: %v", err)
	}
	selected := 0
	var picked broadcastPickerRow
	for _, row := range broadcastTargetRows(t, sent[len(sent)-1], totalGroups) {
		if strings.Contains(row.Description, "Terpilih") {
			selected++
			if row.ID == targetID {
				picked = row
			}
		}
	}
	if selected != 1 || picked.ID != targetID || picked.Title != rows[50].Title {
		t.Fatalf("51st target selection = %d rows / %+v, want the stable emitted row", selected, picked)
	}
	body := broadcastInteractiveLeaf(t, sent[len(sent)-1]).GetBody().GetText()
	if strings.Contains(strings.ToLower(body), "terpilih") || !strings.Contains(body, "1 dari 60 grup dipilih") {
		t.Fatalf("selection state must live in the row description, not the body: %q", body)
	}
}
