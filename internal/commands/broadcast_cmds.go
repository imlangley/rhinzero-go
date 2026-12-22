// broadcast_cmds.go — owner-only group broadcast (v1 services/broadcast/*).
//
// Source anchors:
//
//	services/broadcast/broadcastCommand.js:33-259 — ev.on
//	  {cmd:["broadcast", "bc"], isOwner:true} flow: startSession → mode →
//	  target → preview/confirm; `--dry-run`; >50 extra confirmation; hourly
//	  rate gate; progress every 5; final report; `batal` at every step.
//	services/broadcast/broadcastService.js:5-18,54-68,135-141,168-238,
//	  286-325,327-386 — 10 min session TTL, 80 sends/hour window, delay
//	  1200–2500 ms, retry max 2 with 700 ms base, large-confirm limit 50,
//	  option/target parsing, preview/report bodies, footer shape.
//	services/broadcast/broadcastRuntime.js:202-267,282-315,317-416 — targets
//	  are joined groups only (uniqueGroupJids + @g.us), sequential batch with a
//	  per-target rate check, ACK-only success counting, retry on transient
//	  errors only.
//	services/broadcast/broadcastInteractive.js:43-116 — text bodies for usage,
//	  mode, target list, dry-run, large confirm, rate limit, progress, start.
//
// Deliberate deviations, each with its reason:
//
//   - One complete reply per wizard step. The status/instructions live in the
//     native message body, with the command-backed rows/buttons in the same
//     payload. If the sender is absent or a payload cannot be built, the same
//     body plus explicit commands is sent as text BEFORE any send; a native
//     send failure returns its cause and is never replayed as text.
//   - Paged native target rows use stable 1-based indexes into the session's
//     group list across all pages, so every target stays tappable up to the
//     bounded cap (broadcastMaxTargets), not only the first page.
//   - Targets come ONLY from Deps.GroupLister.ListGroups (groups the bot has
//     joined) and only numeric @g.us ids. v1 unions store chats + preferences,
//     which can surface a chat the bot no longer participates in; joined groups
//     are the narrower, truthful set.
//   - Owner identity decides permission in groups and DMs. Invalid chat
//     addresses and status@broadcast fail closed before work. Drafts remain
//     keyed by canonical owner AND actual chat, with no cross-chat or PN/LID
//     aliasing.
//   - `bc` is v1's broadcast alias. This file keeps v1's broadcast ownership of
//     the word; the parent reconciles any downloader alias at boot.
//   - SW grup (group status) publishes through the shared GroupStatusSender
//     capability. Text drafts may carry a source-confirmed quoted link preview;
//     a missing/mismatched preview degrades to plain text, never a guessed card.
//
// Outcome contract (matches the dispatcher): no-work / bad input / dry-run
// return *dispatch.UsageError so the dispatcher owns the single reply and
// refunds in full — the handler never sends its own hint and returns nil.
// Operational errors keep their cause via %w. Per-target failures are reported
// in one truthful partial report; only an ACKed send is counted as success.
package commands

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// v1 broadcastService.js:5-18 limits. Kept as constants (not configuration) so
// the command layer cannot drift per boot.
const (
	broadcastSessionTTL      = 10 * time.Minute
	broadcastDelayMin        = 1200 * time.Millisecond
	broadcastDelayMax        = 2500 * time.Millisecond
	broadcastRetryBase       = 700 * time.Millisecond
	broadcastRetryMax        = 2
	broadcastRateWindow      = time.Hour
	broadcastRateCap         = 80
	broadcastLargeConfirm    = 50
	broadcastMaxSessions     = 64
	broadcastMaxTargets      = 200
	broadcastMaxDraftBytes   = 4096
	broadcastMaxCaptionBytes = 1024
	broadcastMaxLeafBytes    = 256 << 10
	broadcastMaxDisplayed    = 50
	broadcastTargetRowRunes  = 48
	broadcastMaxFailures     = 20

	// The status media ceilings live in statusInlineLimit (group_status_media.go);
	// the precise per-kind check (sticker static vs animated, the 90 s video
	// limit) runs AFTER the bytes arrive. This pre-download cap only refuses an
	// obviously oversized source before it is fetched.

	// broadcastMaxWrapperDepth mirrors ingest's own unwrap cap (8). The replay
	// walk refuses anything deeper rather than approving a crafted loop.
	broadcastMaxWrapperDepth = 8

	// Source-preview caps mirror v1 connection/linkPreview.js:28-40,123-151.
	// Only the whitelisted fields of a quoted extendedTextMessage are copied.
	groupStatusPreviewTitleCap       = 200
	groupStatusPreviewDescriptionCap = 500
	groupStatusPreviewMetadataURLCap = 8192
	groupStatusPreviewThumbBytes     = 64 << 10
	groupStatusPreviewDirectPathCap  = 500
)

func broadcastUsageHintFor(prefix string) string {
	return uiJoin("kirim pengumuman ke grup pake "+uiCommand(prefix+"broadcast <teks>"), uiQuote("alur: draft, mode, target, cek dulu, baru kirim. tambah `--dry-run` buat simulasi aja ya"))
}

var broadcastUsageHint = broadcastUsageHintFor(".")

const (
	broadcastNotReady        = "broadcast-nya belum aktif nih"
	broadcastNoAdapter       = "gua belum bisa ambil daftar grup nih, bentar ya"
	broadcastEmptyDraft      = "isi broadcast-nya kosong nih"
	broadcastReplayBlocked   = "konten sekali lihat atau sementara ga bisa gua terusin ya"
	broadcastSWGCUnavailable = "mode *sw grup* belum bisa dipake di sini nih"
	broadcastSWGCDocRefused  = "mode *sw grup* cuma buat teks, foto, video, stiker, atau audio ya. dokumen ga bisa jadi status; pake mode *chat grup* aja"
	broadcastMediaUnavail    = "medianya ga bisa gua ambil buat broadcast nih"
	broadcastBusyHint        = "sesi broadcast lagi penuh nih, bentar ya"
	broadcastCancelledHint   = "oke, broadcast-nya gua batalin ya"
	broadcastOwnerOnlyHint   = "fitur ini khusus owner ya"
	broadcastChatOnlyHint    = "broadcast cuma bisa dipake di chat pribadi atau grup yang valid ya"
)

// ErrBroadcastRetryable marks a transport failure that provably happened
// BEFORE anything was sent (e.g. the socket was already down when the send
// began). It is the ONLY error the batch retries: a timeout or a canceled
// context is ambiguous — the message may already have been delivered — so
// retrying those could double-send. A transport must wrap this sentinel only
// when it knows no stanza left the client.
var ErrBroadcastRetryable = errors.New("broadcast: transient pre-send failure (safe to retry)")

// GroupStatusThumbnailMetadata is one complete HQ/favicon descriptor from a
// quoted source preview. v1 drops the WHOLE descriptor when any part is absent
// (linkPreview.js:89-106); no URL is fetched here.
type GroupStatusThumbnailMetadata struct {
	ThumbnailDirectPath  string
	MediaKey             []byte
	ThumbnailSHA256      []byte
	ThumbnailEncSHA256   []byte
	MediaKeyTimestamp    int64
	HasMediaKeyTimestamp bool
	ThumbnailWidth       uint32
	ThumbnailHeight      uint32
}

// GroupStatusPreview is the source-confirmed whitelist of a quoted
// extendedTextMessage preview (v1 connection/linkPreview.js:123-151). No
// contextInfo, quote body, view-once, color, font, payment or unknown field is
// part of this contract. Byte slices are owned copies, never aliases of a quote.
type GroupStatusPreview struct {
	MatchedText     string
	Title           string
	Description     string
	PreviewType     waE2E.ExtendedTextMessage_PreviewType
	JPEGThumbnail   []byte
	ThumbnailWidth  uint32
	ThumbnailHeight uint32
	VideoWidth      uint32
	VideoHeight     uint32
	VideoContentURL string

	ThumbnailDirectPath  string
	MediaKey             []byte
	ThumbnailSHA256      []byte
	ThumbnailEncSHA256   []byte
	MediaKeyTimestamp    int64
	HasMediaKeyTimestamp bool

	VideoContentCaption     string
	MetadataVideoContentURL string
	LinkMediaDuration       uint32
	HasLinkMediaDuration    bool
	SocialMediaPostType     int32
	HasSocialMediaPostType  bool
	LinkInlineVideoMuted    bool

	Favicon *GroupStatusThumbnailMetadata
}

// GroupStatusSpec is one group-status (story-to-group) publish request. It is
// the SHARED contract for `.broadcast mode swgc` (v1
// broadcastService.js:443-454) and `.upswgc`/`.swgroup`/`.swgc` (v1
// group.js:1404-1450). Declared once, here: a second lane must reference this
// type, never redeclare it.
type GroupStatusSpec struct {
	// MediaKind is empty for text, otherwise "image", "video", "audio" or "sticker".
	MediaKind string
	// Media is the downloaded payload; empty for text. The implementer uploads it.
	Media []byte
	// MimeType is the declared MIME of Media.
	MimeType string
	// Caption is the owner-typed (or source) caption, newlines preserved.
	Caption string
	// DurationSeconds is the SELECTED source's declared video length in seconds
	// (0 = unknown). The transport uses it only when the payload's own container
	// duration cannot be read, and refuses a video neither can prove.
	DurationSeconds uint32
	// Preview is source-confirmed quoted preview metadata for a TEXT status.
	// nil means plain text plus the transport's bounded fetch fallback.
	Preview *GroupStatusPreview
}

// GroupStatusSender is the single optional transport capability group-status
// publishing needs. Both the broadcast family and the group-native family
// (`.upswgc`) type-assert this one interface — see groupStatusSender below.
//
// The command layer deliberately does NOT build the status proto itself: the
// pinned whatsmeow exposes the fields (waE2E.Message.GroupStatusMessageV2 →
// FutureProofMessage, field 103; MessageContextInfo.MessageSecret, field 3) but
// no upload-and-wrap seam. An implementer must, per target:
//
//  1. prepare the inner leaf: an ExtendedTextMessage carrying Caption when
//     MediaKind is empty (no upload, no link preview), else upload Media through
//     the wa.Sender.SendMedia upload step and take the transport fields
//     (URL, DirectPath, MediaKey, FileSHA256, FileEncSHA256, FileLength) into
//     the matching media leaf, with Caption applied;
//  2. wrap it exactly like v1:
//     &waE2E.Message{GroupStatusMessageV2: &waE2E.FutureProofMessage{
//     Message: &waE2E.Message{<inner leaf>, MessageContextInfo:
//     &waE2E.MessageContextInfo{MessageSecret: <32 random bytes>}}}};
//  3. send it to the GROUP JID through the SendProto funnel.
//
// The implementer MUST wrap a pre-send failure that provably happened before
// any stanza left the client with ErrBroadcastRetryable, so the broadcast batch
// can retry it safely. Anything ambiguous (timeout, canceled ctx, unknown) must
// be returned unwrapped.
//
// When no transport implements this interface, `.broadcast mode swgc` and
// `.upswgc` answer a usage hint instead of pretending the mode works. No fake
// native support is advertised. A text status carries only a source-confirmed
// quoted preview (or the transport's bounded fallback); no private quote
// context is ever handed to the sender.
type GroupStatusSender interface {
	SendGroupStatus(ctx context.Context, groupJID string, spec GroupStatusSpec) error
}

