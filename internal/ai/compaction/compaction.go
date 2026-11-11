// Package compaction plans token-budgeted history compaction, mirroring v1
// services/ai/compaction.js. Planning is pure — persistence and the LLM
// summarizer are injected, so the caller owns storage effects.
package compaction

import (
	"context"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// Defaults mirror v1 compaction.js constants.
const (
	// DefaultThresholdTokens of live history before summarizing fires.
	DefaultThresholdTokens = 64_000
	// DefaultMaxHistoryTokens is the hard retention ceiling (4x threshold).
	DefaultMaxHistoryTokens = 256_000
	// DefaultKeepRecentMessages kept verbatim after a compaction. v1 calls
	// this recent_messages_after_compact (default 10); v2 raises it to 25
	// so richer recent context survives summarization.
	DefaultKeepRecentMessages = 25
	// CharsPerToken is the fast estimator divisor (v1 CHARS_PER_TOKEN=4).
	CharsPerToken = 4
	// SummaryMarker prefixes the assistant summary message (v1 wording).
	SummaryMarker = "[Ringkasan percakapan sebelumnya]"
	// OversizedMarker annotates a truncated oversized single message. The
	// user's content is NEVER silently dropped (explicit bounded path).
	OversizedMarker = "[...dipotong karena melebihi batas konteks...]"
)

// Config bounds the planner. Zero fields take the defaults above.
type Config struct {
	ThresholdTokens    int
	MaxHistoryTokens   int
	KeepRecentMessages int
}

func (c Config) threshold() int {
	if c.ThresholdTokens > 0 {
		return c.ThresholdTokens
	}
	return DefaultThresholdTokens
}

func (c Config) maxHistory() int {
	if c.MaxHistoryTokens > 0 {
		return c.MaxHistoryTokens
	}
	return DefaultMaxHistoryTokens
}

func (c Config) keepRecent() int {
	if c.KeepRecentMessages > 0 {
		return c.KeepRecentMessages
	}
	return DefaultKeepRecentMessages
}

// Action is what PlanCompaction decided.
type Action int

const (
	// ActionNone: history is under threshold — no-op.
	ActionNone Action = iota
	// ActionSummarize: split older slice for summarization + recent tail,
	// enforcing the hard ceiling on the result.
	ActionSummarize
	// ActionTruncateOversizedSingle: one single message alone exceeds the
	// hard cap — bounded truncate, NEVER a silent drop. The caller applies
	// Truncations and re-plans next turn.
	ActionTruncateOversizedSingle
)

// Truncation replaces one oversized message in place.
type Truncation struct {
	Index       int
	Original    ai.Message
	Replacement ai.Message
}

// Plan is the compaction decision.
type Plan struct {
	Action      Action
	TotalTokens int // measured BEFORE any slicing

	// ActionSummarize: history[:ToCompact] → SummarizeFunc; the recent tail
	// history[len-RecentCount:] is preserved verbatim.
	ToCompact   int
	RecentCount int

	// ActionTruncateOversizedSingle: bounded replacements, in place.
	Truncations []Truncation
}

// EstimateTokens is the fast budget estimator: (len+3)/4 bytes→tokens,
// matching v1 chars/4 (deliberately under-counts Indonesian ~2 chars/token;
// see v1 calibration note — kept until the trade-off is decided).
func EstimateTokens(s string) int {
	return (len(s) + 3) / 4
}

// EstimateHistoryTokens sums message text estimates.
func EstimateHistoryTokens(history []ai.Message) int {
	total := 0
	for _, m := range history {
		total += EstimateTokens(m.Text)
	}
	return total
}

// PlanCompaction inspects the history and returns the next action, measuring
// the total BEFORE any slicing (v1 invariant: size-based pruning decides,
// never message count).
//
// An oversized single message — one message whose tokens alone exceed the
// hard cap, so no amount of summarizing OTHER messages can save it — takes
// the explicit bounded ActionTruncateOversizedSingle path instead of being
// silently dropped.
//
//	< threshold  → ActionNone
//	>= threshold → ActionSummarize (older slice → SummarizeFunc, recent tail
//	               kept, 256k hard ceiling enforced on the result).
func PlanCompaction(history []ai.Message, cfg Config) Plan {
	maxHistory := cfg.maxHistory()

	// Measure BEFORE slicing.
	total := EstimateHistoryTokens(history)

	// Oversized single messages first: no compaction plan can bound a
	// history that one message alone blows past the cap.
	var truncs []Truncation
	for i, m := range history {
		if EstimateTokens(m.Text) <= maxHistory {
			continue
		}
		truncs = append(truncs, Truncation{
			Index:    i,
			Original: m,
			Replacement: ai.Message{
				Role:       m.Role,
				Text:       TruncateOversizedSingle(m.Text, maxHistory),
				ToolCalls:  m.ToolCalls,
				ToolCallID: m.ToolCallID,
				Name:       m.Name,
			},
		})
	}
	if len(truncs) > 0 {
		return Plan{Action: ActionTruncateOversizedSingle, TotalTokens: total, Truncations: truncs}
	}

	if total < cfg.threshold() || len(history) < 2 {
		return Plan{Action: ActionNone, TotalTokens: total}
	}

	keepRecent := cfg.keepRecent()
	if keepRecent >= len(history) {
		keepRecent = len(history) - 1
	}
	// Hard ceiling enforcement: the preserved tail itself must fit within
	// MaxHistoryTokens. Keep the newest messages that fit, always >= 1
	// (v1 trimHistoryToCap invariant).
	recentCount := 0
	used := 0
	for i := len(history) - 1; i >= len(history)-keepRecent && i >= 0; i-- {
		size := EstimateTokens(history[i].Text)
		if recentCount > 0 && used+size > maxHistory {
			break
		}
		used += size
		recentCount++
	}
	toCompact := len(history) - recentCount
	if toCompact < 6 && total <= maxHistory {
		// v1: fewer than 6 older messages isn't worth a summarizer call —
		// but when the hard ceiling is already blown, compact anyway.
		return Plan{Action: ActionNone, TotalTokens: total}
	}

	return Plan{
		Action:      ActionSummarize,
		TotalTokens: total,
		ToCompact:   toCompact,
		RecentCount: recentCount,
	}
}

// RecentTokens returns the token estimate of the preserved recent tail.
func (p Plan) RecentTokens(history []ai.Message) int {
	if p.Action != ActionSummarize {
		return 0
	}
	return EstimateHistoryTokens(history[len(history)-p.RecentCount:])
}

// Split renders the execution inputs for an ActionSummarize plan: the text
// handed to SummarizeFunc and the preserved recent tail.
func Split(history []ai.Message, plan Plan) (toSummarize, recent []ai.Message) {
	if plan.Action != ActionSummarize {
		return nil, history
	}
	return history[:plan.ToCompact], history[len(history)-plan.RecentCount:]
}

// SummarizeFunc produces the durable summary text for the older slice. A
// summarizer failure must fall back gracefully (see Apply).
type SummarizeFunc func(ctx context.Context, toSummarize []ai.Message) (string, error)

// Apply executes the plan.
//
//   - ActionSummarize → [assistant summary message, recent tail...]. If the
//     summarizer fails or returns empty, it falls back gracefully to a
//     failure marker + recent tail; no history is dropped silently.
//   - ActionTruncateOversizedSingle → history with the oversized messages
//     replaced in place by their bounded Truncations.
//   - ActionNone → history unchanged.
func Apply(ctx context.Context, history []ai.Message, plan Plan, summarize SummarizeFunc) []ai.Message {
	switch plan.Action {
	case ActionTruncateOversizedSingle:
		out := make([]ai.Message, len(history))
		copy(out, history)
		for _, t := range plan.Truncations {
			out[t.Index] = t.Replacement
		}
		return out
	case ActionSummarize:
		toSummarize, recent := Split(history, plan)
		summary := ""
		var err error
		if summarize != nil {
			summary, err = summarize(ctx, toSummarize)
		} else {
			err = ErrNoSummarizer
		}
		summary = strings.TrimSpace(summary)
		if err != nil || summary == "" {
			// Graceful fallback (v1 compaction guard: keep original memory
			// when compaction fails) — marker + recent tail, nothing lost.
			out := make([]ai.Message, 0, len(recent)+1)
			out = append(out, ai.Message{
				Role: ai.RoleAssistant,
				Text: SummaryMarker + "\n(ringkasan gagal dibuat — balas dari riwayat yang ada, jangan mengarang)",
			})
			return append(out, recent...)
		}
		out := make([]ai.Message, 0, len(recent)+1)
		out = append(out, ai.Message{Role: ai.RoleAssistant, Text: SummaryMarker + "\n" + summary})
		return append(out, recent...)
	default:
		return history
	}
}

// ErrNoSummarizer is returned (internally) when Apply is called without one.
var ErrNoSummarizer = contextError("compaction: no summarizer configured")

type contextError string

func (e contextError) Error() string { return string(e) }

// TrimToCap keeps the newest messages that fit within the hard ceiling,
// always keeping at least one message even when it alone exceeds the cap
// (v1 trimHistoryToCap port). Order is preserved.
func TrimToCap(history []ai.Message, cfg Config) []ai.Message {
	if len(history) == 0 {
		return history
	}
	maxChars := cfg.maxHistory() * CharsPerToken
	kept := make([]ai.Message, 0, len(history))
	used := 0
	for i := len(history) - 1; i >= 0; i-- {
		size := len(history[i].Text)
		if len(kept) > 0 && used+size > maxChars {
			break
		}
		kept = append(kept, history[i])
		used += size
	}
	// Reverse in place.
	for l, r := 0, len(kept)-1; l < r; l, r = l+1, r-1 {
		kept[l], kept[r] = kept[r], kept[l]
	}
	return kept
}

// TruncateOversizedSingle bounds a single message that alone exceeds the
// hard cap: keep as much as fits within MaxHistoryTokens chars and append
// the explicit marker — the user's content is NEVER silently dropped.
func TruncateOversizedSingle(text string, maxHistoryTokens int) string {
	maxChars := maxHistoryTokens * CharsPerToken
	if len(text) <= maxChars {
		return text
	}
	keep := maxChars - len(OversizedMarker)
	if keep < 0 {
		keep = 0
	}
	// Cut at a rune boundary (never mid-rune).
	for keep > 0 && text[keep]&0xC0 == 0x80 {
		keep--
	}
	return text[:keep] + OversizedMarker
}
