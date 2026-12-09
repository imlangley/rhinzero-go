// ai_latest_media.go — in-memory authority for the LATEST inbound media frame
// per chat+requester.
//
// The diagnostic defect: after an image was analyzed, a later text-only
// follow-up could only see historical AI chat/result references, so the model
// answered from a stale older image. This cache records the newest admitted
// inbound media frame (opaque message id + kind + time, never bytes) and, only
// once a `.rhin` analysis for that exact frame was actually delivered, the
// already-produced summary. A prompt then reports the latest media
// authoritatively: its own analysis when present, otherwise that the latest
// media was not analyzed and its bytes are unavailable.
//
// Scope and safety: exact chat+requester key, one hour TTL, at most 8 entries
// per key, bounded key count, mutex-guarded. No media bytes, URLs, sender
// identity or content: only the opaque inbound message id, the media kind, a
// timestamp and a capped copy of output the bot already produced. RAM only, no
// schema: a process restart forgets everything safely.
package app

import (
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const (
	// aiLatestMediaTTL is the one-hour retention matching the result-ref ring.
	aiLatestMediaTTL = time.Hour
	// aiLatestMediaPerKeyCap bounds live media frames per chat+requester.
	aiLatestMediaPerKeyCap = 8
	// aiLatestMediaKeyCap bounds how many chat+requester keys are tracked.
	aiLatestMediaKeyCap = 512
	// aiLatestMediaSummaryRunes bounds the copied analysis summary.
	aiLatestMediaSummaryRunes = 400
)

// aiLatestMediaEntry is one admitted inbound media frame. No bytes: only the
// opaque inbound message id, its kind and arrival time, plus (once delivered)
// the analysis summary the bot already produced.
type aiLatestMediaEntry struct {
	messageID string
	kind      ingest.MediaKind
	at        time.Time
	summary   string
}

type aiLatestMediaState struct {
	mu    sync.Mutex
	byKey map[string][]aiLatestMediaEntry // per chat+requester, oldest first
}

func newAILatestMediaState() *aiLatestMediaState {
	return &aiLatestMediaState{byKey: make(map[string][]aiLatestMediaEntry, 64)}
}

func aiLatestMediaKey(chatJID, requesterJID string) string {
	return chatJID + "\x00" + requesterJID
}

// recordInbound marks one admitted inbound media frame as the authoritative
// latest for its chat+requester. A private frame (view-once or
// ephemeral/disappearing) is skipped entirely (prefer no entry), and a
// non-media frame never replaces the marker.
func (s *aiLatestMediaState) recordInbound(chatJID, requesterJID, messageID string, kind ingest.MediaKind, private bool, now time.Time) {
	if s == nil || chatJID == "" || requesterJID == "" || messageID == "" ||
		kind == ingest.MediaNone || private {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := aiLatestMediaKey(chatJID, requesterJID)
	entries := s.liveLocked(s.byKey[key], now)
	for _, e := range entries {
		if e.messageID == messageID {
			s.byKey[key] = entries
			return
		}
	}
	entries = append(entries, aiLatestMediaEntry{messageID: messageID, kind: kind, at: now})
	if len(entries) > aiLatestMediaPerKeyCap {
		entries = entries[len(entries)-aiLatestMediaPerKeyCap:]
	}
	s.evictKeysLocked(key, now)
	s.byKey[key] = entries
}

// recordAnalysis stores the already-produced analysis summary against the EXACT
// latest media frame. It is a no-op when a newer media frame has since
// superseded the frame (marker mismatch) or the entry already expired, so an
// older turn can never overwrite the newer marker.
func (s *aiLatestMediaState) recordAnalysis(chatJID, requesterJID, messageID, summary string) {
	s.attach(chatJID, requesterJID, messageID, summary, time.Now())
}

func (s *aiLatestMediaState) attach(chatJID, requesterJID, messageID, summary string, now time.Time) {
	if s == nil || chatJID == "" || requesterJID == "" || messageID == "" {
		return
	}
	summary = aiLatestMediaSummaryText(summary)
	if summary == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := aiLatestMediaKey(chatJID, requesterJID)
	entries := s.liveLocked(s.byKey[key], now)
	if len(entries) == 0 {
		delete(s.byKey, key)
		return
	}
	last := len(entries) - 1
	if entries[last].messageID == messageID {
		entries[last].summary = summary
	}
	s.byKey[key] = entries
}

// latest returns the authoritative latest-media status for one chat+requester,
// or nil when there is no live media frame.
func (s *aiLatestMediaState) latest(chatJID, requesterJID string, now time.Time) *composer.LatestMediaInput {
	if s == nil || chatJID == "" || requesterJID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := aiLatestMediaKey(chatJID, requesterJID)
	entries := s.liveLocked(s.byKey[key], now)
	if len(entries) == 0 {
		delete(s.byKey, key)
		return nil
	}
	s.byKey[key] = entries
	last := entries[len(entries)-1]
	in := &composer.LatestMediaInput{Kind: latestMediaKindLabel(last.kind), At: last.at.UnixMilli()}
	if last.summary != "" {
		in.Analyzed = true
		in.Summary = last.summary
	}
	return in
}

// liveLocked drops entries older than the TTL and compacts in place.
func (s *aiLatestMediaState) liveLocked(entries []aiLatestMediaEntry, now time.Time) []aiLatestMediaEntry {
	if len(entries) == 0 {
		return entries
	}
	kept := entries[:0]
	for _, e := range entries {
		if now.Sub(e.at) < aiLatestMediaTTL {
			kept = append(kept, e)
		}
	}
	return kept
}

// evictKeysLocked keeps the key count bounded when adding a new key: expired
// keys first, then the oldest live key. Entries are append-ordered, so the last
// entry is the newest and an expired last entry means the whole key is stale.
func (s *aiLatestMediaState) evictKeysLocked(current string, now time.Time) {
	if _, exists := s.byKey[current]; exists || len(s.byKey) < aiLatestMediaKeyCap {
		return
	}
	for key, entries := range s.byKey {
		if key == current || len(entries) == 0 {
			continue
		}
		if now.Sub(entries[len(entries)-1].at) >= aiLatestMediaTTL {
			delete(s.byKey, key)
		}
	}
	if len(s.byKey) < aiLatestMediaKeyCap {
		return
	}
	var oldestKey string
	var oldest time.Time
	for key, entries := range s.byKey {
		if key == current || len(entries) == 0 {
			continue
		}
		if at := entries[len(entries)-1].at; oldestKey == "" || at.Before(oldest) {
			oldest, oldestKey = at, key
		}
	}
	if oldestKey != "" {
		delete(s.byKey, oldestKey)
	}
}

// aiLatestMediaSummaryText strips control characters, collapses whitespace and
// caps the summary at a rune boundary.
func aiLatestMediaSummaryText(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == 0 || (r < 0x20 && r != '\n' && r != '\t') {
			return ' '
		}
		return r
	}, s)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > aiLatestMediaSummaryRunes {
		s = string([]rune(s)[:aiLatestMediaSummaryRunes])
	}
	return s
}

func latestMediaKindLabel(k ingest.MediaKind) string {
	switch k {
	case ingest.MediaImage:
		return "image"
	case ingest.MediaVideo:
		return "video"
	case ingest.MediaGif:
		return "gif"
	case ingest.MediaSticker, ingest.MediaAnimatedSticker:
		return "sticker"
	case ingest.MediaAudio:
		return "audio"
	case ingest.MediaVoiceNote:
		return "voice"
	case ingest.MediaDocument:
		return "document"
	default:
		return "media"
	}
}
