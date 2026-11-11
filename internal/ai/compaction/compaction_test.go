package compaction

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func msg(role ai.Role, text string) ai.Message { return ai.Message{Role: role, Text: text} }

// msgs builds n alternating messages, each ~tokenBudget tokens of filler.
func msgs(n, tokenBudget int) []ai.Message {
	out := make([]ai.Message, n)
	filler := strings.Repeat("x", tokenBudget*CharsPerToken-10)
	for i := range out {
		role := ai.RoleUser
		if i%2 == 1 {
			role = ai.RoleAssistant
		}
		out[i] = msg(role, filler[:CharsPerToken*tokenBudget-10-len(itoa(i))]+itoa(i))
	}
	return out
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	digits := ""
	for i > 0 {
		digits = string(rune('0'+i%10)) + digits
		i /= 10
	}
	return digits
}

// ── Estimator

func TestEstimateTokens(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", 0},
		{"abc", 1},                      // ceil(3/4)
		{"abcd", 1},                     // 4/4
		{"abcde", 2},                    // ceil(5/4)
		{strings.Repeat("x", 400), 100}, // v1: chars/4
	}
	for _, tc := range cases {
		if got := EstimateTokens(tc.in); got != tc.want {
			t.Errorf("EstimateTokens(%d chars) = %d, want %d", len(tc.in), got, tc.want)
		}
	}
}

// ── Below threshold: no-op

func TestBelowThresholdNoOp(t *testing.T) {
	// 70 short messages: way under 64k tokens (v1 regression case).
	history := msgs(70, 20)
	plan := PlanCompaction(history, Config{})
	if plan.Action != ActionNone {
		t.Errorf("short history must not compact, got action %d", plan.Action)
	}
	if plan.TotalTokens != EstimateHistoryTokens(history) {
		t.Errorf("total must be measured before slicing")
	}
	if got := Apply(context.Background(), history, plan, nil); len(got) != len(history) {
		t.Errorf("Apply must be a no-op for ActionNone")
	}
}

// ── Above threshold: compact with mock summarizer

func TestAboveThresholdCompacts(t *testing.T) {
	cfg := Config{KeepRecentMessages: 3}
	// 10 messages x 20k tokens = 200k total > 64k; each under the 256k cap.
	history := msgs(10, 20_000)
	plan := PlanCompaction(history, cfg)
	if plan.Action != ActionSummarize {
		t.Fatalf("expected ActionSummarize, got %d", plan.Action)
	}
	if plan.TotalTokens != EstimateHistoryTokens(history) {
		t.Error("tokens must be measured BEFORE slicing")
	}

	toSummarize, recent := Split(history, plan)
	if len(recent) != 3 || len(toSummarize) != 7 {
		t.Fatalf("split wrong: %d to summarize, %d recent", len(toSummarize), len(recent))
	}

	called := 0
	summarize := func(_ context.Context, older []ai.Message) (string, error) {
		called++
		if len(older) != 7 {
			t.Errorf("summarizer got %d messages, want 7", len(older))
		}
		return "ringkasan padat percakapan", nil
	}

	out := Apply(context.Background(), history, plan, summarize)
	if called != 1 {
		t.Fatalf("summarizer called %d times", called)
	}
	if len(out) != 4 {
		t.Fatalf("compacted history has %d messages, want 4 (summary + 3 recent)", len(out))
	}
	if out[0].Role != ai.RoleAssistant || !strings.HasPrefix(out[0].Text, SummaryMarker) {
		t.Errorf("first message must be the summary marker, got %+v", out[0])
	}
	if !strings.Contains(out[0].Text, "ringkasan padat percakapan") {
		t.Error("summary text missing")
	}
	// Recent tail preserved verbatim, in order.
	for i := 0; i < 3; i++ {
		if out[i+1].Text != history[7+i].Text {
			t.Errorf("recent tail message %d altered", i)
		}
	}
}

// ── Hard 256k ceiling enforcement

