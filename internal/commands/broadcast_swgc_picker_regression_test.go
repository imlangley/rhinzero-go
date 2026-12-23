package commands

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// TestBroadcastSWGCTargetPickerAfterModeTap is the regression for the
// 2026-12-12 screenshot: tapping "Status grup" on the draft mode picker advanced
// the wizard to the target step but sent only the framed text target list —
// the native target picker that chat mode gets never appeared. It exercises
// the real inbound tap shapes through ingest.ExtractText (the id ingest
// turns into command text, unwrap.go), not by calling the picker builder directly.
//
// v1 parity: broadcastCommand.js chooseMode always answers through
// replyWithInteractiveFallback with buildTargetSections(groups) for BOTH
// modes; the mode never selects the surface. This is a Go port regression,
// not a v1 gap.
func TestBroadcastSWGCTargetPickerAfterModeTap(t *testing.T) {
	taps := map[string]*waE2E.Message{
		"native flow tap": {InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
			InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
				NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
					ParamsJSON: proto.String(`{"id":".broadcast mode swgc"}`),
				},
			},
		}},
		"legacy list tap": {ListResponseMessage: &waE2E.ListResponseMessage{
			SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{
				SelectedRowID: proto.String(".broadcast mode swgc"),
			},
		}},
	}

	for name, tap := range taps {
		t.Run(name, func(t *testing.T) {
			h := newBroadcastHarness(t)
			h.seedGroups(3)
			h.deps.Media = &fakeGroupStatusSender{msgr: h.msgr}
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
			if ids := broadcastQuickReplyIDs(t, sent[0]); ids[".broadcast mode swgc"] == "" {
				t.Fatalf("mode picker does not offer the SW grup tap under test: %v", ids)
			}

			// The tapped id exactly as WhatsApp delivers it, through the same
			// ingest extraction the runtime feeds into command routing.
			_, id := ingest.ExtractText(tap)
			raw := strings.TrimSpace(strings.TrimPrefix(id, "."))
			raw = strings.TrimSpace(strings.TrimPrefix(raw, "broadcast "))
			if raw != "mode swgc" {
				t.Fatalf("tap id %q parsed to raw args %q, want %q", id, raw, "mode swgc")
			}
			if err := h.runArgs(raw); err != nil {
				t.Fatalf("mode swgc tap: %v", err)
			}

			if len(sent) != 2 {
				t.Fatalf("SW grup tap sent %d interactive messages total, want 2 (mode picker + target picker); target picker missing", len(sent))
			}
			rows := broadcastTargetRows(t, sent[1], 3)
			if len(rows) != 3 {
				t.Fatalf("target picker rows = %d, want 3", len(rows))
			}
			for i, row := range rows {
				want := ".broadcast target " + itoaBroadcast(i+1)
				if row.ID != want {
					t.Fatalf("row %d id = %q, want %q", i, row.ID, want)
				}
			}
		})
	}
}

// TestBroadcastWizardTapIDsRouteToSelectionAndConfirm proves the exact ids the
// picker emits come back through real ingest extraction into the same handler:
// selecting a target updates the session and the confirm surface carries the
// Kirim/Batal actions. No broadcast payload is sent before confirmation.
func TestBroadcastWizardTapIDsRouteToSelectionAndConfirm(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := h.runArgs("halo"); err != nil {
		t.Fatalf("draft: %v", err)
	}
	tap := func(id string) {
		t.Helper()
		msg := &waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
			InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
				NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
					ParamsJSON: proto.String(`{"id":"` + id + `"}`),
				},
			},
		}}
		_, tapped := ingest.ExtractText(msg)
		if tapped != id {
			t.Fatalf("ingest extracted %q, want %q", tapped, id)
		}
		if err := h.runArgs(strings.TrimPrefix(strings.TrimPrefix(tapped, "."), "broadcast ")); err != nil {
			t.Fatalf("tap %q: %v", id, err)
		}
	}

	tap(".broadcast mode chat")
	var targetIDs []string
	for _, row := range broadcastTargetRows(t, sent[1], 2) {
		targetIDs = append(targetIDs, row.ID)
	}
	tap(targetIDs[0])
	if body := broadcastInteractiveLeaf(t, sent[2]).GetBody().GetText(); !strings.Contains(body, "1 dari ") {
		t.Fatalf("target tap did not update the picker body: %q", body)
	}
	selectionIDs := broadcastQuickReplyIDs(t, sent[2])
	if selectionIDs[".broadcast target selesai"] == "" {
		t.Fatalf("selection surface lost Selesai: %v", selectionIDs)
	}
	tap(".broadcast target selesai")
	confirmActions := broadcastQuickReplyIDs(t, sent[3])
	for _, want := range []string{".broadcast confirm y", ".broadcast batal"} {
		if _, ok := confirmActions[want]; !ok {
			t.Fatalf("confirm surface lost %q: %v", want, confirmActions)
		}
	}
	if got := len(h.msgr.sent()); got != 0 {
		t.Fatalf("%d broadcast payloads sent before confirmation", got)
	}
}

// TestBroadcastTargetResetKeepsNativeControls proves a Reset tap returns the
// same interactive target surface (empty selection), not an interim text reply.
func TestBroadcastTargetResetKeepsNativeControls(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	for _, raw := range []string{"halo", "mode chat", "target 1", "target reset"} {
		if err := h.runArgs(raw); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	if got := h.msgr.replyCount(); got != 0 {
		t.Fatalf("reset step sent %d text replies beside the picker", got)
	}
	rows := broadcastTargetRows(t, sent[len(sent)-1], 2)
	if len(rows) != 2 {
		t.Fatalf("reset picker rows = %d, want 2", len(rows))
	}
	for _, row := range rows {
		if strings.Contains(row.Description, "Terpilih") {
			t.Fatalf("reset picker still marks a selected row: %+v", row)
		}
	}
	if body := broadcastInteractiveLeaf(t, sent[len(sent)-1]).GetBody().GetText(); strings.Contains(body, "Target terpilih") {
		t.Fatalf("reset picker still reports a selection: %q", body)
	}
}

// TestBroadcastWizardTextFallbackWithoutSender proves the text path stays one
// complete reply per step when no interactive sender is wired.
func TestBroadcastWizardTextFallbackWithoutSender(t *testing.T) {
	h := newBroadcastHarness(t)
	h.seedGroups(2)
	if err := h.runArgs("halo"); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if got := h.msgr.replyCount(); got != 1 {
		t.Fatalf("draft replies = %d, want exactly 1 fallback", got)
	}
	if body := h.msgr.lastReply(t); !strings.Contains(body, "draft-nya udah siap.") {
		t.Fatalf("mode fallback lost its body: %q", body)
	}
	if err := h.runArgs("mode chat"); err != nil {
		t.Fatalf("mode: %v", err)
	}
	body := h.msgr.lastReply(t)
	for _, want := range []string{"0 dari 2 grup dipilih", ".broadcast target 1,3-5", ".broadcast target semua"} {
		if !strings.Contains(body, want) {
			t.Fatalf("target fallback missing %q: %q", want, body)
		}
	}
	if got := len(h.msgr.sent()); got != 0 {
		t.Fatalf("fallback wizard sent %d broadcast payloads", got)
	}
}