// ── draft + session state ──────────────────────────────────────────────────

type broadcastMode uint8

const (
	broadcastModeChat broadcastMode = iota
	broadcastModeSWGC
)

type broadcastDraftKind uint8

const (
	broadcastDraftText broadcastDraftKind = iota
	broadcastDraftMedia
)

type broadcastDraft struct {
	kind      broadcastDraftKind
	text      string // text draft body, newlines preserved
	caption   string // media caption, newlines preserved
	mediaKind string // "image", "video", "audio", "sticker", "document"
	leaf      *waE2E.Message
	mimeType  string
	// media is the actual source MediaInfo (size + MIME), captured from the
	// real leaf so SWGC keeps the adapter's pre-download size cap instead of a
	// synthetic zero-size envelope.
	media ingest.MediaInfo
	// preview is built once from a safe quoted source for a TEXT draft. The
	// batch reuses this one immutable value; the transport owns its copies.
	preview *GroupStatusPreview
}

type broadcastTarget struct {
	JID     string
	Subject string
}

type broadcastStep uint8

const (
	broadcastStepMode broadcastStep = iota
	broadcastStepTarget
	broadcastStepConfirm
)

type broadcastSession struct {
	ownerJID  string
	ownerName string
	step      broadcastStep
	mode      broadcastMode
	draft     broadcastDraft
	groups    []broadcastTarget
	selected  []int
	targets   []broadcastTarget
	truncated bool
	dryRun    bool
	largeOK   bool
	mediaData []byte
	mediaMime string
	// soundWebp/sound carry a bot sound sticker's stored payload, resolved once
	// per batch (the pack scan is per chat, not per target); nil = plain forward.
	soundWebp []byte
	sound     *pack.SoundSticker
	exp       time.Time
}

// broadcastState owns every mutable piece of broadcast state: pending drafts,
// the hourly send window and the injectable clock/wait/jitter seams. One
// instance per registration, so there is no process-global session map.
type broadcastState struct {
	mu       sync.Mutex
	sessions map[string]*broadcastSession
	rate     map[uint64]time.Time
	nextID   uint64

	now    func() time.Time
	sleep  func(context.Context, time.Duration) error
	jitter func(int64) int64
}

func newBroadcastState() *broadcastState {
	return &broadcastState{
		sessions: make(map[string]*broadcastSession),
		rate:     make(map[uint64]time.Time),
		now:      time.Now,
		sleep:    broadcastSleep,
		jitter: func(max int64) int64 {
			if max <= 0 {
				return 0
			}
			return rand.Int64N(max)
		},
	}
}

// RegisterBroadcastCommands registers the owner-only `.broadcast` route (alias
// `bc`, v1 broadcastCommand.js:38-43). The parent calls it during boot wiring;
// RegisterAll does not, so the command layer never reaches for global state.
//
// It registers exactly ONE route and adds no other command. The returned error
// is non-nil only for a nil registry/deps or a registry collision — never
// because the adapter or a status sender is absent (those degrade to usage
// hints). The handler state lives inside this registration's closure; Go
// reclaims it with the registry, so there is no teardown handle.
func RegisterBroadcastCommands(reg *dispatch.Registry, deps *Deps) error {
	if reg == nil {
		return errors.New("broadcast: nil registry")
	}
	if deps == nil {
		return errors.New("broadcast: nil deps")
	}
	st := newBroadcastState()
	if err := reg.Register(dispatch.RouteSpec{
		Name:        "broadcast",
		Aliases:     []string{"bc"},
		Category:    "owner",
		Description: "Broadcast ke grup yang bot ikuti (owner)",
		OwnerOnly:   true,
		Handler:     st.handler(deps),
	}); err != nil {
		st.close()
		return err
	}
	return nil
}

// handler checks owner, cancellation and chat address before any work.
func (st *broadcastState) handler(deps *Deps) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if cc == nil {
			return &dispatch.UsageError{Message: broadcastUsageHint}
		}
		if cc.Reply == nil {
			return errors.New("broadcast: reply messenger not wired")
		}
		if !cc.IsOwner {
			return &dispatch.UsageError{Message: broadcastOwnerOnlyHint}
		}
		// A canceled request must not touch state or the network. This is the
		// FIRST effect-free check after identity.
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("broadcast: %w", err)
		}
		// Address validation is not permission: an owner may use groups or DMs.
		if !isBroadcastChatAddress(cc.Envelope) {
			return &dispatch.UsageError{Message: broadcastChatOnlyHint}
		}
		if deps == nil {
			return &dispatch.UsageError{Message: broadcastNotReady}
		}
		key, ok := broadcastSessionKey(cc.Envelope)
		if !ok {
			return &dispatch.UsageError{Message: broadcastOwnerOnlyHint}
		}
		raw := strings.TrimSpace(cc.Envelope.RawArgs)
		action, value := splitBroadcastAction(raw)
		now := st.clock()
		st.prune(now)

		switch strings.ToLower(action) {
		case "batal", "cancel", "stop":
			st.drop(key)
			return broadcastReply(ctx, cc, broadcastCancelledHint)
		case "mode":
			if sess, ok := st.get(key, now); ok && sess.step == broadcastStepMode {
				return st.chooseMode(ctx, cc, deps, key, sess, value)
			}
		case "target":
			if sess, ok := st.get(key, now); ok && sess.step == broadcastStepTarget {
				return st.chooseTargets(ctx, cc, deps, key, sess, value)
			}
		case "confirm":
			if sess, ok := st.get(key, now); ok && sess.step == broadcastStepConfirm {
				return st.confirmSend(ctx, cc, deps, key, sess, value)
			}
		}
		// v1 falls through to startSession(text) for any other shape, including
		// a stray `mode`/`target`/`confirm` with no matching pending draft.
		return st.startDraft(ctx, cc, deps, key, raw)
	}
}

// isBroadcastChatAddress accepts personal/group namespaces, never status lists.
func isBroadcastChatAddress(env ingest.Envelope) bool {
	chat := strings.TrimSpace(env.ChatJID)
	user, server, found := strings.Cut(chat, "@")
	if !found || strings.TrimSpace(user) == "" {
		return false
	}
	switch server {
	case "s.whatsapp.net", "lid", "g.us":
		return true
	default:
		return false
	}
}

// broadcastSessionKey scopes a draft to BOTH the canonical sender identity and
// the ACTUAL chat namespace. Two chats never share a draft, and a PN chat is
// never merged with a LID chat (no unverified aliasing). ok is false when the
// sender or chat cannot be resolved.
func broadcastSessionKey(env ingest.Envelope) (string, bool) {
	who := broadcastOwnerKey(env)
	chat := strings.TrimSpace(env.ChatJID)
	if who == "" || chat == "" {
		return "", false
	}
	return who + "|" + chat, true
}

// ── step 1: draft ──────────────────────────────────────────────────────────

func (st *broadcastState) startDraft(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, key, raw string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("broadcast: %w", err)
	}
	text, dryRun := parseBroadcastDraftText(raw)
	draft, err := buildBroadcastDraft(cc.Envelope, text)
	if err != nil {
		return err
	}
	if err := st.open(key, cc.Envelope, draft, dryRun); err != nil {
		return err
	}
	return broadcastReplyMode(ctx, cc, deps, st.modePrompt(deps, menuPrefix(cc.Envelope.Prefix)))
}

// open stores a fresh draft session, replacing any previous one for this
// sender+chat key (v1 sessions.set overwrite). The table is bounded; expired
// entries are pruned first and the oldest session is evicted before refusing.
func (st *broadcastState) open(key string, env ingest.Envelope, draft broadcastDraft, dryRun bool) error {
	now := st.clock()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(now)
	if _, exists := st.sessions[key]; !exists && len(st.sessions) >= broadcastMaxSessions {
		st.evictOldestLocked()
		if len(st.sessions) >= broadcastMaxSessions {
			return &dispatch.UsageError{Message: broadcastBusyHint}
		}
	}
	st.sessions[key] = &broadcastSession{
		ownerJID:  env.SenderJID,
		ownerName: strings.TrimSpace(env.PushName),
		step:      broadcastStepMode,
		draft:     draft,
		dryRun:    dryRun,
		exp:       now.Add(broadcastSessionTTL),
	}
	return nil
}

// buildBroadcastDraft turns the inbound envelope plus the owner-typed text into
// a text or forward-media draft. Pure: no download, no send, no list.
//
// A media draft is approved only when the unwrapped leaf classifies as exactly
// ONE supported storable leaf via store.CustomProtoKind (the shared trust
// classifier: it refuses multi-leaf, wrapper, protocol, unknown and
// MessageContextInfo shapes) AND carries no replay provenance. The approved
// source is cloned and its foreign context/provenance stripped before it is
// frozen, so nothing from the source can leak into a broadcast.
func buildBroadcastDraft(env ingest.Envelope, typed string) (broadcastDraft, error) {
	if raw := broadcastMediaSource(env); raw != nil {
		if err := broadcastRejectReplay(env, raw); err != nil {
			return broadcastDraft{}, err
		}
		inner := broadcastUnwrapApproved(raw)
		if inner == nil {
			return broadcastDraft{}, &dispatch.UsageError{Message: broadcastEmptyDraft}
		}
		kind := store.CustomProtoKind(inner)
		if kind == "" || !broadcastIsMediaKind(kind) {
			return broadcastDraft{}, &dispatch.UsageError{Message: broadcastEmptyDraft}
		}
		caption := cleanBroadcastText(typed)
		captionJIDs := env.MentionedJIDs
		if caption == "" {
			leafText, _ := ingest.ExtractText(inner)
			caption = cleanBroadcastText(leafText)
			captionJIDs = ingest.MentionedJIDsOf(raw)
		}
		if caption == "" && env.Quoted != nil {
			caption = cleanBroadcastText(env.Quoted.Text)
			captionJIDs = ingest.MentionedJIDsOf(env.Quoted.RawQuoted)
		}
		if len(caption) > broadcastMaxCaptionBytes {
			return broadcastDraft{}, &dispatch.UsageError{Message: "caption broadcast kegedean (maks 1 KB)."}
		}
		// Neutralize with the caption SOURCE's own mention metadata: a short or
		// opaque "@abc" is only detectable when its JID is known. The JIDs are
		// never forwarded to a target, and the result stays inside the same cap.
		caption = mention.Passive(caption, captionJIDs)
		if len(caption) > broadcastMaxCaptionBytes {
			return broadcastDraft{}, &dispatch.UsageError{Message: "caption broadcast kegedean (maks 1 KB)."}
		}
		approved := broadcastApprovedLeaf(inner)
		if approved == nil {
			return broadcastDraft{}, &dispatch.UsageError{Message: broadcastEmptyDraft}
		}
		// The source caption may win pickRicherCaption at send time, so it is
		// neutralized here while its metadata is still available.
		broadcastPassiveLeafCaption(approved, ingest.MentionedJIDsOf(raw))
		if size := proto.Size(approved); size > broadcastMaxLeafBytes {
			return broadcastDraft{}, &dispatch.UsageError{Message: "media broadcast kegedean buat diteruskan."}
		}
		return broadcastDraft{
			kind:      broadcastDraftMedia,
			caption:   caption,
			mediaKind: kind,
			leaf:      approved,
			mimeType:  env.Media.MimeType,
			media:     ingest.MediaInfoOf(inner),
		}, nil
	}

	text := cleanBroadcastText(typed)
	textJIDs := env.MentionedJIDs
	if text == "" && env.Quoted != nil && env.Quoted.Media.Kind == ingest.MediaNone {
		// v1 createTextBroadcastDraft: `text || cht.quoted?.text`. The quote's
		// own replay provenance (view-once/ephemeral anywhere in its chain) is
		// refused first, so consumable content is never reused as plain text.
		if err := broadcastQuoteHasReplayProvenance(env.Quoted); err != nil {
			return broadcastDraft{}, err
		}
		text = cleanBroadcastText(env.Quoted.Text)
		textJIDs = ingest.MentionedJIDsOf(env.Quoted.RawQuoted)
	}
	if text == "" {
		return broadcastDraft{}, &dispatch.UsageError{Message: broadcastUsageHintFor(menuPrefix(env.Prefix))}
	}
	if len(text) > broadcastMaxDraftBytes {
		return broadcastDraft{}, &dispatch.UsageError{Message: "teks broadcast kegedean (maks 4 KB)."}
	}
	// Neutralize with the text SOURCE's own mention metadata (typed stanza vs
	// quoted leaf); no JID is transferred to a target, and the result stays
	// inside the same cap.
	text = mention.Passive(text, textJIDs)
	if len(text) > broadcastMaxDraftBytes {
		return broadcastDraft{}, &dispatch.UsageError{Message: "teks broadcast kegedean (maks 4 KB)."}
	}
	return broadcastDraft{kind: broadcastDraftText, text: text, preview: groupStatusSourcePreview(env.Quoted, text)}, nil
}

