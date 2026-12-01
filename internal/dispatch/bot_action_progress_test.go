package dispatch

import (
	"context"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestIsProgressMatchesProgressContext(t *testing.T) {
	ctx := context.Background()
	if IsProgress(ctx) {
		t.Fatal("plain context reported progress")
	}
	if !IsProgress(ProgressContext(ctx)) {
		t.Fatal("ProgressContext not reported as progress")
	}
	if IsAdmitted(ctx) {
		t.Fatal("plain context reported admitted")
	}
	if IsAdmitted(WithReplyEnvelope(ctx, ingest.Envelope{ChatJID: "c@g.us"})) {
		t.Fatal("bare reply envelope reported admitted")
	}
}

func TestBotActionMarkerRequiresTrustedCaller(t *testing.T) {
	ctx := context.Background()
	if command, ok := BotActionCommand(ctx); ok || command != "" {
		t.Fatalf("plain marker = %q ok=%v", command, ok)
	}
	bare := WithReplyEnvelope(ctx, ingest.Envelope{Command: "sticker"})
	if command, ok := BotActionCommand(bare); ok || command != "" {
		t.Fatalf("bare envelope marker = %q ok=%v", command, ok)
	}
	if _, ok := BotActionCommand(BotActionContext(ctx, "  ")); ok {
		t.Fatal("blank command produced a marker")
	}
	marked := BotActionContext(bare, "  sticker_reply  ")
	if command, ok := BotActionCommand(marked); !ok || command != "sticker_reply" {
		t.Fatalf("marker = %q ok=%v, want sticker_reply", command, ok)
	}
	if command, ok := BotActionCommand(ProgressContext(marked)); !ok || command != "sticker_reply" {
		t.Fatalf("progress marker = %q ok=%v", command, ok)
	}
	if !IsProgress(ProgressContext(marked)) {
		t.Fatal("progress lost the bot action marker context")
	}
	if IsAdmitted(marked) {
		t.Fatal("marker must not impersonate a dispatcher handler")
	}
}
