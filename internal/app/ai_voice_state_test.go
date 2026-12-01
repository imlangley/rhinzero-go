package app

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media/tts"
)

func TestAIParityVoiceBreakerScopedExpiryAndLimit(t *testing.T) {
	var state aiVoiceState
	now := time.Unix(100, 0)
	state.record("chat-a", "sender", tts.ErrProviderLimit, now)
	if !state.blocked("chat-a", "sender", now) || state.blocked("chat-b", "sender", now) || state.blocked("chat-a", "other", now) {
		t.Fatal("voice breaker crossed scope or did not open")
	}
	if state.blocked("chat-a", "sender", now.Add(5*time.Minute)) {
		t.Fatal("voice breaker did not expire")
	}
	for _, err := range []error{context.Canceled, errors.New("tts: HTTP 401"), errors.New("quota exceeded")} {
		state.record("chat-a", "sender", err, now)
		if state.blocked("chat-a", "sender", now) {
			t.Fatal("permanent/caller failure opened transient breaker")
		}
	}
	for i := 0; i < 501; i++ {
		state.record("chat", fmt.Sprint(i), tts.ErrProviderLimit, now)
	}
	if len(state.until) > 500 {
		t.Fatal("voice breaker map is unbounded")
	}
}