// broadcastPassiveLeafCaption neutralizes the source caption on the approved
// clone: pickRicherCaption may choose it at send time, and a copied @token must
// never ping anyone. The source's own mention metadata is passed for detection;
// nothing is forwarded.
func broadcastPassiveLeafCaption(leaf *waE2E.Message, jids []string) {
	switch {
	case leaf.GetImageMessage() != nil:
		leaf.ImageMessage.Caption = proto.String(mention.Passive(leaf.ImageMessage.GetCaption(), jids))
	case leaf.GetVideoMessage() != nil:
		leaf.VideoMessage.Caption = proto.String(mention.Passive(leaf.VideoMessage.GetCaption(), jids))
	case leaf.GetDocumentMessage() != nil:
		leaf.DocumentMessage.Caption = proto.String(mention.Passive(leaf.DocumentMessage.GetCaption(), jids))
	}
}

// broadcastIsMediaKind reports whether a store-kind word is a media payload this
// command can forward (text leaves are handled by the text path).
func broadcastIsMediaKind(kind string) bool {
	switch kind {
	case "image", "video", "audio", "sticker", "document":
		return true
	default:
		return false
	}
}

// broadcastMediaSource picks the media leaf a broadcast would forward: the
// quoted target's real leaf first (v1 cht.quoted), else the attached leaf.
func broadcastMediaSource(env ingest.Envelope) *waE2E.Message {
	if env.Quoted != nil && env.Quoted.RawQuoted != nil && env.Quoted.Media.Kind != ingest.MediaNone {
		return env.Quoted.RawQuoted
	}
	if env.Raw != nil && env.Media.Kind != ingest.MediaNone {
		return env.Raw
	}
	return nil
}

// broadcastUnwrapApproved peels WhatsApp wrapper frames to the innermost
// payload, refusing depth exhaustion. Returns nil if the chain is deeper than
// ingest's own cap (a crafted loop must never be approved).
func broadcastUnwrapApproved(raw *waE2E.Message) *waE2E.Message {
	inner, _ := ingest.UnwrapMessage(raw)
	return inner
}

// broadcastRejectReplay refuses view-once and ephemeral content by walking the
// WHOLE wrapper chain, not just the innermost frame. A view-once/ephemeral
// wrapper buried under a document-with-caption or device-sent wrapper must
// still be refused, and a leaf ContextInfo.Expiration or a leaf viewOnce flag
// blocks too (matching the store's own trust boundary).
func broadcastRejectReplay(env ingest.Envelope, raw *waE2E.Message) error {
	if env.IsViewOnce || env.EphemeralExpiration != 0 {
		return &dispatch.UsageError{Message: broadcastReplayBlocked}
	}
	msg := raw
	for depth := 0; depth <= broadcastMaxWrapperDepth && msg != nil; depth++ {
		next, replay := broadcastWrapperStep(msg)
		if replay {
			return &dispatch.UsageError{Message: broadcastReplayBlocked}
		}
		if next == nil {
			break
		}
		msg = next
	}
	inner, _ := ingest.UnwrapMessage(raw)
	if inner == nil {
		// No proto, or a non-nil proto that unwraps to nothing: a crafted or
		// over-deep chain. Fail closed rather than approve an uninspectable
		// payload.
		return &dispatch.UsageError{Message: broadcastReplayBlocked}
	}
	if broadcastLeafViewOnce(inner) {
		return &dispatch.UsageError{Message: broadcastReplayBlocked}
	}
	if ci := broadcastLeafContextInfo(inner); ci != nil && ci.GetExpiration() > 0 {
		return &dispatch.UsageError{Message: broadcastReplayBlocked}
	}
	return nil
}

// broadcastWrapperStep returns the next inner message plus whether the CURRENT
// frame is a view-once/ephemeral wrapper. A bounded self-walk (over
// broadcastMaxWrapperDepth levels) is deliberate: ingest.UnwrapMessage already
// caps its depth, and this second walk guarantees no wrapper kind is skipped
// even when nested under a document/device wrapper.
func broadcastWrapperStep(msg *waE2E.Message) (*waE2E.Message, bool) {
	switch {
	case msg.GetViewOnceMessage() != nil, msg.GetViewOnceMessageV2() != nil,
		msg.GetViewOnceMessageV2Extension() != nil, msg.GetEphemeralMessage() != nil:
		return nil, true
	case msg.GetDocumentWithCaptionMessage() != nil:
		return msg.GetDocumentWithCaptionMessage().GetMessage(), false
	case msg.GetEditedMessage() != nil:
		return msg.GetEditedMessage().GetMessage(), false
	case msg.GetDeviceSentMessage() != nil:
		return msg.GetDeviceSentMessage().GetMessage(), false
	case msg.GetAudioStickerMessage() != nil:
		return msg.GetAudioStickerMessage().GetMessage(), false
	default:
		return nil, false
	}
}

// broadcastQuoteHasReplayProvenance refuses a normalized quote whose own chain
// carries view-once/ephemeral provenance. Returns a UsageError so both the text
// fallback and the group-status command can surface the same refusal.
func broadcastQuoteHasReplayProvenance(q *ingest.QuotedMessage) error {
	if q == nil {
		return nil
	}
	return broadcastRejectReplay(ingest.Envelope{}, q.RawQuoted)
}

var (
	groupStatusURLPattern       = regexp.MustCompile(`(?i)https?://[^\s<>)\]"']+`)
	groupStatusURLTrailingPunct = regexp.MustCompile(`[.,!?;:]+$`)
)

// GroupStatusFirstURL mirrors v1 extractFirstHttpUrl
// (toolkit/web/urlIntentVocabulary.js:3-6): first http(s) URL, trailing sentence
// punctuation removed. Shared with the transport so quote matching and preview
// application cannot drift.
func GroupStatusFirstURL(text string) string {
	match := groupStatusURLPattern.FindString(text)
	if match == "" {
		return ""
	}
	return groupStatusURLTrailingPunct.ReplaceAllString(match, "")
}

// SameGroupStatusURL mirrors v1 sameUrl (linkPreview.js:74-87): normalized
// absolute URLs compare by their parsed form; unparsable values compare as
// trimmed text. No network and no credential stripping happens here.
func SameGroupStatusURL(a, b string) bool {
	left, right := normalizeGroupStatusURL(a), normalizeGroupStatusURL(b)
	if left != "" && right != "" {
		return left == right
	}
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

func normalizeGroupStatusURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return u.String()
}

func cleanGroupStatusString(s string, runeCap int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) > runeCap {
		return string(runes[:runeCap])
	}
	return s
}

func copyGroupStatusBytes(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return append([]byte(nil), b...)
}

