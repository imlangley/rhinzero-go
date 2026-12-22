package commands

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func usageMessageWithPrefix(t *testing.T, h *harness, prefix, command string) string {
	t.Helper()
	route, ok := h.router.Lookup(command)
	if !ok {
		t.Fatalf("route %q missing", command)
	}
	env := ingest.Envelope{
		MessageID: "prefix-" + command, ChatJID: userJID, SenderJID: ownerJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: prefix, Command: command,
	}
	err := route.Spec.Handler(context.Background(), &dispatch.CommandContext{
		Envelope: env, IsOwner: true,
		Timer: observability.StartTiming(command, observability.ChatDM), Reply: h.msgr,
	})
	var usage *dispatch.UsageError
	if errors.As(err, &usage) {
		return usage.Message
	}
	t.Fatalf("command %q error = %v, want UsageError", command, err)
	return ""
}

func TestUsageHintsHonorAlternateAndNoPrefix(t *testing.T) {
	for _, tc := range []struct {
		name, prefix string
	}{
		{"alternate", "!"},
		{"no-prefix", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := rhinHarness(t)
			presetMsg := usageMessageWithPrefix(t, h, tc.prefix, "aipreset")
			wantPreset := "`" + tc.prefix + "aipreset [nama]`"
			if !strings.Contains(presetMsg, wantPreset) || strings.Contains(presetMsg, ".aipreset") {
				t.Fatalf("preset list with prefix %q = %q, want %q", tc.prefix, presetMsg, wantPreset)
			}
			txtMsg := usageMessageWithPrefix(t, h, tc.prefix, "txt2img")
			wantTxt := "`" + tc.prefix + "txt2img kucing oren lucu`"
			if !strings.Contains(txtMsg, wantTxt) || strings.Contains(txtMsg, ".txt2img") {
				t.Fatalf("txt2img usage with prefix %q = %q, want %q", tc.prefix, txtMsg, wantTxt)
			}
		})
	}
}
