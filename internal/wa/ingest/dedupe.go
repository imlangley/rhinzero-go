package ingest

import (
	"slices"
	"sync"
	"time"
)

// Outcome journal states for one accepted message (v1: dedupeOutcome +
// dedupeInFlight in helpers/client.js). INVARIANT: Succeeded means the accept
// actually served the user; policy drops must never journal an outcome, or
// their redelivery would be silenced forever.
type Outcome uint8

const (
	// OutcomeInFlight: an accept took the message and is dispatching it.
	OutcomeInFlight Outcome = iota
	// OutcomeSucceeded: dispatch completed; any redelivery is a true duplicate.
	OutcomeSucceeded
	// OutcomeFailedRetryOnce: the dispatch failed; the next redelivery gets
	// exactly one retry (see AcquireRetry).
	OutcomeFailedRetryOnce
	// OutcomeFailedNoRetry: some effect completed; retrying the handler could duplicate it.
	OutcomeFailedNoRetry
)

// AcquireResult tells the caller what to do with a frame.
type AcquireResult uint8

const (
	// AcquireProcess: first (or single retry) delivery — dispatch it.
	AcquireProcess AcquireResult = iota
	// AcquireRetry: redelivery after a failed first attempt — the one allowed retry.
	AcquireRetry
	// AcquireDuplicate: already in-flight or succeeded — drop.
	AcquireDuplicate
)

// Deduper defaults (blueprint M2.1).
const (
	DefaultMaxPerChat = 512
	DefaultMaxChats   = 2048
	DefaultTTL        = 15 * time.Minute

	// inFlightTTLFactor keeps a frame that is still being handled (or was dropped
	// without an outcome) longer than a finished one, so a slow job is not started
	// twice by a redelivery.
	inFlightTTLFactor = 4
)

type dedupeEntry struct {
	seen    time.Time
	outcome Outcome
	retries int
}

type dedupeChat struct {
	entries map[string]*dedupeEntry
	order   []string // FIFO insertion order for bounded eviction
	access  time.Time
}

// Deduper is a concurrency-safe per-chat message-id deduper with an outcome
// journal. No goroutines: call Prune periodically (Janitor) to expire old
// entries; expired entries behave like first deliveries again.
type Deduper struct {
	mu         sync.Mutex
	chats      map[string]*dedupeChat
	chatOrder  []string // FIFO order of chat creation for MaxChats eviction
	maxPerChat int
	maxChats   int
	ttl        time.Duration
}

// NewDeduper builds a Deduper; zero values fall back to the defaults.
func NewDeduper(maxPerChat, maxChats int, ttl time.Duration) *Deduper {
	if maxPerChat <= 0 {
		maxPerChat = DefaultMaxPerChat
	}
	if maxChats <= 0 {
		maxChats = DefaultMaxChats
	}
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return &Deduper{
		chats:      make(map[string]*dedupeChat),
		maxPerChat: maxPerChat,
		maxChats:   maxChats,
		ttl:        ttl,
	}
}

// Acquire journals the attempt for (chat, id) at time now and returns what to
// do with the frame. State machine:
//
//	no entry          -> AcquireProcess (entry becomes InFlight)
//	InFlight          -> AcquireDuplicate (concurrent transport redelivery)
//	Succeeded         -> AcquireDuplicate (first copy served the user)
//	FailedRetryOnce   -> AcquireRetry once (retries==0), then AcquireDuplicate
func (d *Deduper) Acquire(chat, id string, now time.Time) AcquireResult {
	if id == "" {
		// Missing id: dispatch once without dedupe (v1 behavior).
		return AcquireProcess
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	c := d.chat(chat, now)
	e, ok := c.entries[id]
	if !ok {
		c.entries[id] = &dedupeEntry{seen: now, outcome: OutcomeInFlight}
		c.order = append(c.order, id)
		d.evictChat(c)
		return AcquireProcess
	}
	switch e.outcome {
	case OutcomeInFlight, OutcomeSucceeded, OutcomeFailedNoRetry:
		return AcquireDuplicate
	case OutcomeFailedRetryOnce:
		if e.retries >= 1 {
			return AcquireDuplicate
		}
		e.retries++
		e.seen = now
		e.outcome = OutcomeInFlight
		return AcquireRetry
	default:
		// Unreachable with the current journal states.
		e.seen = now
		e.outcome = OutcomeInFlight
		return AcquireProcess
	}
}

// Mark records the dispatch outcome for (chat, id). FailedRetryOnce is only
// journaled for an in-flight entry: a drop must never journal an outcome.
func (d *Deduper) Mark(chat, id string, outcome Outcome, now time.Time) {
	if id == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.chats[chat]
	if !ok {
		return
	}
	e, ok := c.entries[id]
	if !ok {
		return
	}
	if e.outcome != OutcomeInFlight {
		return // already terminal (succeeded or locked out)
	}
	if outcome == OutcomeSucceeded || outcome == OutcomeFailedRetryOnce || outcome == OutcomeFailedNoRetry {
		e.outcome = outcome
		e.seen = now
	}
}

// Prune drops entries older than the TTL (and empty chats). Hookable into a
// central janitor; safe to call concurrently.
func (d *Deduper) Prune(now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for chatID, c := range d.chats {
		c.order = slices.DeleteFunc(c.order, func(id string) bool {
			e := c.entries[id]
			ttl := d.ttl
			if e.outcome == OutcomeInFlight {
				ttl *= inFlightTTLFactor
			}
			if now.Sub(e.seen) <= ttl {
				return false
			}
			delete(c.entries, id)
			return true
		})
		if len(c.entries) == 0 {
			d.removeChat(chatID)
		}
	}
}

// chat returns (creating if needed) the chat map and enforces MaxChats by
// evicting the least-recently-accessed chat.
func (d *Deduper) chat(id string, now time.Time) *dedupeChat {
	c, ok := d.chats[id]
	if ok {
		c.access = now
		return c
	}
	if len(d.chats) >= d.maxChats {
		oldest := ""
		// Walk insertion order so equal access timestamps (same-tick traffic)
		// evict the oldest chat, not an arbitrary map-order one.
		for _, chatID := range d.chatOrder {
			if oldest == "" || d.chats[chatID].access.Before(d.chats[oldest].access) {
				oldest = chatID
			}
		}
		if oldest != "" {
			d.removeChat(oldest)
		}
	}
	c = &dedupeChat{entries: make(map[string]*dedupeEntry), access: now}
	d.chats[id] = c
	d.chatOrder = append(d.chatOrder, id)
	return c
}

// removeChat deletes a chat and its insertion-order marker.
func (d *Deduper) removeChat(id string) {
	delete(d.chats, id)
	for i, chatID := range d.chatOrder {
		if chatID == id {
			d.chatOrder = append(d.chatOrder[:i], d.chatOrder[i+1:]...)
			break
		}
	}
}

// evictChat enforces MaxPerChat by evicting the oldest-inserted message ids.
func (d *Deduper) evictChat(c *dedupeChat) {
	for len(c.entries) > d.maxPerChat {
		oldest := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, oldest)
	}
}