// groupStatusURLCandidate applies v1's non-network cleanUrl guard: absolute
// http(s), no embedded credentials, bounded length. DNS/private-host checks
// belong to the transport's trusted URL validator before any apply/fetch.
func groupStatusURLCandidate(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > groupStatusPreviewMetadataURLCap {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return u.String()
}

func groupStatusDescriptor(directPath string, mediaKey, thumbnailSHA256, thumbnailEncSHA256 []byte, timestamp *int64, width, height uint32) *GroupStatusThumbnailMetadata {
	path := strings.TrimSpace(directPath)
	if path == "" {
		return nil
	}
	if len([]rune(path)) > groupStatusPreviewDirectPathCap {
		return nil
	}
	if len(mediaKey) != 32 || len(thumbnailSHA256) != 32 || len(thumbnailEncSHA256) != 32 {
		return nil
	}
	out := &GroupStatusThumbnailMetadata{
		ThumbnailDirectPath: path,
		MediaKey:            copyGroupStatusBytes(mediaKey),
		ThumbnailSHA256:     copyGroupStatusBytes(thumbnailSHA256),
		ThumbnailEncSHA256:  copyGroupStatusBytes(thumbnailEncSHA256),
	}
	if timestamp != nil && *timestamp >= 0 {
		out.MediaKeyTimestamp = *timestamp
		out.HasMediaKeyTimestamp = true
	}
	if width > 0 {
		out.ThumbnailWidth = width
	}
	if height > 0 {
		out.ThumbnailHeight = height
	}
	return out
}

// groupStatusSourcePreview builds the smallest source-confirmed preview from a
// quoted extendedTextMessage. It never reads the quote's body, contextInfo,
// externalAdReply or any attached caption metadata. A replay-flagged or
// unparsable quote yields nil, so callers can still send plain text.
func groupStatusSourcePreview(q *ingest.QuotedMessage, text string) *GroupStatusPreview {
	if q == nil || q.RawQuoted == nil || broadcastQuoteHasReplayProvenance(q) != nil {
		return nil
	}
	link := GroupStatusFirstURL(text)
	if link == "" {
		return nil
	}
	inner, _ := ingest.UnwrapMessage(q.RawQuoted)
	leaf := inner.GetExtendedTextMessage()
	if leaf == nil || !SameGroupStatusURL(leaf.GetMatchedText(), link) {
		return nil
	}
	p := &GroupStatusPreview{MatchedText: link, PreviewType: waE2E.ExtendedTextMessage_NONE}
	// Preview copy is a display surface with no mention list: a copied @number
	// is passive text, never a tag.
	jids := leaf.GetContextInfo().GetMentionedJID()
	p.Title = cleanGroupStatusString(mention.Passive(leaf.GetTitle(), jids), groupStatusPreviewTitleCap)
	p.Description = cleanGroupStatusString(mention.Passive(leaf.GetDescription(), jids), groupStatusPreviewDescriptionCap)
	if leaf.PreviewType != nil {
		p.PreviewType = *leaf.PreviewType
	}
	if thumb := copyGroupStatusBytes(leaf.JPEGThumbnail); len(thumb) > 0 && len(thumb) <= groupStatusPreviewThumbBytes {
		p.JPEGThumbnail = thumb
	}
	if w := leaf.GetThumbnailWidth(); w > 0 {
		p.ThumbnailWidth = w
	}
	if h := leaf.GetThumbnailHeight(); h > 0 {
		p.ThumbnailHeight = h
	}
	if w := leaf.GetVideoWidth(); w > 0 {
		p.VideoWidth = w
	}
	if h := leaf.GetVideoHeight(); h > 0 {
		p.VideoHeight = h
	}
	if u := groupStatusURLCandidate(leaf.GetVideoContentURL()); u != "" {
		p.VideoContentURL = u
	}
	hq := groupStatusDescriptor(leaf.GetThumbnailDirectPath(), leaf.MediaKey,
		leaf.ThumbnailSHA256, leaf.ThumbnailEncSHA256, leaf.MediaKeyTimestamp,
		leaf.GetThumbnailWidth(), leaf.GetThumbnailHeight())
	if hq != nil {
		p.ThumbnailDirectPath = hq.ThumbnailDirectPath
		p.MediaKey = hq.MediaKey
		p.ThumbnailSHA256 = hq.ThumbnailSHA256
		p.ThumbnailEncSHA256 = hq.ThumbnailEncSHA256
		p.HasMediaKeyTimestamp = hq.HasMediaKeyTimestamp
		p.MediaKeyTimestamp = hq.MediaKeyTimestamp
	}
	if faviconLeaf := leaf.GetFaviconMmsMetadata(); faviconLeaf != nil {
		if favicon := groupStatusDescriptor(
			faviconLeaf.GetThumbnailDirectPath(), faviconLeaf.GetMediaKey(),
			faviconLeaf.GetThumbnailSHA256(), faviconLeaf.GetThumbnailEncSHA256(),
			faviconLeaf.MediaKeyTimestamp, faviconLeaf.GetThumbnailWidth(), faviconLeaf.GetThumbnailHeight(),
		); favicon != nil {
			p.Favicon = favicon
		}
	}
	if md := leaf.GetLinkPreviewMetadata(); md != nil {
		if md.SocialMediaPostType != nil {
			p.SocialMediaPostType = int32(*md.SocialMediaPostType)
			p.HasSocialMediaPostType = true
		}
		if d := md.GetLinkMediaDuration(); d > 0 {
			p.LinkMediaDuration = d
			p.HasLinkMediaDuration = true
		}
		if md.GetLinkInlineVideoMuted() {
			p.LinkInlineVideoMuted = true
		}
		if u := groupStatusURLCandidate(md.GetVideoContentURL()); u != "" {
			p.MetadataVideoContentURL = u
		}
		p.VideoContentCaption = cleanGroupStatusString(mention.Passive(md.GetVideoContentCaption(), jids), groupStatusPreviewDescriptionCap)
	}
	// v1 filterExtendedTextPreview refuses a metadata-only matchedText: without
	// title/description/inline thumb/HQ path there is no card to send.
	if p.Title == "" && p.Description == "" && len(p.JPEGThumbnail) == 0 && p.ThumbnailDirectPath == "" {
		return nil
	}
	return p
}

func broadcastLeafViewOnce(msg *waE2E.Message) bool {
	switch {
	case msg.GetImageMessage() != nil:
		return msg.GetImageMessage().GetViewOnce()
	case msg.GetVideoMessage() != nil:
		return msg.GetVideoMessage().GetViewOnce()
	case msg.GetAudioMessage() != nil:
		return msg.GetAudioMessage().GetViewOnce()
	default:
		return false
	}
}

func broadcastLeafContextInfo(msg *waE2E.Message) *waE2E.ContextInfo {
	switch {
	case msg.GetImageMessage() != nil:
		return msg.GetImageMessage().GetContextInfo()
	case msg.GetVideoMessage() != nil:
		return msg.GetVideoMessage().GetContextInfo()
	case msg.GetAudioMessage() != nil:
		return msg.GetAudioMessage().GetContextInfo()
	case msg.GetDocumentMessage() != nil:
		return msg.GetDocumentMessage().GetContextInfo()
	case msg.GetStickerMessage() != nil:
		return msg.GetStickerMessage().GetContextInfo()
	default:
		return nil
	}
}

// broadcastApprovedLeaf deep-clones an already-classified single media leaf and
// strips the source's foreign context and top-level provenance (MessageContextInfo).
// The original proto is never mutated. The result is a bare leaf the send path
// can safely annotate with only our own forwarded markers and footer.
func broadcastApprovedLeaf(inner *waE2E.Message) *waE2E.Message {
	clone, ok := proto.Clone(inner).(*waE2E.Message)
	if !ok || clone == nil {
		return nil
	}
	clone.MessageContextInfo = nil
	switch {
	case clone.GetImageMessage() != nil:
		clone.ImageMessage.ContextInfo = nil
		clone.ImageMessage.ViewOnce = nil
	case clone.GetVideoMessage() != nil:
		clone.VideoMessage.ContextInfo = nil
		clone.VideoMessage.ViewOnce = nil
	case clone.GetAudioMessage() != nil:
		clone.AudioMessage.ContextInfo = nil
		clone.AudioMessage.ViewOnce = nil
	case clone.GetStickerMessage() != nil:
		clone.StickerMessage.ContextInfo = nil
	case clone.GetDocumentMessage() != nil:
		clone.DocumentMessage.ContextInfo = nil
	default:
		return nil
	}
	return clone
}

// ── step 2: mode ───────────────────────────────────────────────────────────

func (st *broadcastState) chooseMode(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, key string, sess broadcastSession, value string) error {
	mode, cancel, ok := normalizeBroadcastMode(value)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("broadcast: %w", err)
	}
	if cancel {
		st.drop(key)
		return broadcastReply(ctx, cc, broadcastCancelledHint)
	}
	if !ok {
		prefix := menuPrefix(cc.Envelope.Prefix)
		return &dispatch.UsageError{Message: "pilih cara kirim ya: " + uiCommand(prefix+"broadcast mode 1") + " buat chat grup atau " + uiCommand(prefix+"broadcast mode 2") + " buat sw grup. batal: " + uiCommand(prefix+"broadcast batal")}
	}
	if mode == broadcastModeSWGC {
		if _, wired := groupStatusSender(deps); !wired {
			st.drop(key)
			return &dispatch.UsageError{Message: broadcastSWGCUnavailable}
		}
		// A status has no document kind, so a document draft can never be
		// relayed as one. Refuse here instead of downloading up to 2 GB and
		// failing at the transport with an "unsupported media kind" error.
		if sess.draft.kind == broadcastDraftMedia && sess.draft.mediaKind == "document" {
			st.drop(key)
			return &dispatch.UsageError{Message: broadcastSWGCDocRefused}
		}
	}
	// Chat mode only FORWARDS the source's encrypted leaf: its mediaKey is fixed,
	// so nothing can be re-encoded or turned into a document without downloading
	// and re-uploading it once per target. Judge it on the leaf's own declared
	// size only (no download here), and never forward an unprovable inline blob.
	if mode == broadcastModeChat && sess.draft.kind == broadcastDraftMedia {
		if err := broadcastForwardCheck(sess.draft); err != nil {
			st.drop(key)
			return err
		}
	}
	if deps.GroupLister == nil {
		st.drop(key)
		return &dispatch.UsageError{Message: broadcastNoAdapter}
	}
	groups, err := deps.GroupLister.ListGroups(ctx)
	if err != nil {
		st.drop(key)
		if errors.Is(err, ErrGroupListRateLimited) {
			return &dispatch.UsageError{Message: "WhatsApp lagi ngebatesin daftar grup nih, coba lagi beberapa menit ya"}
		}
		return fmt.Errorf("broadcast list groups: %w", err)
	}
	targets, truncated := broadcastTargets(groups)
	if len(targets) == 0 {
		st.drop(key)
		return &dispatch.UsageError{Message: "ga ada grup yang bisa dipilih buat broadcast nih"}
	}
	sess.step = broadcastStepTarget
	sess.mode = mode
	sess.groups = targets
	sess.selected = nil
	sess.targets = nil
	sess.truncated = truncated
	if err := st.set(key, sess); err != nil {
		return err
	}
	return st.replyTargetPicker(ctx, cc, deps, sess, 1)
}

func normalizeBroadcastMode(value string) (broadcastMode, bool, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "chat", "grup", "group", "gc", "chat grup":
		return broadcastModeChat, false, true
	case "2", "sw", "swgc", "status", "story", "sw grup", "status grup":
		return broadcastModeSWGC, false, true
	case "batal", "cancel", "stop":
		return broadcastModeChat, true, false
	default:
		return broadcastModeChat, false, false
	}
}

// groupStatusSender resolves the one shared group-status capability. It probes
// both existing optional seams so either family's transport can host it without
// a new Deps field: Deps.Media (the media/messenger surface) and
// Deps.GroupLister (the group surface the group-native lane already extends with
// its own capability interfaces). The first match wins; nil means unsupported.
func groupStatusSender(deps *Deps) (GroupStatusSender, bool) {
	if deps == nil {
		return nil, false
	}
	if deps.Media != nil {
		if sender, ok := deps.Media.(GroupStatusSender); ok && sender != nil {
			return sender, true
		}
	}
	if deps.GroupLister != nil {
		if sender, ok := deps.GroupLister.(GroupStatusSender); ok && sender != nil {
			return sender, true
		}
	}
	return nil, false
}

// broadcastTargets keeps only numeric @g.us ids, dedupes, sorts by subject (v1
// getKnownBroadcastGroups) and bounds the list.
func broadcastTargets(groups []GroupSummary) ([]broadcastTarget, bool) {
	seen := make(map[string]struct{}, len(groups))
	out := make([]broadcastTarget, 0, len(groups))
	for _, g := range groups {
		jid := strings.TrimSpace(g.JID)
		if !isBroadcastGroupJID(jid) {
			continue
		}
		if _, dup := seen[jid]; dup {
			continue
		}
		seen[jid] = struct{}{}
		subject := strings.TrimSpace(g.Subject)
		if subject == "" {
			subject = jid
		}
		out = append(out, broadcastTarget{JID: jid, Subject: subject})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Subject < out[j].Subject })
	truncated := false
	if len(out) > broadcastMaxTargets {
		out = out[:broadcastMaxTargets]
		truncated = true
	}
	return out, truncated
}

// isBroadcastGroupJID accepts only "<digits>@g.us". That rejects phone JIDs,
// opaque @lid identities, status@broadcast and any other namespace outright —
// no digit-based aliasing between namespaces is possible.
func isBroadcastGroupJID(jid string) bool {
	if !strings.HasSuffix(jid, "@g.us") {
		return false
	}
	user := strings.TrimSuffix(jid, "@g.us")
	if user == "" {
		return false
	}
	for i := 0; i < len(user); i++ {
		if user[i] < '0' || user[i] > '9' {
			return false
		}
	}
	return true
}

// ── step 3: targets ────────────────────────────────────────────────────────