func TestHardCeilingEnforcement(t *testing.T) {
	cfg := Config{}
	// 30 x 15k tokens = 450k total; under cap per message, over the 256k cap
	// in total → compaction fires even though fewer than 6 messages sit in
	// the older slice, because the ceiling is already blown.
	history := msgs(30, 15_000)
	plan := PlanCompaction(history, cfg)
	if plan.Action != ActionSummarize {
		t.Fatalf("over-cap history must compact, got action %d", plan.Action)
	}
	// The recent tail must fit inside the ceiling after compaction.
	if got := plan.RecentTokens(history); got > DefaultMaxHistoryTokens {
		t.Errorf("recent tail = %d tokens exceeds 256k ceiling", got)
	}
	if plan.ToCompact < 1 {
		t.Error("ceiling enforcement must leave something to summarize")
	}
}

// TrimToCap keeps the newest fitting messages in order, always >= 1.
func TestTrimToCap(t *testing.T) {
	cfg := Config{}
	history := msgs(400, 20_000)
	trimmed := TrimToCap(history, cfg)
	if len(trimmed) >= len(history) {
		t.Fatalf("trim did not reduce: %d", len(trimmed))
	}
	if got := EstimateHistoryTokens(trimmed); got > DefaultMaxHistoryTokens {
		t.Errorf("trimmed history %d tokens over the 256k cap", got)
	}
	if trimmed[len(trimmed)-1].Text != history[len(history)-1].Text {
		t.Error("newest message must survive the trim")
	}
	// Order preserved.
	for i, m := range trimmed {
		if m.Text != history[len(history)-len(trimmed)+i].Text {
			t.Errorf("trim reordered messages at %d", i)
		}
	}
	// A single message alone over the cap still keeps one message.
	solo := []ai.Message{msg(ai.RoleUser, strings.Repeat("x", (DefaultMaxHistoryTokens+10_000)*CharsPerToken))}
	if got := TrimToCap(solo, cfg); len(got) != 1 {
		t.Errorf("over-cap single message must still keep 1, kept %d", len(got))
	}
}

// ── Summarizer failure: graceful fallback, nothing silently dropped

func TestSummarizerFailureGracefulFallback(t *testing.T) {
	cfg := Config{KeepRecentMessages: 3}
	history := msgs(10, 20_000)
	plan := PlanCompaction(history, cfg)

	summarize := func(_ context.Context, _ []ai.Message) (string, error) {
		return "", errors.New("model unavailable")
	}
	out := Apply(context.Background(), history, plan, summarize)
	if len(out) != 4 {
		t.Fatalf("fallback must still produce summary-slot + recent tail, got %d", len(out))
	}
	if !strings.Contains(out[0].Text, "ringkasan gagal") {
		t.Errorf("failure must be explicit, got %q", out[0].Text)
	}
	for i := 0; i < 3; i++ {
		if out[i+1].Text != history[7+i].Text {
			t.Errorf("recent tail must survive the fallback (message %d altered)", i)
		}
	}

	// Empty summary treated the same as a failure.
	empty := func(_ context.Context, _ []ai.Message) (string, error) { return "   ", nil }
	out = Apply(context.Background(), history, plan, empty)
	if len(out) != 4 || !strings.Contains(out[0].Text, "ringkasan gagal") {
		t.Error("empty summary must take the same graceful fallback")
	}

	// No summarizer configured at all: same fallback, no panic.
	out = Apply(context.Background(), history, plan, nil)
	if len(out) != 4 {
		t.Errorf("nil summarizer fallback wrong size %d", len(out))
	}
}

// ── Oversized single message: explicit bounded truncate, never a silent drop

