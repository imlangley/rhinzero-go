// Package diagnostics records a private, bounded, redacted log of a user's
// interactions WITH the bot (inbound messages, bot outbound replies and runtime
// outcomes) so an operator can read actual chronological exchanges over SSH.
//
// Scope is deliberately narrow: interactions with the bot only, media metadata
// only (never bytes or view-once contents), 7 day / 100 MiB retention with
// oldest-first eviction, and no network, goroutine, subprocess or automatic
// injection into AI context. It does not import app/wa/ai/store; only the
// standard library and internal/observability.
package diagnostics

import (
	"time"

	"github.com/imlangley/rhinzero-go/internal/observability"
)

const (
	// DefaultSegmentBytes bounds a single JSONL segment before rotation.
	DefaultSegmentBytes = 4 << 20
	// DefaultTotalBytes is the retained cap across all own segments; the oldest
	// whole segments are evicted to stay at or below it.
	DefaultTotalBytes = 100 << 20
	// DefaultTTL is the retention window, measured from a segment's creation
	// time (encoded in its filename), not its mtime.
	DefaultTTL = 7 * 24 * time.Hour
	// MaxEventBytes bounds a single encoded event; oversized content is trimmed
	// and flagged Truncated rather than silently dropped.
	MaxEventBytes = 128 << 10
	// DefaultLimit is the reader's default event count (most recent kept).
	DefaultLimit = 200
	// maxLimit bounds a caller-supplied --limit.
	maxLimit = 10000

	segmentPrefix = "diag-"
	segmentSuffix = ".jsonl"
)

// Event is one recorded interaction or runtime outcome. Every string field is
// sanitized before storage; Chat and Sender are opaque hashes (see HashID).
type Event struct {
	// Time is the event time (UTC). A zero value is filled at append time.
	Time time.Time `json:"ts"`
	// Type is one of "inbound", "outbound" or "runtime".
	Type string `json:"type"`
	// Chat is the hashed chat identifier.
	Chat string `json:"chat,omitempty"`
	// Sender is the hashed sender identifier.
	Sender string `json:"sender,omitempty"`
	// RequestID is the original inbound message id that triggered this event.
	RequestID string `json:"req,omitempty"`
	// MessageID is the outbound send/message id, when known.
	MessageID string `json:"msg,omitempty"`
	// Command is the command/kind name, e.g. ".ss" or "ai".
	Command string `json:"cmd,omitempty"`
	// Content holds bounded message text/caption/quote/button info.
	Content *Content `json:"content,omitempty"`
	// Outcome is the terminal status, e.g. "sent", "error", "usage".
	Outcome string `json:"outcome,omitempty"`
	// Error is the sanitized error text, if any.
	Error string `json:"error,omitempty"`
	// Meta holds safe runtime metadata (never raw protobuf/provider bodies).
	Meta map[string]string `json:"meta,omitempty"`
	// Truncated reports that a field was cut to honor MaxEventBytes.
	Truncated bool `json:"truncated,omitempty"`
	// Sensitive, when true, causes Append to omit Content, Command, Error and
	// Meta (e.g. an owner credential-set command whose raw args must never be
	// stored).
	Sensitive bool `json:"-"`
}

// Content is the bounded, sanitized message payload.
type Content struct {
	Text    string   `json:"text,omitempty"`
	Caption string   `json:"caption,omitempty"`
	Quote   *Quote   `json:"quote,omitempty"`
	Buttons []Button `json:"buttons,omitempty"`
}

// Quote is the quoted/replied-to message context.
type Quote struct {
	Sender string `json:"sender,omitempty"`
	Text   string `json:"text,omitempty"`
}

// Button is interactive button/list item metadata.
type Button struct {
	ID    string `json:"id,omitempty"`
	Label string `json:"label,omitempty"`
}

// Query filters a read. Zero fields are unset (no filter). Limit defaults to
// DefaultLimit, is clamped to maxLimit and must not be negative.
type Query struct {
	Since  time.Time
	Until  time.Time
	Chat   string
	Sender string
	Limit  int
}

// Result is a read result: selected events plus honest coverage metadata.
type Result struct {
	Events   []Event  `json:"events"`
	Coverage Coverage `json:"coverage"`
}

// Coverage reports what the retained segments actually contain, including
// truncation, partial-tail and gap cases, so a reader never mistakes a lossy
// view for complete history.
type Coverage struct {
	Segments    int           `json:"segments"`
	TotalBytes  int64         `json:"total_bytes"`
	CapBytes    int64         `json:"cap_bytes"`
	TTL         time.Duration `json:"ttl_ns"`
	Valid       int           `json:"valid_events"`     // parsed, well-formed events
	Retained    int           `json:"retained_events"`  // within the TTL window
	Matching    int           `json:"matching_events"`  // retained and matching the query
	Returned    int           `json:"returned"`         // actually printed (<= limit)
	Limited     bool          `json:"limited"`          // Matching exceeded the limit
	Truncated   int           `json:"truncated_events"` // returned events with Truncated
	PartialTail bool          `json:"partial_tail"`
	AtCap       bool          `json:"at_cap"`
	From        time.Time     `json:"from,omitempty"` // retained range start (query-independent)
	To          time.Time     `json:"to,omitempty"`   // retained range end (query-independent)
	Gaps        []string      `json:"gaps,omitempty"`
}

// HashID derives a stable, privacy-safe identifier from a JID or phone number.
// It reuses the observability helper so diagnostics and runtime logs agree.
func HashID(jidOrPhone string) string {
	return observability.HashSender(jidOrPhone)
}