func (st *broadcastState) chooseTargets(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, key string, sess broadcastSession, value string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("broadcast: %w", err)
	}
	choice := strings.ToLower(strings.TrimSpace(value))
	prefix := menuPrefix(cc.Envelope.Prefix)
	pages := broadcastTargetPages(len(sess.groups))
	if pageValue, ok := strings.CutPrefix(choice, "page "); ok {
		page, valid := parseBroadcastIndex(strings.TrimSpace(pageValue))
		if !valid || page < 1 || page > pages {
			return &dispatch.UsageError{Message: fmt.Sprintf("halaman target %d ga ada nih (maks %d ya)", page, pages)}
		}
		return st.replyTargetPicker(ctx, cc, deps, sess, page)
	}
	switch {
	case choice == "selesai" || choice == "done" || choice == "lanjut" || choice == "next":
		if len(sess.selected) == 0 {
			return &dispatch.UsageError{Message: "belum ada target yang lu pilih nih. pake " + uiCommand(prefix+"broadcast target semua") + " atau " + uiCommand(prefix+"broadcast target 1,3-5") + " ya"}
		}
		return st.enterConfirm(ctx, cc, deps, key, sess, sess.pickSelected())
	case choice == "reset" || choice == "ulang":
		sess.selected = nil
		if err := st.set(key, sess); err != nil {
			return err
		}
		return st.replyTargetPicker(ctx, cc, deps, sess, 1)
	case strings.HasPrefix(choice, "hapus "):
		kind, indexes := parseBroadcastSelection(strings.TrimSpace(choice[len("hapus "):]), len(sess.groups))
		if kind != "indexes" {
			return &dispatch.UsageError{Message: "nomor target yang mau lu hapus ga bener nih"}
		}
		sess.selected = removeBroadcastIndexes(sess.selected, indexes)
		if err := st.set(key, sess); err != nil {
			return err
		}
		return st.replyTargetPicker(ctx, cc, deps, sess, broadcastPageForIndex(indexes[len(indexes)-1]))
	}

	kind, indexes := parseBroadcastSelection(value, len(sess.groups))
	switch kind {
	case "cancel":
		st.drop(key)
		return broadcastReply(ctx, cc, broadcastCancelledHint)
	case "indexes":
		sess.selected = mergeBroadcastIndexes(sess.selected, indexes)
		if err := st.set(key, sess); err != nil {
			return err
		}
		page := 1
		if len(indexes) > 0 {
			page = broadcastPageForIndex(indexes[len(indexes)-1])
		}
		return st.replyTargetPicker(ctx, cc, deps, sess, page)
	case "all":
		return st.enterConfirm(ctx, cc, deps, key, sess, append([]broadcastTarget(nil), sess.groups...))
	default:
		return &dispatch.UsageError{Message: "target-nya ga bener nih. pake " + uiCommand(prefix+"broadcast target semua") + " atau " + uiCommand(prefix+"broadcast target 1,3-5") + " ya"}
	}
}

func (sess broadcastSession) pickSelected() []broadcastTarget {
	out := make([]broadcastTarget, 0, len(sess.selected))
	for _, index := range sess.selected {
		if index >= 0 && index < len(sess.groups) {
			out = append(out, sess.groups[index])
		}
	}
	return out
}

func (st *broadcastState) enterConfirm(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, key string, sess broadcastSession, targets []broadcastTarget) error {
	prefix := menuPrefix(cc.Envelope.Prefix)
	if len(targets) == 0 {
		return &dispatch.UsageError{Message: "belum ada target yang lu pilih nih. pake " + uiCommand(prefix+"broadcast target semua") + " atau " + uiCommand(prefix+"broadcast target 1,3-5") + " ya"}
	}
	sess.step = broadcastStepConfirm
	sess.targets = targets
	sess.largeOK = false
	if err := st.set(key, sess); err != nil {
		return err
	}
	body := renderBroadcastPreview(sess, prefix)
	return broadcastReplyInteractive(ctx, cc, deps, func() (*waE2E.Message, error) {
		return interactive.BuildNativeFlowQuickReplies("Preview Broadcast", body, "", []interactive.QuickReply{
			{Title: "Kirim", ID: prefix + "broadcast confirm y"},
			{Title: "Batal", ID: prefix + "broadcast batal"},
		})
	}, body)
}

// parseBroadcastSelection ports v1 parseTargetSelection
// (broadcastService.js:173-196): "batal", "semua"/"all"/"*", or a comma/space
// separated list of numbers and inclusive ranges.
func parseBroadcastSelection(input string, total int) (string, []int) {
	value := strings.ToLower(strings.TrimSpace(input))
	switch value {
	case "batal", "cancel", "stop":
		return "cancel", nil
	case "all", "semua", "*":
		indexes := make([]int, 0, total)
		for i := 0; i < total; i++ {
			indexes = append(indexes, i)
		}
		return "all", indexes
	}
	if value == "" || total <= 0 {
		return "invalid", nil
	}
	set := make(map[int]struct{}, 8)
	for _, part := range strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}) {
		if start, end, ok := parseBroadcastRange(part); ok {
			if start < 1 || end < start || end > total {
				return "invalid", nil
			}
			for item := start; item <= end; item++ {
				set[item-1] = struct{}{}
			}
			continue
		}
		item, ok := parseBroadcastIndex(part)
		if !ok || item < 1 || item > total {
			return "invalid", nil
		}
		set[item-1] = struct{}{}
	}
	if len(set) == 0 {
		return "invalid", nil
	}
	indexes := make([]int, 0, len(set))
	for index := range set {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	return "indexes", indexes
}

func parseBroadcastRange(part string) (int, int, bool) {
	start, end, found := strings.Cut(part, "-")
	if !found {
		return 0, 0, false
	}
	from, okFrom := parseBroadcastIndex(start)
	to, okTo := parseBroadcastIndex(end)
	if !okFrom || !okTo {
		return 0, 0, false
	}
	return from, to, true
}

func parseBroadcastIndex(part string) (int, bool) {
	if part == "" {
		return 0, false
	}
	n := 0
	for i := 0; i < len(part); i++ {
		if part[i] < '0' || part[i] > '9' {
			return 0, false
		}
		n = n*10 + int(part[i]-'0')
		if n > 1_000_000 {
			return 0, false
		}
	}
	return n, true
}

func mergeBroadcastIndexes(current, next []int) []int {
	set := make(map[int]struct{}, len(current)+len(next))
	for _, index := range current {
		set[index] = struct{}{}
	}
	for _, index := range next {
		set[index] = struct{}{}
	}
	out := make([]int, 0, len(set))
	for index := range set {
		out = append(out, index)
	}
	sort.Ints(out)
	return out
}

func removeBroadcastIndexes(current, drop []int) []int {
	remove := make(map[int]struct{}, len(drop))
	for _, index := range drop {
		remove[index] = struct{}{}
	}
	out := make([]int, 0, len(current))
	for _, index := range current {
		if _, gone := remove[index]; !gone {
			out = append(out, index)
		}
	}
	return out
}

// ── step 4: confirm + send ─────────────────────────────────────────────────

func (st *broadcastState) confirmSend(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, key string, sess broadcastSession, value string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("broadcast: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "batal", "cancel", "stop", "n":
		st.drop(key)
		return broadcastReply(ctx, cc, broadcastCancelledHint)
	case "y", "ya", "iya", "yes", "gas", "gass", "kirim":
	default:
		prefix := menuPrefix(cc.Envelope.Prefix)
		return &dispatch.UsageError{Message: "balas " + uiCommand(prefix+"broadcast confirm y") + " buat kirim, atau " + uiCommand(prefix+"broadcast batal") + " buat batalin ya"}
	}

	// Dry-run: nothing is sent and nothing is charged. A UsageError makes the
	// dispatcher send this single body and refund in full.
	if sess.dryRun {
		st.drop(key)
		return &dispatch.UsageError{Message: renderBroadcastDryRun(sess)}
	}

	// v1 requires a second `y` above 50 targets (broadcastCommand.js:210-214).
	if len(sess.targets) > broadcastLargeConfirm && !sess.largeOK {
		sess.largeOK = true
		if err := st.set(key, sess); err != nil {
			return err
		}
		prefix := menuPrefix(cc.Envelope.Prefix)
		return broadcastReply(ctx, cc, uiCard("KONFIRMASI EKSTRA", []string{
			fmt.Sprintf("target: %d grup", len(sess.targets)),
			"ini banyak, pake " + uiCommand(prefix+"broadcast confirm y") + " sekali lagi ya",
		}...))
	}

	now := st.clock()
	if !st.canTake(now, len(sess.targets)) {
		used, remaining := st.usage(now)
		st.drop(key)
		return &dispatch.UsageError{Message: renderBroadcastRateLimit(used, remaining, len(sess.targets))}
	}

	if sess.mode == broadcastModeSWGC && sess.draft.kind == broadcastDraftMedia {
		// ONE payload slot from the download through the END of the batch: the
		// bytes stay alive in sess.mediaData for every target, so a slot released
		// before sendBatch would let a second 100 MB payload load next to them.
		// It is taken here, not in the wizard, so no prompt or wait holds it, and
		// the defer releases it on a full success, a partial batch, an error and a
		// cancel alike. Reentrant when the dispatcher already admitted this frame.
		var release func()
		var err error
		if ctx, release, err = media.AcquirePayload(ctx); err != nil {
			st.drop(key)
			return fmt.Errorf("broadcast swgc media: %w", err)
		}
		defer release()
		if err := st.prepareSWGCMedia(ctx, cc, deps, &sess); err != nil {
			st.drop(key)
			return err
		}
	}
	// Resolve a bot sound sticker's stored payload ONCE per batch: the quoted
	// proto hands back no re-sendable audio reference, and a per-target pack
	// scan would repeat the same lookup for every group.
	if sess.mode == broadcastModeChat && sess.draft.kind == broadcastDraftMedia && sess.draft.mediaKind == "sticker" {
		webp, sound, ok, err := broadcastSoundSticker(ctx, deps, cc.Envelope.ChatJID, sess.draft)
		if err != nil {
			st.drop(key)
			return err
		}
		if ok {
			sess.soundWebp, sess.sound = webp, &sound
		}
	}

	st.drop(key)
	return st.sendBatch(ctx, cc, deps, sess)
}

// broadcastForwardCheck refuses a chat-mode media draft that cannot be forwarded
// on its own declared metadata. Chat mode re-sends the source's ENCRYPTED leaf,
// so nothing is downloaded here: the leaf's FileLength is the only evidence.
//
// A document is already non-inline. All inline leaves must declare their size.
func broadcastForwardCheck(draft broadcastDraft) error {
	limit := int64(media.MaxInlineBytes)
	switch draft.mediaKind {
	case "document":
		limit = media.MaxDocumentBytes
	case "sticker":
		limit = media.MaxStickerStaticBytes
		if draft.media.Kind == ingest.MediaAnimatedSticker {
			limit = media.MaxStickerAnimatedBytes
		}
	}
	size := draft.media.Size
	if size > uint64(limit) || (size == 0 && draft.mediaKind != "document") {
		return &dispatch.UsageError{Message: broadcastForwardSizeHint(size, limit, draft.mediaKind != "document")}
	}
	return nil
}

// broadcastForwardSizeHint names the declared size (or says it cannot be read)
// and the ceiling, plus the only workable alternative for an inline payload.
func broadcastForwardSizeHint(size uint64, limit int64, inline bool) string {
	msg := fmt.Sprintf("ukuran medianya ga kebaca dari pesan nih (batas %s ya).", media.LimitLabel(limit))
	if size > 0 {
		msg = media.SizeHint(size, limit)
	}
	if inline {
		msg += " broadcast chat ga bisa nerusin media ini inline, kirim sebagai dokumen dari chat ini ya."
	}
	return msg
}