func TestOversizedSingleMessageTruncated(t *testing.T) {
	cfg := Config{}
	// A single 300k-token paste.
	// 300k tokens ≈ 1.2M chars of "user paste " filler.
	pasteLen := 300_000 * CharsPerToken / 11 * 11
	history := []ai.Message{msg(ai.RoleUser, strings.Repeat("user paste ", pasteLen/11))}
	plan := PlanCompaction(history, cfg)
	if plan.Action != ActionTruncateOversizedSingle {
		t.Fatalf("single 300k-token message must take the truncate path, got action %d", plan.Action)
	}
	if len(plan.Truncations) != 1 || plan.Truncations[0].Index != 0 {
		t.Fatalf("expected one truncation at index 0, got %+v", plan.Truncations)
	}

	out := Apply(context.Background(), history, plan, nil)
	if len(out) != 1 {
		t.Fatalf("message must be replaced in place, got %d messages", len(out))
	}
	replacement := out[0].Text
	if !strings.Contains(replacement, OversizedMarker) {
		t.Error("truncated message must carry the explicit marker")
	}
	if strings.HasSuffix(replacement, OversizedMarker) && len(replacement) <= len(OversizedMarker) {
		t.Error("truncation kept no content at all — silent drop in disguise")
	}
	if got := EstimateTokens(replacement); got > DefaultMaxHistoryTokens {
		t.Errorf("truncated message = %d tokens, still over the 256k cap", got)
	}
	if replacement[0] != 'u' {
		t.Error("truncation must keep the head of the user's content")
	}
	if !strings.Contains(replacement, "user paste") {
		t.Error("truncation must preserve real content, not just the marker")
	}
	// The original is untouched (plan carries the replacement, caller swaps).
	if len(history[0].Text) != pasteLen {
		t.Error("original message must not be mutated")
	}
}

// Oversized message inside a longer history: truncation path fires first,
// other messages untouched.
func TestOversizedWithinHistory(t *testing.T) {
	cfg := Config{}
	history := append(msgs(5, 10_000), msg(ai.RoleUser, strings.Repeat("z", 300_000*CharsPerToken)))
	plan := PlanCompaction(history, cfg)
	if plan.Action != ActionTruncateOversizedSingle {
		t.Fatalf("want truncate path, got %d", plan.Action)
	}
	if len(plan.Truncations) != 1 || plan.Truncations[0].Index != 5 {
		t.Fatalf("expected truncation at index 5, got %+v", plan.Truncations)
	}
	for i := 0; i < 5; i++ {
		if plan.Truncations[0].Replacement.Text == history[i].Text {
			t.Error("unrelated message must not be truncated")
		}
	}
}

// ── Edge cases

func TestEdgeCases(t *testing.T) {
	// Empty history.
	if plan := PlanCompaction(nil, Config{}); plan.Action != ActionNone {
		t.Error("empty history must be ActionNone")
	}
	// Single small message.
	if plan := PlanCompaction([]ai.Message{msg(ai.RoleUser, "hi")}, Config{}); plan.Action != ActionNone {
		t.Error("single short message must be ActionNone")
	}
	// Exactly at the threshold (64k) is still a no-op: only > compacts.
	exactly := []ai.Message{
		msg(ai.RoleUser, strings.Repeat("x", 64_000*CharsPerToken/2)),
		msg(ai.RoleAssistant, strings.Repeat("x", 64_000*CharsPerToken/2)),
	}
	if plan := PlanCompaction(exactly, Config{}); plan.Action != ActionNone {
		t.Errorf("at-threshold history must be ActionNone, got %d", plan.Action)
	}
	// Crossing the threshold with enough older messages compacts.
	over := msgs(40, 2_000) // 80k tokens total
	if plan := PlanCompaction(over, Config{}); plan.Action != ActionSummarize {
		t.Errorf("80k-token 40-message history must compact, got %d", plan.Action)
	}
	// Over the threshold but too few older messages to summarize: no-op
	// (v1 needs ≥6 compactable messages).
	fewOld := msgs(27, 2_500) // 67.5k tokens, toCompact = 2
	if plan := PlanCompaction(fewOld, Config{}); plan.Action != ActionNone {
		t.Errorf("too-few-older-messages history must stay ActionNone, got %d", plan.Action)
	}
}

// Config defaults resolve like v1 constants.
func TestConfigDefaults(t *testing.T) {
	cfg := Config{}
	if cfg.threshold() != 64_000 || cfg.maxHistory() != 256_000 || cfg.keepRecent() != 25 {
		t.Errorf("defaults wrong: %d/%d/%d", cfg.threshold(), cfg.maxHistory(), cfg.keepRecent())
	}
}

// compiles: keep helper referenced
var _ = msgs
