// artifact.go — trusted, turn-scoped handles for values a tool already produced.
//
// A compatible producer stage registers what it actually produced (a public URL,
// produced text, or — captured at the real outbound ACK or at an internal
// stage-only producer — the exact produced media bytes) under an opaque handle; a consumer stage in the SAME turn resolves
// that handle instead of a model-supplied URL/path. The registry is turn-scoped
// (the engine drops it at turn end), bounded to MaxTurnArtifacts, single-use, and
// re-checks chat/sender/expiry on every take.
//
// Media bytes live ONLY in this in-memory turn registry (the operator-approved
// "current-turn actual bytes"); they are never persisted, never cross a turn and
// never leave the process. A source-page URL is a distinct kind from produced
// bytes: a consumer that needs bytes must never be handed a page URL instead.
package ai

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media"
)

// ArtifactKind is the trusted shape of a reusable value. URL/text flow across
// stages as strings; image/video/audio/document/sticker carry turn-only bytes.
type ArtifactKind string

const (
	ArtifactURL      ArtifactKind = "url"
	ArtifactText     ArtifactKind = "text"
	ArtifactImage    ArtifactKind = "image"
	ArtifactVideo    ArtifactKind = "video"
	ArtifactAudio    ArtifactKind = "audio"
	ArtifactDocument ArtifactKind = "document"
	ArtifactSticker  ArtifactKind = "sticker"
)

// ArtifactTTL bounds a turn-scoped artifact even if a registry were held longer
// than its turn; the engine discards the whole registry when the turn ends.
const ArtifactTTL = time.Hour

// MaxTurnArtifacts bounds one turn's handle space (operator: <=8).
const MaxTurnArtifacts = 8

// MaxTurnArtifactBytes is the AGGREGATE in-memory bound for produced media bytes
// held across one turn; there is no separate per-item cap. A single payload is
// rejected only because it cannot fit the aggregate (or the registry is closed),
// so this value must not be reported as if it were a per-item payload limit.
// Bytes are released as soon as a handle is consumed and dropped entirely at
// turn end. The shared value lives in internal/media so the same number cannot
// drift per package.
const MaxTurnArtifactBytes = media.MaxAITurnBytes

// Artifact is one trusted, runtime-issued reference to a value a tool already
// produced in this turn. Value is a public http(s) URL or produced text; Bytes is
// the exact produced media payload captured at the outbound ACK. Neither is a
// local path or a model-supplied string. Bytes live only for the turn.
type Artifact struct {
	ID        string
	Kind      ArtifactKind
	Value     string // url/text payload
	Bytes     []byte // turn-only media payload; nil for url/text
	Mime      string // media mime, when Bytes is set
	Summary   string
	ChatJID   string
	SenderJID string
	TurnKey   string
	ExpiresAt time.Time
}

type artifactEntry struct {
	art  Artifact
	used bool
}

// ArtifactRegistry is a bounded, single-use, turn-scoped store of trusted
// artifacts. It is not shared across turns and never persists to disk.
type ArtifactRegistry struct {
	mu        sync.Mutex
	chatJID   string
	senderJID string
	turnKey   string
	ttl       time.Duration
	seq       int
	bytes     int // aggregate retained media bytes (MaxTurnArtifactBytes)
	entries   []*artifactEntry
	closed    bool
}

// ArtifactInfo is the opaque, model-safe description of one live handle. It
// carries only the handle id, kind and a bounded summary — never the raw URL,
// text or media bytes.
type ArtifactInfo struct {
	ID      string
	Kind    ArtifactKind
	Summary string
	Media   bool
}

// NewArtifactRegistry builds an empty registry bound to one chat/sender/turn.
// A non-positive ttl falls back to ArtifactTTL.
func NewArtifactRegistry(chatJID, senderJID, turnKey string, ttl time.Duration) *ArtifactRegistry {
	if ttl <= 0 {
		ttl = ArtifactTTL
	}
	return &ArtifactRegistry{chatJID: chatJID, senderJID: senderJID, turnKey: turnKey, ttl: ttl}
}

func (r *ArtifactRegistry) Matches(chat, sender string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.closed && chat == r.chatJID && sender == r.senderJID
}

// Issue registers one trusted artifact and returns its opaque handle. The
// oldest entry is evicted once the cap is reached. A blank value or kind is
// rejected so an empty result never becomes a consumable reference.
func (r *ArtifactRegistry) Issue(kind ArtifactKind, value, summary string, now time.Time) (string, bool) {
	if r == nil || value == "" || kind == "" {
		return "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || len(value) > 32<<10 || len(summary) > 512 || (kind != ArtifactURL && kind != ArtifactText) {
		return "", false
	}
	if kind == ArtifactURL {
		u, err := url.Parse(value)
		if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || len(value) > 2048 {
			return "", false
		}
	}
	r.seq++
	id := artifactID(r.seq)
	r.entries = append(r.entries, &artifactEntry{art: Artifact{
		ID: id, Kind: kind, Value: value, Summary: summary,
		ChatJID: r.chatJID, SenderJID: r.senderJID, TurnKey: r.turnKey,
		ExpiresAt: now.Add(r.ttl),
	}})
	r.trimLocked()
	return id, true
}

