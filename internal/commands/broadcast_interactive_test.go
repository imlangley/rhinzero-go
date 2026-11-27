package commands

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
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
	msg, err := broadcastTargetListMessage("!", targets)
	if err != nil {
		t.Fatalf("build target picker: %v", err)
	}
	section := broadcastListSection(t, msg)
	if section.Title != "Target Broadcast" {
		t.Fatalf("section title = %q", section.Title)
	}
	if section.HighlightLabel != "50 GRUP" {
		t.Fatalf("highlight = %q, want 50 GRUP", section.HighlightLabel)
	}
	if len(section.Rows) != broadcastMaxDisplayed {
		t.Fatalf("rows = %d, want %d", len(section.Rows), broadcastMaxDisplayed)
	}
	if section.Rows[0].ID != "!broadcast target 1" || section.Rows[49].ID != "!broadcast target 50" {
		t.Fatalf("row ids = %q ... %q", section.Rows[0].ID, section.Rows[49].ID)
	}
	if got := len([]rune(section.Rows[0].Title)); got != broadcastTargetRowRunes {
		t.Fatalf("clamped title runes = %d, want %d", got, broadcastTargetRowRunes)
	}
	ids := broadcastQuickReplyIDs(t, msg)
	for _, want := range []string{
		"!broadcast target selesai", "!broadcast target reset", "!broadcast batal",
	} {
		if _, ok := ids[want]; !ok {
			t.Fatalf("missing target quick reply %q in %v", want, ids)
		}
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
	if len(swgcSent) != 1 {
		t.Fatalf("swgc target step sent a list: %d interactive messages", len(swgcSent))
	}
}

func TestBroadcastInteractiveStepsTextFirst(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(3)
	var sent []*waE2E.Message
	var repliesAtSend []int
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		repliesAtSend = append(repliesAtSend, h.msgr.replyCount())
		return nil
	})

	steps := []struct{ raw, kind string }{
		{"halo", "mode"},
		{"mode chat", "target"},
		{"target 1", "target"},
		{"target selesai", "confirm"},
	}
	for _, step := range steps {
		beforeReplies := h.msgr.replyCount()
		beforeSends := len(sent)
		if err := h.runArgs(step.raw); err != nil {
			t.Fatalf("%s: %v", step.raw, err)
		}
		if len(sent) != beforeSends+1 {
			t.Fatalf("%s interactive sends = %d, want 1", step.raw, len(sent)-beforeSends)
		}
		if repliesAtSend[len(repliesAtSend)-1] <= beforeReplies {
			t.Fatalf("%s interactive sent before its text", step.raw)
		}
		switch step.kind {
		case "target":
			if section := broadcastListSection(t, sent[len(sent)-1]); len(section.Rows) != 3 {
				t.Fatalf("%s target rows = %d, want 3", step.raw, len(section.Rows))
			}
		case "confirm":
			ids := broadcastQuickReplyIDs(t, sent[len(sent)-1])
			if _, ok := ids[".broadcast confirm y"]; !ok {
				t.Fatalf("confirm reply missing: %v", ids)
			}
			if _, ok := ids[".broadcast batal"]; !ok {
				t.Fatalf("confirm cancel missing: %v", ids)
			}
		}
	}
}

func TestBroadcastInteractiveFailureDoesNotFailCommand(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(1)
	h.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
		return errors.New("interactive send failed")
	})
	for _, raw := range []string{"halo", "mode chat", "target semua", "confirm y"} {
		if err := h.runArgs(raw); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	if got := len(h.msgr.sent()); got != 1 {
		t.Fatalf("broadcast sends = %d, want 1 despite interactive failure", got)
	}
}

func TestBroadcastTargetPickerCapsRowsAt50(t *testing.T) {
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
		t.Fatalf("rows = %d, want %d", len(section.Rows), broadcastMaxDisplayed)
	}
	if last := section.Rows[len(section.Rows)-1].ID; last != ".broadcast target 50" {
		t.Fatalf("last row id = %q", last)
	}
	if prompt := h.msgr.lastReply(t); !strings.Contains(prompt, "... dan 1 grup lainnya") {
		t.Fatalf("text prompt lost the excess rows: %q", prompt)
	}
}