// prepareSWGCMedia downloads the draft's media once, before the first send, so
// a download failure aborts the batch instead of producing partial sends. The
// size/MIME come from the ACTUAL source leaf via ingest.MediaInfoOf, and the
// shared status guard is applied BOTH before the download (from the declared
// FileLength) and after the bytes arrive, so a synthetic envelope can never skip
// the pre-download size cap and a lying/empty declared length is still caught by
// the real payload. The caller (confirmSend) already holds the payload slot for
// the whole batch, so the download runs inside that admission.
func (st *broadcastState) prepareSWGCMedia(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, sess *broadcastSession) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("broadcast: %w", err)
	}
	if deps.DownloadMedia == nil {
		return &dispatch.UsageError{Message: broadcastMediaUnavail}
	}
	cap := statusInlineLimit(sess.draft.mediaKind)
	if declared := sess.draft.media.Size; declared > uint64(cap) {
		return &dispatch.UsageError{Message: media.SizeHint(declared, cap)}
	}
	data, mime, err := deps.DownloadMedia(ctx, ingest.Envelope{
		ChatJID: "", MessageID: "", Raw: sess.draft.leaf, Media: sess.draft.media,
	})
	if err != nil {
		// A real download failure is a media failure (never a usage hint), so
		// the dispatcher applies the media refund ratio and keeps the cause.
		if cc != nil {
			cc.MarkMediaFailed()
		}
		return fmt.Errorf("broadcast swgc media: %w", err)
	}
	if len(data) == 0 {
		return &dispatch.UsageError{Message: broadcastMediaUnavail}
	}
	// Bad input (too big / a video longer than 90 s) is a usage rejection with
	// the actual value and limit, not a media failure: full refund, one message,
	// and no target is attempted.
	if err := groupStatusMediaGuard(sess.draft.mediaKind, data, sess.draft.media.Seconds); err != nil {
		return err
	}
	sess.mediaData = data
	switch {
	case mime != "":
		sess.mediaMime = mime
	case sess.draft.media.MimeType != "":
		sess.mediaMime = sess.draft.media.MimeType
	default:
		sess.mediaMime = sess.draft.mimeType
	}
	return nil
}

// sendBatch sends sequentially: no goroutine per target, no detached network.
// Every wait and every send observes ctx, and each send reserves one slot of
// the hourly window that is released again when the send did not ACK.
//
// Outcome truthfulness: a batch is "success" ONLY when every target ACKed. On
// any failure/partial/cancel the batch is consumed once and returns a
// *dispatch.UsageError carrying the truthful final report (so the dispatcher
// sends exactly one report and refunds) JOINED with the per-target operational
// causes (so errors.Is still matches). It never reports full success after a
// failure, and never returns a retryable error that would replay the batch.
func (st *broadcastState) sendBatch(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, sess broadcastSession) error {
	total := len(sess.targets)
	if err := broadcastReply(ctx, cc, uiCard("broadcast", []string{
		fmt.Sprintf("mulai kirim ke %d grup ya...", total),
	}...)); err != nil {
		return err
	}

	var okCount, failCount, skipCount, attempted, lastProgress int
	failures := make([]string, 0, broadcastMaxFailures)
	causes := make([]error, 0, 4)

	for i, target := range sess.targets {
		if err := ctx.Err(); err != nil {
			skipCount += total - i
			causes = append(causes, err)
			break
		}
		slot, taken := st.take(st.clock())
		if !taken {
			skipCount += total - i
			causes = append(causes, errors.New("broadcast: hourly send cap reached mid-batch"))
			break
		}
		err := st.sendOne(ctx, cc, deps, sess, target)
		attempted++
		if err != nil {
			st.release(slot)
			failCount++
			causes = append(causes, err)
			if len(failures) < broadcastMaxFailures {
				failures = append(failures, fmt.Sprintf("- %s: %s", broadcastTargetLabel(target), broadcastFailureLabel(err)))
			}
		} else {
			okCount++
			cc.MarkEffect()
		}
		if attempted == total || attempted-lastProgress >= 5 {
			lastProgress = attempted
			_ = broadcastReply(ctx, cc, uiCard("broadcast", []string{
				fmt.Sprintf("progress: %d/%d", attempted, total),
			}...))
		}
		if i < total-1 {
			if werr := st.wait(ctx, st.delay()); werr != nil {
				skipCount += total - i - 1
				causes = append(causes, werr)
				break
			}
		}
	}

	report := renderBroadcastReport(okCount, failCount, skipCount, failures)
	// Full success: the only path that reports success and is counted.
	if failCount == 0 && skipCount == 0 {
		return broadcastReply(ctx, cc, report)
	}
	// Partial/failed/canceled: the dispatcher owns the ONE final report and the
	// refund, and the frame is journaled served (consumed once) so a redelivery
	// can never replay sends. Operational causes ride along for errors.Is.
	usageErr := &dispatch.UsageError{Message: report}
	if len(causes) == 0 {
		return usageErr
	}
	return fmt.Errorf("%w %w", usageErr, errors.Join(causes...))
}

// sendOne retries ONLY when the transport wrapped ErrBroadcastRetryable, which
// asserts nothing was sent. A timeout, a canceled context or an opaque error is
// never retried: it may already have been delivered.
func (st *broadcastState) sendOne(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, sess broadcastSession, target broadcastTarget) error {
	var lastErr error
	for attempt := 0; attempt <= broadcastRetryMax; attempt++ {
		lastErr = st.sendAttempt(ctx, cc, deps, sess, target)
		if lastErr == nil {
			return nil
		}
		if ctx.Err() != nil || !errors.Is(lastErr, ErrBroadcastRetryable) || attempt == broadcastRetryMax {
			break
		}
		if werr := st.wait(ctx, st.retryDelay(attempt)); werr != nil {
			return werr
		}
	}
	return lastErr
}

func (st *broadcastState) sendAttempt(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, sess broadcastSession, target broadcastTarget) error {
	if sess.mode == broadcastModeSWGC {
		sender, ok := groupStatusSender(deps)
		if !ok {
			return errors.New("broadcast: group status sender not wired")
		}
		// Same owner footer as chat mode (v1 buildBroadcastFooter), never a raw
		// foreign caption. SWGC footer carries no mention: a group status has no
		// mention surface, so only the owner label is rendered.
		// shortcut: a sound sticker published as a group status still drops its
		// audio track; upgrade when status sound stickers are requested.
		footer, _ := broadcastFooter(sess.ownerJID, sess.ownerName, broadcastModeSWGC)
		body := sess.draft.caption
		if sess.draft.kind == broadcastDraftText {
			body = sess.draft.text
		}
		if err := sender.SendGroupStatus(ctx, target.JID, GroupStatusSpec{
			MediaKind:       sess.draft.mediaKind,
			Media:           sess.mediaData,
			MimeType:        sess.mediaMime,
			Caption:         joinBroadcastCaption(mention.Passive(body, nil), footer),
			DurationSeconds: sess.draft.media.Seconds,
			Preview:         sess.draft.preview,
		}); err != nil {
			// Inside the batch, any failure yields the batch's single truthful
			// UsageError (full refund, one report), so the per-send error only
			// needs to keep its cause; no media-failed ratio applies here.
			return fmt.Errorf("broadcast group status %s: %w", target.JID, err)
		}
		return nil
	}
	msg := buildBroadcastChatMessage(sess.draft, sess.ownerJID, sess.ownerName)
	if msg == nil {
		return errors.New("broadcast: empty message")
	}
	// A forwarded sound sticker arrives silent (proven by the live broadcast),
	// so the batch resolved the stored WebP+audio once (see confirm) and
	// re-sends them here. Only stickers the bot produced in THIS chat resolve;
	// everything else keeps the plain forward below.
	if sess.sound != nil {
		if sender, ready := deps.Media.(SoundStickerMessenger); ready {
			if err := sender.SendSoundSticker(ctx, target.JID, "", sess.soundWebp, sess.sound.Audio, sess.sound.DurationMS, sess.sound.Waveform); err != nil {
				return fmt.Errorf("broadcast sound sticker %s: %w", target.JID, err)
			}
			return nil
		}
	}
	if err := cc.Reply.Send(ctx, target.JID, msg); err != nil {
		return fmt.Errorf("broadcast send %s: %w", target.JID, err)
	}
	return nil
}

// broadcastSoundSticker resolves the stored sound track for a sticker draft.
// Forwarding the quoted proto delivers a silent sound sticker, so the batch
// re-sends the payload instead: the WebP blob is named by its sha256, exactly
// the leaf's FileSHA256, and SoundFor finds the sidecar captured when the bot
// sent that sticker with audio. ok=false (plain forward) when the cache is
// unwired, the leaf carries no hash, or this chat never captured a sound.
func broadcastSoundSticker(ctx context.Context, deps *Deps, chatJID string, draft broadcastDraft) ([]byte, pack.SoundSticker, bool, error) {
	if deps.PackStore == nil || draft.kind != broadcastDraftMedia || draft.mediaKind != "sticker" || draft.leaf == nil {
		return nil, pack.SoundSticker{}, false, nil
	}
	sm := draft.leaf.GetStickerMessage()
	if sm == nil || len(sm.GetFileSHA256()) != sha256.Size {
		return nil, pack.SoundSticker{}, false, nil
	}
	hash := hex.EncodeToString(sm.GetFileSHA256())
	sound, ok, err := deps.PackStore.SoundFor(ctx, chatJID, hash)
	if err != nil || !ok {
		return nil, pack.SoundSticker{}, false, err
	}
	webp, err := deps.PackStore.Sticker(ctx, chatJID, hash)
	if err != nil {
		return nil, pack.SoundSticker{}, false, fmt.Errorf("broadcast sound sticker: %w", err)
	}
	return webp, sound, true, nil
}

// buildBroadcastChatMessage builds one chat-mode broadcast payload
// (v1 buildChatMessage + buildForwardedContent, broadcastService.js:355-430).
func buildBroadcastChatMessage(draft broadcastDraft, ownerJID, ownerName string) *waE2E.Message {
	footer, ownerMention := broadcastFooter(ownerJID, ownerName, broadcastModeChat)
	if draft.kind == broadcastDraftText {
		// The draft text is passive: a copied @number is never a tag, so it is
		// neutralized unless the owner footer token is the one in view.
		text := joinBroadcastCaption(mention.Passive(draft.text, nil), footer)
		msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String(text),
		}}
		if targets := broadcastMentionTargets(ownerMention, text); len(targets) > 0 {
			msg.ExtendedTextMessage.ContextInfo = &waE2E.ContextInfo{MentionedJID: targets}
		}
		return msg
	}
	return buildForwardedLeaf(draft, footer, ownerMention)
}

// broadcastMentionTargets keeps the owner mention ONLY when its @token is
// visible in the text that actually goes out (exact token, not a prefix). A
// footer dropped by an audio/sticker leaf therefore leaves no hidden mention.
func broadcastMentionTargets(jid, text string) []string {
	if jid == "" {
		return nil
	}
	return mention.Visible(text, []string{jid})
}