// IssueMedia registers the exact media bytes a stage produced (captured at the
// real outbound ACK) under a turn-only handle. Bytes are held in memory for the
// turn only and never persisted. The registry enforces the per-turn aggregate
// byte cap; an over-cap issue is rejected (the caller treats it as unproduced).
func (r *ArtifactRegistry) IssueMedia(kind ArtifactKind, data []byte, mime, summary string, now time.Time) (string, bool) {
	if r == nil || len(data) == 0 || kind == "" {
		return "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.bytes+len(data) > MaxTurnArtifactBytes || len(summary) > 512 {
		return "", false
	}
	switch kind {
	case ArtifactImage, ArtifactVideo, ArtifactAudio, ArtifactDocument, ArtifactSticker:
	default:
		return "", false
	}
	r.seq++
	id := artifactID(r.seq)
	r.bytes += len(data)
	r.entries = append(r.entries, &artifactEntry{art: Artifact{
		ID: id, Kind: kind, Bytes: data, Mime: mime, Summary: summary,
		ChatJID: r.chatJID, SenderJID: r.senderJID, TurnKey: r.turnKey,
		ExpiresAt: now.Add(r.ttl),
	}})
	r.trimLocked()
	return id, true
}

func artifactID(sequence int) string {
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return ""
	}
	return "a" + hex.EncodeToString(nonce[:]) + "-" + strconv.Itoa(sequence)
}

// trimLocked evicts the oldest entries past MaxTurnArtifacts, releasing their
// bytes so the aggregate bound is honoured even across a long producer chain.
func (r *ArtifactRegistry) trimLocked() {
	for len(r.entries) > MaxTurnArtifacts {
		r.bytes -= len(r.entries[0].art.Bytes)
		r.entries = r.entries[1:]
	}
}

// Revision is a monotonic count of issues, so a caller can tell whether a stage
// produced anything even after the bounded ring evicted an older entry.
func (r *ArtifactRegistry) Revision() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seq
}

// Take resolves one handle for the given chat+sender, marking it used so the
// same reference can never drive a second stage. Chat, sender, expiry and the
// single-use flag are all re-checked here.
func (r *ArtifactRegistry) Take(id, chatJID, senderJID string, now time.Time) (Artifact, bool) {
	return r.take(func(e *artifactEntry) bool { return e.art.ID == id }, chatJID, senderJID, now)
}

// TakeLast resolves the newest unused artifact for the given chat+sender. It is
// the "prev"/"tadi" form a model can use inside one batched turn without ever
// seeing a handle id.
func (r *ArtifactRegistry) TakeLast(chatJID, senderJID string, now time.Time) (Artifact, bool) {
	return r.take(func(*artifactEntry) bool { return true }, chatJID, senderJID, now)
}

// TakeNewestMatching resolves the newest unused artifact whose kind the caller
// accepts. It lets "prev" pick the compatible produced value (e.g. the video
// bytes, not an unrelated source-page URL a downloader also registered).
func (r *ArtifactRegistry) TakeNewestMatching(chatJID, senderJID string, now time.Time, match func(ArtifactKind) bool) (Artifact, bool) {
	return r.take(func(e *artifactEntry) bool { return match(e.art.Kind) }, chatJID, senderJID, now)
}

func (r *ArtifactRegistry) take(match func(*artifactEntry) bool, chatJID, senderJID string, now time.Time) (Artifact, bool) {
	if r == nil {
		return Artifact{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if chatJID != r.chatJID || senderJID != r.senderJID {
		return Artifact{}, false
	}
	for i := len(r.entries) - 1; i >= 0; i-- {
		e := r.entries[i]
		if e.used || !match(e) {
			continue
		}
		if !e.art.ExpiresAt.After(now) {
			continue
		}
		e.used = true
		art := e.art
		// Release the retained bytes as soon as the handle is consumed; the
		// returned copy still carries its slice for the current stage.
		r.bytes -= len(e.art.Bytes)
		e.art.Bytes = nil
		return art, true
	}
	return Artifact{}, false
}

// Bytes reports the aggregate produced-media bytes currently held. It exists so
// staging failures can say WHY the aggregate cap rejected a payload instead of
// implying the payload alone exceeded a per-item limit that does not exist.
func (r *ArtifactRegistry) Bytes() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bytes
}

// Unused returns a model-safe description of every live (unused, unexpired)
// handle, oldest first. It never exposes the raw value or bytes.
func (r *ArtifactRegistry) Unused(chatJID, senderJID string, now time.Time) []ArtifactInfo {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if chatJID != r.chatJID || senderJID != r.senderJID {
		return nil
	}
	var out []ArtifactInfo
	for _, e := range r.entries {
		if e.used || !e.art.ExpiresAt.After(now) {
			continue
		}
		out = append(out, ArtifactInfo{
			ID: e.art.ID, Kind: e.art.Kind, Summary: e.art.Summary, Media: len(e.art.Bytes) > 0,
		})
	}
	return out
}

// Close drops every retained handle and zeroes the byte budget. The engine calls
// it when the turn ends or is canceled, so no produced bytes outlive the turn.
func (r *ArtifactRegistry) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = nil
	r.bytes = 0
	r.closed = true
}

