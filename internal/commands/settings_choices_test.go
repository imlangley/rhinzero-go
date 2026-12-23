package commands

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// Every setting with a limited set of values offers them as buttons or a list,
// and tapping any of them applies it and confirms the new value.
func TestSettingsOfferTappableValues(t *testing.T) {
	for _, option := range liveSettingOptions {
		t.Run(option.key, func(t *testing.T) {
			h := newHarness(t)
			var sent []*waE2E.Message
			h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
				sent = append(sent, msg)
				return nil
			})
			if err := invokeUX(t, h, uxEnvelope("set", option.key), true); err != nil {
				t.Fatal(err)
			}
			if len(sent) != 1 || len(h.msgr.replies) != 0 {
				t.Fatalf("interactive=%d text=%v, want one message with options", len(sent), h.msgr.replies)
			}
			applied := 0
			for _, id := range settingTapIDs(t, sent[0]) {
				fields := strings.Fields(strings.TrimPrefix(id, "!"))
				if len(fields) < 3 || fields[1] != option.key {
					continue // "back" rows
				}
				before := len(h.msgr.replies)
				if err := invokeUX(t, h, uxEnvelope(fields[0], fields[1:]...), true); err != nil {
					t.Fatalf("tap %q: %v", id, err)
				}
				value := option.get(&h.deps.Config.Snapshot().Cfg)
				if len(h.msgr.replies) != before+1 || !strings.Contains(h.msgr.replies[before], option.label) || !strings.Contains(h.msgr.replies[before], value) {
					t.Fatalf("tap %q confirmation = %v, want %q", id, h.msgr.replies[before:], value)
				}
				applied++
			}
			if applied < 2 {
				t.Fatalf("only %d tappable values", applied)
			}
		})
	}
}

// settingTapIDs returns the row ids of a list or the ids of quick replies.
func settingTapIDs(t *testing.T, msg *waE2E.Message) []string {
	t.Helper()
	ids := nativeListRowIDs(t, msg)
	for _, button := range nativeButtons(t, msg) {
		if button.GetName() != "quick_reply" {
			continue
		}
		var params struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(button.GetButtonParamsJSON()), &params); err != nil {
			t.Fatalf("quick reply params: %v", err)
		}
		ids = append(ids, params.ID)
	}
	return ids
}