// buildForwardedLeaf deep-copies the source leaf, strips every foreign
// context/mention, marks it forwarded (v1 forwardingScore +5) and appends the
// owner footer. The original proto is never mutated.
func buildForwardedLeaf(draft broadcastDraft, footer, ownerMention string) *waE2E.Message {
	if draft.leaf == nil {
		return nil
	}
	cloned, ok := proto.Clone(draft.leaf).(*waE2E.Message)
	if !ok || cloned == nil {
		return nil
	}
	// A fresh ContextInfo drops the source's quoted context and mention list:
	// neither may leak into a broadcast to unrelated groups.
	ci := &waE2E.ContextInfo{
		ForwardingScore: proto.Uint32(5),
		IsForwarded:     proto.Bool(true),
	}
	switch {
	case cloned.GetImageMessage() != nil:
		caption := joinBroadcastCaption(mention.Passive(
			pickRicherBroadcastCaption(cloned.ImageMessage.GetCaption(), draft.caption), nil), footer)
		ci.MentionedJID = broadcastMentionTargets(ownerMention, caption)
		cloned.ImageMessage.ContextInfo = ci
		cloned.ImageMessage.Caption = proto.String(caption)
		cloned.ImageMessage.ViewOnce = nil
	case cloned.GetVideoMessage() != nil:
		caption := joinBroadcastCaption(mention.Passive(
			pickRicherBroadcastCaption(cloned.VideoMessage.GetCaption(), draft.caption), nil), footer)
		ci.MentionedJID = broadcastMentionTargets(ownerMention, caption)
		cloned.VideoMessage.ContextInfo = ci
		cloned.VideoMessage.Caption = proto.String(caption)
		cloned.VideoMessage.ViewOnce = nil
	case cloned.GetAudioMessage() != nil:
		// audioMessage carries no caption field, so the footer text is dropped
		// exactly like v1's `if (caption) message.caption = caption`. Without a
		// visible token the owner mention is dropped with it.
		cloned.AudioMessage.ContextInfo = ci
		cloned.AudioMessage.ViewOnce = nil
	case cloned.GetStickerMessage() != nil:
		cloned.StickerMessage.ContextInfo = ci
	case cloned.GetDocumentMessage() != nil:
		caption := joinBroadcastCaption(mention.Passive(
			pickRicherBroadcastCaption(cloned.DocumentMessage.GetCaption(), draft.caption), nil), footer)
		ci.MentionedJID = broadcastMentionTargets(ownerMention, caption)
		cloned.DocumentMessage.ContextInfo = ci
		cloned.DocumentMessage.Caption = proto.String(caption)
	default:
		return nil
	}
	return cloned
}

// pickRicherBroadcastCaption is v1 pickRicherCaption (broadcastService.js:388-395):
// a line break is worth 1000 characters, so a multiline caption always beats a
// single-line one; on an exact tie the leaf caption wins.
func pickRicherBroadcastCaption(leafCaption, override string) string {
	if override == "" {
		return leafCaption
	}
	if leafCaption == "" {
		return override
	}
	if broadcastCaptionScore(leafCaption) >= broadcastCaptionScore(override) {
		return leafCaption
	}
	return override
}

func broadcastCaptionScore(s string) int {
	return strings.Count(s, "\n")*1000 + len(s)
}

// broadcastFooter mirrors v1 buildBroadcastFooter. The chat footer carries the
// owner mention only for a real phone identity: an @lid is opaque and is never
// rendered as digits. A group status has no mention surface, so SWGC renders the
// safe owner label only (never an @token, never LID digits).
func broadcastFooter(ownerJID, ownerName string, mode broadcastMode) (string, string) {
	if mode == broadcastModeSWGC {
		return "\n\n> _*Broadcast from*_ " + mention.Label(ownerJID, ownerName), ""
	}
	// v1 chat mode returns no footer at all without a phone number, so an
	// opaque @lid owner never renders a digits-looking mention.
	ownerMention := broadcastOwnerMention(ownerJID)
	if ownerMention == "" {
		return "", ""
	}
	token := mention.Token(ownerMention)
	if token == "" {
		return "", ""
	}
	return "\n\n> _*Broadcast from*_ " + token, ownerMention
}

// broadcastOwnerMention is the PN-only owner identity behind the footer mention.
// mention.Canonical is explicit-namespace only: a bare value or LID never
// becomes a phone number here.
func broadcastOwnerMention(ownerJID string) string {
	canonical := mention.Canonical(ownerJID)
	if !strings.HasSuffix(canonical, "@s.whatsapp.net") {
		return ""
	}
	return canonical
}

// joinBroadcastCaption is v1 joinCaptionWithFooter.
func joinBroadcastCaption(caption, footer string) string {
	if footer == "" {
		return caption
	}
	if strings.TrimSpace(caption) == "" {
		return strings.TrimLeft(footer, "\n")
	}
	return strings.TrimRight(caption, " \t\r\n") + footer
}

// ── interactive pickers (one complete message per wizard step) ─────────────

// broadcastReplyInteractive sends ONE native message whose body carries the
// complete status/instructions. The fallback runs only BEFORE any send when the
// sender is absent or the payload cannot be built, so a request is never
// answered twice. A native send failure returns its cause and is marked
// no-retry: an ambiguous send is never replayed as text.
func broadcastReplyInteractive(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, build func() (*waE2E.Message, error), fallback string) error {
	if deps == nil || deps.InteractiveSender == nil {
		return broadcastReply(ctx, cc, fallback)
	}
	msg, err := build()
	if err != nil {
		slog.Warn("broadcast_interactive_build_failed", "err", err.Error())
		return broadcastReply(ctx, cc, fallback)
	}
	cc.MarkNoRetry()
	if err := deps.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg); err != nil {
		return fmt.Errorf("broadcast interactive: %w", err)
	}
	return nil
}

// broadcastReplyMode delivers the mode step as one message. The SW grup action
// is offered only when a group-status sender is wired, but both modes use the
// same target picker afterwards — publishing has no native surface, choosing a
// target does (v1 broadcastCommand.js:106-119).
func broadcastReplyMode(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, body string) error {
	prefix := menuPrefix(cc.Envelope.Prefix)
	buttons := []interactive.QuickReply{{Title: "Chat grup", ID: prefix + "broadcast mode chat"}}
	if _, ok := groupStatusSender(deps); ok {
		buttons = append(buttons, interactive.QuickReply{Title: "SW grup", ID: prefix + "broadcast mode swgc"})
	}
	buttons = append(buttons, interactive.QuickReply{Title: "Batal", ID: prefix + "broadcast batal"})
	return broadcastReplyInteractive(ctx, cc, deps, func() (*waE2E.Message, error) {
		return interactive.BuildNativeFlowQuickReplies("Broadcast", body, "", buttons)
	}, body)
}

// broadcastTargetPages reports how many bounded 50-row pages the picker needs.
func broadcastTargetPages(total int) int {
	if total <= 0 {
		return 1
	}
	return (total + broadcastMaxDisplayed - 1) / broadcastMaxDisplayed
}

func broadcastPageForIndex(index int) int {
	if index < 0 {
		return 1
	}
	return index/broadcastMaxDisplayed + 1
}

// broadcastTargetPageActions returns the page's row ids and the action buttons
// for that page. Row ids use the session's stable 1-based index, not a page-local
// one, so a row keeps selecting the same group on every page.
func broadcastTargetPageActions(prefix string, sess broadcastSession, page int) ([]interactive.ListRow, []interactive.QuickReply) {
	pages := broadcastTargetPages(len(sess.groups))
	start := (page - 1) * broadcastMaxDisplayed
	end := min(start+broadcastMaxDisplayed, len(sess.groups))
	rows := make([]interactive.ListRow, 0, end-start)
	for i := start; i < end; i++ {
		rows = append(rows, interactive.ListRow{
			Title: clampRunes(broadcastTargetLabel(sess.groups[i]), broadcastTargetRowRunes),
			RowID: fmt.Sprintf("%sbroadcast target %d", prefix, i+1),
		})
	}
	buttons := []interactive.QuickReply{
		{Title: "Semua", ID: prefix + "broadcast target semua"},
		{Title: "Selesai", ID: prefix + "broadcast target selesai"},
		{Title: "Reset", ID: prefix + "broadcast target reset"},
		{Title: "Batal", ID: prefix + "broadcast batal"},
	}
	if page > 1 {
		buttons = append(buttons, interactive.QuickReply{
			Title: "Sebelumnya", ID: fmt.Sprintf("%sbroadcast target page %d", prefix, page-1),
		})
	}
	if page < pages {
		buttons = append(buttons, interactive.QuickReply{
			Title: "Berikutnya", ID: fmt.Sprintf("%sbroadcast target page %d", prefix, page+1),
		})
	}
	return rows, buttons
}

// renderBroadcastTargetPage is the complete body of one target step: mode,
// selected count, this page's numbered groups, page position and instructions.
// The same string is the text fallback when native actions are unavailable.
func renderBroadcastTargetPage(sess broadcastSession, page int, prefixes ...string) string {
	prefix := "."
	if len(prefixes) > 0 {
		prefix = menuPrefix(prefixes[0])
	}
	start := (page - 1) * broadcastMaxDisplayed
	end := min(start+broadcastMaxDisplayed, len(sess.groups))
	lines := []string{
		uiFact("mode", broadcastModeLabel(sess.mode)),
		uiFact("total grup", fmt.Sprint(len(sess.groups))),
		"pilih target ya:",
	}
	for i := start; i < end; i++ {
		mark := " "
		if slices.Contains(sess.selected, i) {
			mark = "*"
		}
		lines = append(lines, fmt.Sprintf("%s %d. %s", mark, i+1, broadcastTargetLabel(sess.groups[i])))
	}
	if pages := broadcastTargetPages(len(sess.groups)); pages > 1 {
		lines = append(lines, uiFact("halaman", fmt.Sprintf("%d/%d", page, pages)))
		if page > 1 {
			lines = append(lines, uiCommand(fmt.Sprintf("%sbroadcast target page %d", prefix, page-1)))
		}
		if page < pages {
			lines = append(lines, uiCommand(fmt.Sprintf("%sbroadcast target page %d", prefix, page+1)))
		}
	}
	if sess.truncated {
		lines = append(lines, fmt.Sprintf("daftar dibatasi %d grup ya", len(sess.groups)))
	}
	if len(sess.selected) > 0 {
		lines = append(lines, fmt.Sprintf("Target terpilih: %d.", len(sess.selected)))
	}
	lines = append(lines,
		"ketuk grup di daftar, atau "+uiCommand(prefix+"broadcast target 1,3-5")+".",
		uiCommand(prefix+"broadcast target semua")+" untuk semua, "+
			uiCommand(prefix+"broadcast target selesai")+" buat lanjut, "+
			uiCommand(prefix+"broadcast target reset")+" buat ulang.")
	return uiCard("TARGET BROADCAST", lines...)
}

// replyTargetPicker sends one complete target step for the requested page.
func (st *broadcastState) replyTargetPicker(ctx context.Context, cc *dispatch.CommandContext, deps *Deps, sess broadcastSession, page int) error {
	if len(sess.groups) == 0 {
		return &dispatch.UsageError{Message: "ga ada grup yang bisa dipilih buat broadcast nih"}
	}
	pages := broadcastTargetPages(len(sess.groups))
	if page < 1 || page > pages {
		return &dispatch.UsageError{Message: fmt.Sprintf("halaman target %d ga ada nih (maks %d ya)", page, pages)}
	}
	prefix := menuPrefix(cc.Envelope.Prefix)
	body := renderBroadcastTargetPage(sess, page, prefix)
	return broadcastReplyInteractive(ctx, cc, deps, func() (*waE2E.Message, error) {
		rows, buttons := broadcastTargetPageActions(prefix, sess, page)
		return interactive.BuildListMessageWithActions(
			"Target Broadcast", body, "Pilih target", "",
			[]interactive.ListSection{{Title: "Target Broadcast", HighlightLabel: fmt.Sprintf("%d GRUP", len(rows)), Rows: rows}},
			buttons, nil)
	}, body)
}