// Len reports the number of stored entries (used and unused); tests only.
func (r *ArtifactRegistry) Len() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.entries)
}

type artifactRegistryCtxKey struct{}
type artifactCaptureKey struct{}

// WithArtifactCapture declares the actual output shapes of this command stage.
// Confirmation, progress and unrelated sends must not issue reusable results.
func WithArtifactCapture(ctx context.Context, kinds []string) context.Context {
	return context.WithValue(ctx, artifactCaptureKey{}, append([]string(nil), kinds...))
}

func ArtifactCaptureAllowed(ctx context.Context, kind ArtifactKind) bool {
	if ctx == nil {
		return false
	}
	kinds, _ := ctx.Value(artifactCaptureKey{}).([]string)
	for _, k := range kinds {
		if k == string(kind) {
			return true
		}
	}
	return false
}

type internalStageKey struct{}

// WithInternalStage marks a command stage as producing internal artifacts only:
// it must capture its output into the turn registry instead of delivering an
// intermediate result to the chat. The adapter send funnels read this marker.
func WithInternalStage(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, internalStageKey{}, true)
}

// IsInternalStage reports whether this stage must stage its output instead of
// sending it.
func IsInternalStage(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(internalStageKey{}).(bool)
	return v
}

type artifactBatchKey struct{}

// WithArtifactBatch bounds preparation bytes until the containing stanza ACK.
func WithArtifactBatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, artifactBatchKey{}, &artifactBatch{})
}

type artifactBatch struct {
	media []Artifact
	bytes int
}

// ForkArtifactBatch gives n parallel preparations a batch each; join then adds
// them to ctx's own batch in index order, whatever order they finished in.
func ForkArtifactBatch(ctx context.Context, n int) (forks []context.Context, join func()) {
	forks = make([]context.Context, n)
	for i := range forks {
		forks[i] = WithArtifactBatch(ctx)
	}
	return forks, func() {
		for _, fork := range forks {
			for _, art := range fork.Value(artifactBatchKey{}).(*artifactBatch).media {
				StageArtifactMedia(ctx, art.Kind, art.Bytes, art.Mime)
			}
		}
	}
}

func StageArtifactMedia(ctx context.Context, kind ArtifactKind, data []byte, mime string) {
	batch, ok := ctx.Value(artifactBatchKey{}).(*artifactBatch)
	if !ok || !ArtifactCaptureAllowed(ctx, kind) || len(data) == 0 || batch.bytes+len(data) > MaxTurnArtifactBytes {
		return
	}
	batch.media = append(batch.media, Artifact{Kind: kind, Bytes: data, Mime: mime})
	batch.bytes += len(data)
}

func CommitArtifactBatch(ctx context.Context, now time.Time) {
	batch, ok := ctx.Value(artifactBatchKey{}).(*artifactBatch)
	reg, found := ArtifactRegistryFrom(ctx)
	if !ok || !found {
		return
	}
	for _, art := range batch.media {
		reg.IssueMedia(art.Kind, art.Bytes, art.Mime, "produced "+string(art.Kind), now)
	}
	batch.media = nil
	batch.bytes = 0
}

// WithArtifactRegistry installs the turn's registry on ctx so the command
// bridge can resolve in-turn handles. A nil registry leaves ctx unchanged.
func WithArtifactRegistry(ctx context.Context, reg *ArtifactRegistry) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if reg == nil {
		return ctx
	}
	return context.WithValue(ctx, artifactRegistryCtxKey{}, reg)
}

// ArtifactRegistryFrom returns the turn's registry, if the engine installed one.
func ArtifactRegistryFrom(ctx context.Context) (*ArtifactRegistry, bool) {
	if ctx == nil {
		return nil, false
	}
	reg, ok := ctx.Value(artifactRegistryCtxKey{}).(*ArtifactRegistry)
	return reg, ok && reg != nil
}