// ── rendering (v1 broadcastInteractive.js bodies) ──────────────────────────

func (st *broadcastState) modePrompt(deps *Deps, prefixes ...string) string {
	prefix := "."
	if len(prefixes) > 0 {
		prefix = menuPrefix(prefixes[0])
	}
	lines := []string{
		"draft-nya udah siap ya",
		"pilih cara kirim:",
		"1. chat grup",
	}
	if _, ok := groupStatusSender(deps); ok {
		lines = append(lines, "2. SW grup")
	} else {
		lines = append(lines, "2. sw grup (belum bisa dipake)")
	}
	lines = append(lines, "pake "+uiCommand(prefix+"broadcast mode 1")+" atau "+uiCommand(prefix+"broadcast mode 2")+" ya")
	return uiCard("BROADCAST", lines...)
}

func renderBroadcastPreview(sess broadcastSession, prefixes ...string) string {
	prefix := "."
	if len(prefixes) > 0 {
		prefix = menuPrefix(prefixes[0])
	}
	lines := []string{
		uiFact("Mode", broadcastModeLabel(sess.mode)),
		uiFact("Dry-run", map[bool]string{true: "ya", false: "ga"}[sess.dryRun]),
		uiFact("Isi", broadcastDraftLabel(sess.draft)),
		uiFact("Footer", "Broadcast from "+broadcastOwnerLabel(sess)),
		fmt.Sprintf("Target (%d):", len(sess.targets)),
	}
	for i, target := range sess.targets {
		if i >= broadcastMaxDisplayed {
			lines = append(lines, fmt.Sprintf("... dan %d grup lainnya", len(sess.targets)-i))
			break
		}
		lines = append(lines, fmt.Sprintf("%d. %s", i+1, broadcastTargetLabel(target)))
	}
	return uiCard("cek broadcast", lines...) +
		"\n\nbalas " + uiCommand(prefix+"broadcast confirm y") + " buat kirim, atau " + uiCommand(prefix+"broadcast batal") + " buat batalin ya"
}

func renderBroadcastDryRun(sess broadcastSession) string {
	return uiCard("DRY-RUN BROADCAST", []string{
		"ga ada pesan yang dikirim.",
		uiFact("Mode", broadcastModeLabel(sess.mode)),
		uiFact("Target", fmt.Sprintf("%d", len(sess.targets))),
	}...)
}

func renderBroadcastRateLimit(used, remaining, requested int) string {
	return uiCard("batas broadcast", []string{
		"batas kirim per jamnya udah kepake nih",
		uiFact("kepake", fmt.Sprintf("%d/%d", used, broadcastRateCap)),
		uiFact("sisa", fmt.Sprintf("%d", remaining)),
		uiFact("diminta", fmt.Sprintf("%d", requested)),
		"coba lagi nanti ya (batas 1 jam)",
	}...)
}

func renderBroadcastReport(okCount, failCount, skipCount int, failures []string) string {
	lines := []string{
		uiFact("udah kekirim", fmt.Sprint(okCount)),
		uiFact("ga kekirim", fmt.Sprint(failCount)),
	}
	if skipCount > 0 {
		lines = append(lines, uiFact("kelewat", fmt.Sprint(skipCount)))
	}
	if len(failures) > 0 {
		lines = append(lines, "yang gagal:")
		lines = append(lines, failures...)
	}
	return uiCard("broadcast kelar", lines...)
}

func broadcastModeLabel(mode broadcastMode) string {
	if mode == broadcastModeSWGC {
		return "SW grup"
	}
	return "chat grup"
}

func broadcastTargetLabel(target broadcastTarget) string {
	if strings.TrimSpace(target.Subject) != "" {
		return target.Subject
	}
	return target.JID
}

func broadcastDraftLabel(draft broadcastDraft) string {
	if draft.kind == broadcastDraftText {
		return truncateBroadcastText(mention.Passive(draft.text, nil), 160)
	}
	label := draft.mediaKind
	if caption := truncateBroadcastText(mention.Passive(draft.caption, nil), 160); caption != "" {
		label += " + " + caption
	}
	return label
}

// broadcastOwnerLabel is the preview's owner fact: a safe name, never a token,
// so the preview itself cannot look like a native mention.
func broadcastOwnerLabel(sess broadcastSession) string {
	return mention.Label(sess.ownerJID, sess.ownerName)
}

// broadcastFailureLabel keeps the report truthful without echoing a transport
// body, URL or key into a group-visible message.
func broadcastFailureLabel(err error) string {
	switch {
	case err == nil:
		return "ga jelas"
	case errors.Is(err, context.Canceled):
		return "dibatalkan"
	case errors.Is(err, context.DeadlineExceeded):
		return "kelamaan"
	case errors.Is(err, ErrBroadcastRetryable):
		return "koneksi ga stabil"
	default:
		return "gagal kirim"
	}
}

// ── parsing helpers ────────────────────────────────────────────────────────

func splitBroadcastAction(raw string) (string, string) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", ""
	}
	if i := strings.IndexAny(text, " \t\r\n"); i >= 0 {
		return text[:i], strings.TrimSpace(text[i+1:])
	}
	return text, ""
}

var broadcastDryRunFlags = map[string]struct{}{
	"--dry-run": {},
	"--dryrun":  {},
	"dry-run":   {},
	"dryrun":    {},
}

// parseBroadcastDraftText removes v1's dry-run flags (parseBroadcastOptions)
// while preserving the remaining text byte-for-byte, including newlines: only
// the flag tokens and their separators are dropped, never the draft's line
// structure.
func parseBroadcastDraftText(raw string) (string, bool) {
	var b strings.Builder
	dryRun := false
	first := true
	for i := 0; i < len(raw); {
		start := i
		for i < len(raw) && isBroadcastSpace(raw[i]) {
			i++
		}
		sep := raw[start:i]
		if i >= len(raw) {
			break
		}
		j := i
		for j < len(raw) && !isBroadcastSpace(raw[j]) {
			j++
		}
		token := raw[i:j]
		i = j
		if _, ok := broadcastDryRunFlags[strings.ToLower(token)]; ok {
			dryRun = true
			continue
		}
		if !first {
			b.WriteString(sep)
		}
		b.WriteString(token)
		first = false
	}
	return strings.TrimSpace(b.String()), dryRun
}

func isBroadcastSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

// cleanBroadcastText is v1 createMediaBroadcastDraft's caption cleanup: BOM
// dropped, CRLF/CR normalized to LF, outer whitespace trimmed.
func cleanBroadcastText(value string) string {
	text := strings.TrimPrefix(value, "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.TrimSpace(text)
}

func truncateBroadcastText(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	count := 0
	for i := range value {
		if count == limit {
			return value[:i] + "..."
		}
		count++
	}
	return value
}

func broadcastOwnerKey(env ingest.Envelope) string {
	if key := credits.CanonicalUserJID(env.SenderJID); key != "" {
		return key
	}
	return strings.TrimSpace(env.SenderJID)
}

func broadcastReply(ctx context.Context, cc *dispatch.CommandContext, text string) error {
	if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text); err != nil {
		return fmt.Errorf("broadcast reply: %w", err)
	}
	return nil
}

// ── clock, wait and rate window ────────────────────────────────────────────

func (st *broadcastState) clock() time.Time {
	if st.now != nil {
		return st.now()
	}
	return time.Now()
}

func (st *broadcastState) wait(ctx context.Context, d time.Duration) error {
	if st.sleep != nil {
		return st.sleep(ctx, d)
	}
	return broadcastSleep(ctx, d)
}

// broadcastSleep is the production cancelable wait: one timer, no goroutine.
func broadcastSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (st *broadcastState) delay() time.Duration {
	span := int64(broadcastDelayMax-broadcastDelayMin) + 1
	jitter := int64(0)
	if st.jitter != nil {
		jitter = st.jitter(span)
	}
	if jitter < 0 {
		jitter = 0
	}
	if jitter >= span {
		jitter = span - 1
	}
	return broadcastDelayMin + time.Duration(jitter)
}

func (st *broadcastState) retryDelay(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	base := int64(broadcastRetryBase) << attempt
	jitter := int64(0)
	if st.jitter != nil {
		jitter = st.jitter(250)
	}
	if jitter < 0 {
		jitter = 0
	}
	return time.Duration(base + jitter)
}

// prune removes expired sessions and expired rate entries.
func (st *broadcastState) prune(now time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(now)
}

func (st *broadcastState) pruneLocked(now time.Time) {
	for key, sess := range st.sessions {
		if sess == nil || !sess.exp.After(now) {
			delete(st.sessions, key)
		}
	}
	cutoff := now.Add(-broadcastRateWindow)
	for id, at := range st.rate {
		if !at.After(cutoff) {
			delete(st.rate, id)
		}
	}
}

func (st *broadcastState) evictOldestLocked() {
	var oldestKey string
	var oldest time.Time
	for key, sess := range st.sessions {
		if oldestKey == "" || sess.exp.Before(oldest) {
			oldestKey, oldest = key, sess.exp
		}
	}
	if oldestKey != "" {
		delete(st.sessions, oldestKey)
	}
}

func (st *broadcastState) get(owner string, now time.Time) (broadcastSession, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	sess, ok := st.sessions[owner]
	if !ok || sess == nil {
		return broadcastSession{}, false
	}
	if !sess.exp.After(now) {
		delete(st.sessions, owner)
		return broadcastSession{}, false
	}
	return *sess, true
}

func (st *broadcastState) set(owner string, sess broadcastSession) error {
	now := st.clock()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(now)
	if _, exists := st.sessions[owner]; !exists && len(st.sessions) >= broadcastMaxSessions {
		st.evictOldestLocked()
		if len(st.sessions) >= broadcastMaxSessions {
			return &dispatch.UsageError{Message: broadcastBusyHint}
		}
	}
	sess.exp = now.Add(broadcastSessionTTL)
	st.sessions[owner] = &sess
	return nil
}

func (st *broadcastState) drop(owner string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.sessions, owner)
}

// close clears all instance state. Called only on the registration failure
// path; there are no goroutines or timers owned here to join.
func (st *broadcastState) close() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.sessions = make(map[string]*broadcastSession)
	st.rate = make(map[uint64]time.Time)
}

// usage reports the current hourly window.
func (st *broadcastState) usage(now time.Time) (int, int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(now)
	used := len(st.rate)
	return used, broadcastRateCap - used
}

// canTake reports whether n sends still fit in the window, without reserving.
func (st *broadcastState) canTake(now time.Time, n int) bool {
	if n <= 0 {
		return true
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(now)
	return len(st.rate)+n <= broadcastRateCap
}

// take reserves one send slot and returns its id, or false at the cap.
func (st *broadcastState) take(now time.Time) (uint64, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(now)
	if len(st.rate) >= broadcastRateCap {
		return 0, false
	}
	st.nextID++
	id := st.nextID
	st.rate[id] = now
	return id, true
}

// release returns an unused slot (the send did not ACK).
func (st *broadcastState) release(id uint64) {
	if id == 0 {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.rate, id)
}
