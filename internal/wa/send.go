// send.go — outbound sender (v1 connection/send.js subset for M1.6).
//
// Every send path funnels through SendProto, which applies the SendHook chain
// first — M6.2's applyEphemeralPolicy will hook every outbound path
// automatically by registering a single hook here.
package wa

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"log/slog"
	"mime"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/media/sticker"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/proctree"
	"go.mau.fi/whatsmeow"
	wabinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waCommon"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"golang.org/x/image/webp"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func nowMillis() int64 { return time.Now().UnixMilli() }

// SendHook rewrites (or replaces) an outgoing message before it is serialized
// and sent. Registered hooks run in order on every outbound path.
type SendHook func(to types.JID, msg *waE2E.Message) *waE2E.Message

// Sender sends messages over the underlying whatsmeow client.
type Sender struct {
	clientMu sync.RWMutex
	client   *whatsmeow.Client
	// upload is an offline test seam; production resolves the active client.
	upload uploadFunc
	// uploadReader is the offline test seam for streamed document uploads;
	// production calls client.UploadReader.
	uploadReader uploadReaderFunc
	// send is an offline test seam; production calls client.SendMessage.
	send sendFunc

	hookMu sync.RWMutex
	hooks  []SendHook

	// observerMu guards the single transport observer set by SetObserver; it
	// runs synchronously and never spawns a worker.
	observerMu sync.RWMutex
	observer   SendObserver

	logger *slog.Logger
	// ctx is the service lifecycle context (set at Boot). Background sends
	// (read receipts) derive from it so they are cancelled with the service.
	ctx context.Context
	// auxCh is the Service's tracked bounded lane; MarkRead submits there
	// instead of spawning a goroutine per event. Nil in a bare Sender (tests).
	auxCh chan func()
}

// setClient binds the whatsmeow client, the service context, and the tracked
// aux lane once Boot has created them. The Service owns exactly one Sender for
// its whole lifetime so hooks survive boot.
func (s *Sender) setClient(c *whatsmeow.Client, ctx context.Context, auxCh chan func()) {
	s.clientMu.Lock()
	s.client = c
	s.ctx = ctx
	s.auxCh = auxCh
	s.clientMu.Unlock()
}

// dispatchAux runs f on the Service's tracked aux lane, or inline when no lane
// is bound (bare test Sender).
func (s *Sender) dispatchAux(f func(context.Context)) {
	s.clientMu.RLock()
	auxCh, ctx := s.auxCh, s.ctx
	s.clientMu.RUnlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if auxCh == nil {
		f(ctx)
		return
	}
	select {
	case <-ctx.Done():
		return // service shutting down: drop, never block the caller
	default:
	}
	select {
	case auxCh <- func() { f(ctx) }:
	case <-ctx.Done():
	}
}

// activeClient is the nil-safe client read every send path uses.
func (s *Sender) activeClient() *whatsmeow.Client {
	s.clientMu.RLock()
	defer s.clientMu.RUnlock()
	return s.client
}

// AddHook registers a SendHook (order of registration is application order).
func (s *Sender) AddHook(h SendHook) {
	s.hookMu.Lock()
	defer s.hookMu.Unlock()
	s.hooks = append(s.hooks, h)
}

// SendResult is what a successful send returns (v1 toSendResult subset).
type SendResult struct {
	ID types.MessageID
}

// SendText sends a plain text message.
func (s *Sender) SendText(ctx context.Context, to types.JID, text string) (SendResult, error) {
	return s.SendProto(ctx, to, &waE2E.Message{Conversation: proto.String(text)}, nil)
}

// ReplyKey identifies the message being replied to.
type ReplyKey struct {
	RemoteJID   string
	ID          string
	Participant string // group sender JID for group replies
	// FromMe marks the referenced message as one WE sent. It targets the
	// reaction key (v1 cht.react carries the original key's fromMe); a reply's
	// ContextInfo does not carry it. Default false = a foreign message.
	FromMe bool
	// Quoted is the original quoted leaf the reply bubbles under (v1
	// contextInfo.quotedMessage). Nil keeps v1's empty quote bubble; a caller
	// that knows the real leaf (resolved from the inbound envelope) sets it so
	// the reply quotes the actual message, not a fabricated one.
	Quoted *waE2E.Message
}

// replyContextInfo builds the quote envelope (v1 messageBuilders.js
// buildContextInfo: stanzaId + participant + quotedMessage; WhatsApp renders
// an empty quote bubble when participant is missing). The embedded leaf is a
// sanitized copy: every ContextInfo/MessageContextInfo is removed so the quote
// cannot inherit the original's mention or status context. That inheritance is a
// local defect that may re-notify members or skew attribution on some clients;
// the exact on-device notification cause is unverified. The inbound proto is
// never mutated, and the outgoing mention list stays empty unless a caller sets
// it explicitly (SendMentions builds its own ContextInfo).
func replyContextInfo(reply ReplyKey) *waE2E.ContextInfo {
	participant := reply.Participant
	if participant == "" {
		participant = reply.RemoteJID // v1: quoted.key?.participant || quoted.key?.remoteJid
	}
	if c := mention.Canonical(participant); c != "" {
		participant = c
	}
	quoted := &waE2E.Message{Conversation: proto.String("")}
	if reply.Quoted != nil {
		// A quote that cannot be sanitized within the depth cap is dropped to
		// the empty placeholder rather than shipped with inherited context.
		if sanitized := quotedLeafWithoutContext(reply.Quoted); sanitized != nil {
			quoted = sanitized
		}
	}
	return &waE2E.ContextInfo{
		StanzaID:      proto.String(reply.ID),
		Participant:   proto.String(participant),
		QuotedMessage: quoted,
	}
}

// maxQuotedContextDepth bounds the quoted leaf's protobuf tree depth: every
// nested message node counts, and one wrapper frame is two nodes (Message ->
// FutureProofMessage -> Message). Real chains are 2-3 wrappers deep.
const maxQuotedContextDepth = 8

// contextInfoDesc and messageContextInfoDesc identify the two context carriers
// a quote must never inherit, by descriptor instead of a generated type table.
var (
	contextInfoDesc        = (&waE2E.ContextInfo{}).ProtoReflect().Descriptor()
	messageContextInfoDesc = (&waE2E.MessageContextInfo{}).ProtoReflect().Descriptor()
)

// quotedLeafWithoutContext returns a copy of leaf with every ContextInfo and
// MessageContextInfo removed, or nil when the tree is too deep to sanitize.
func quotedLeafWithoutContext(leaf *waE2E.Message) *waE2E.Message {
	out := proto.Clone(leaf).(*waE2E.Message)
	if !stripQuotedContext(out.ProtoReflect(), 0, nil) {
		return nil
	}
	return out
}

// quotedContextInfoCarrier is implemented by every waE2E leaf that owns a
// ContextInfo, so the sanitizer can read that leaf's mention list while it
// strips the field.
type quotedContextInfoCarrier interface {
	GetContextInfo() *waE2E.ContextInfo
}

// stripQuotedContext clears every ContextInfo/MessageContextInfo field in msg's
// tree by descriptor, so no generated leaf or wrapper type — present or future —
// carries the original's mention/status context into a quote. Unknown fields are
// dropped for the same reason: a future wrapper this build cannot inspect must
// not smuggle context through. A leaf's own mention list is read once, before
// the field is cleared, and passed down to its nested text only; siblings never
// inherit it. Text and captions are additionally made passive: a mention token
// becomes a neutral label, because a quote is not a mention permission and
// carries no verified name. It reports false past maxQuotedContextDepth, and the
// caller then drops the quote instead of shipping it unsanitized.
func stripQuotedContext(msg protoreflect.Message, depth int, inherited []string) bool {
	if depth > maxQuotedContextDepth {
		return false
	}
	msg.SetUnknown(nil)
	if carrier, ok := msg.Interface().(quotedContextInfoCarrier); ok {
		if jids := carrier.GetContextInfo().GetMentionedJID(); len(jids) > 0 {
			merged := make([]string, 0, len(inherited)+len(jids))
			merged = append(merged, inherited...)
			merged = append(merged, jids...)
			inherited = merged
		}
	}
	fields := msg.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if fd.Kind() == protoreflect.StringKind && !fd.IsList() && !fd.IsMap() && isQuotedPassiveField(fd.Name()) {
			if s := msg.Get(fd).String(); strings.ContainsRune(s, '@') {
				if p := mention.Passive(s, inherited); p != s {
					msg.Set(fd, protoreflect.ValueOfString(p))
				}
			}
			continue
		}
		if fd.Message() == nil {
			continue
		}
		if fd.Message() == contextInfoDesc || fd.Message() == messageContextInfoDesc {
			msg.Clear(fd)
			continue
		}
		switch {
		case fd.IsList():
			list := msg.Get(fd).List()
			for j := 0; j < list.Len(); j++ {
				if !stripQuotedContext(list.Get(j).Message(), depth+1, inherited) {
					return false
				}
			}
		case fd.IsMap():
			if msg.Has(fd) {
				return false // waE2E has no map fields; never send an uninspected one
			}
		case msg.Has(fd):
			if !stripQuotedContext(msg.Get(fd).Message(), depth+1, inherited) {
				return false
			}
		}
	}
	return true
}

// isQuotedPassiveField reports the free-text fields a passive quote may carry:
// plain/extended/interactive text, media captions, and the legacy
// buttons/template/list labels. "title" is deliberately absent: it also names
// documents, so rewriting it could change a file name.
func isQuotedPassiveField(name protoreflect.Name) bool {
	switch name {
	case "conversation", "text", "caption",
		"contentText", "footerText", "buttonText",
		"hydratedContentText", "hydratedFooterText", "hydratedTitleText",
		"displayText", "subtitle", "description":
		return true
	}
	return false
}

// QuoteContextInfo exposes the reply contextInfo builder to callers that merge
// a resolved quote with other context fields (e.g. mention lists). The shape
// stays owned here.
func QuoteContextInfo(reply ReplyKey) *waE2E.ContextInfo { return replyContextInfo(reply) }

// ReplyProto builds the extended-text reply proto for a resolved quote. Exposed
// so a caller that must funnel through a different send seam (the adapter's
// injectable sendProto) reuses the same quote shape instead of rebuilding it.
func ReplyProto(text string, reply ReplyKey) *waE2E.Message {
	return &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(text),
			ContextInfo: replyContextInfo(reply),
		},
	}
}

// SendChatState shows or clears the typing indicator in a chat (v1
// Exp.indicateChatState / presence.sendChatstate, gated on cfg.autotyping).
func (s *Sender) SendChatState(ctx context.Context, to types.JID, composing bool) error {
	state := types.ChatPresencePaused
	if composing {
		state = types.ChatPresenceComposing
	}
	client := s.activeClient()
	if client == nil {
		return whatsmeow.ErrNotConnected
	}
	return client.SendChatPresence(ctx, to, state, types.ChatPresenceMediaText)
}

// ReactionProto builds the reaction message for one target key. Exposed so a
// caller funnelling through the adapter's injectable sendProto reuses this key
// shape instead of rebuilding it.
func ReactionProto(emoji string, reply ReplyKey) *waE2E.Message {
	key := &waCommon.MessageKey{RemoteJID: proto.String(reply.RemoteJID), FromMe: proto.Bool(reply.FromMe), ID: proto.String(reply.ID)}
	if reply.Participant != "" {
		key.Participant = proto.String(reply.Participant)
	}
	return &waE2E.Message{
		ReactionMessage: &waE2E.ReactionMessage{
			Key:               key,
			Text:              proto.String(emoji),
			SenderTimestampMS: proto.Int64(nowMillis()),
		},
	}
}

// MediaKind selects the waE2E media message type.
type MediaKind string

const (
	MediaKindImage    MediaKind = "image"
	MediaKindVideo    MediaKind = "video"
	MediaKindSticker  MediaKind = "sticker"
	MediaKindAudio    MediaKind = "audio"
	MediaKindDocument MediaKind = "document"
)

// MediaSpec is one outbound media message.
type MediaSpec struct {
	Kind     MediaKind
	Data     []byte
	MimeType string
	Caption  string // image/video/document only
	FileName string // document only
	// JPEGThumbnail is the optional raw JPEG preview embedded in an image,
	// video or document bubble (v1 jpegThumbnail). Image/video may omit it and
	// let prepareMedia derive one from the payload; documents stay
	// caller-supplied. Sticker/audio reject it.
	JPEGThumbnail []byte
	// Quote, when set, bubbles the media under the quoted message (v1
	// buildMediaProto contextInfo). Nil sends an unquoted media message.
	Quote *ReplyKey
	// PTT marks an audio message as a push-to-talk voice note (v1
	// audioMessage.PTT). The caller is responsible for the OGG/Opus payload.
	PTT bool
	// Waveform is the optional 64-bar voice-note preview (v1 audioMessage
	// waveform). Serialized only on PTT; nil omits the field.
	Waveform []byte
	// GifPlayback marks an MP4 video as WhatsApp's GIF-playback clip (v1
	// videoMessage.gifPlayback). Only meaningful for a real MP4 payload.
	GifPlayback bool
	// Sound attaches independently uploaded Opus to an animated sticker (field 26).
	Sound *SoundStickerAudio
	// animated/width/height are resolved from the WebP payload before upload, so
	// the sticker proto always declares its real animation state and canvas.
	animated      bool
	width, height uint32
}

// SoundStickerAudio carries the real encoded clip duration in milliseconds;
// AudioMessage.seconds is integral, so its wire value rounds up once here.
type SoundStickerAudio struct {
	Data       []byte
	DurationMS uint32
	Waveform   []byte
}

// mediaAppInfo maps a MediaSpec kind onto the whatsmeow upload MediaType.
func mediaAppInfo(kind MediaKind) (whatsmeow.MediaType, error) {
	switch kind {
	case MediaKindImage, MediaKindSticker:
		return whatsmeow.MediaImage, nil
	case MediaKindVideo:
		return whatsmeow.MediaVideo, nil
	case MediaKindAudio:
		return whatsmeow.MediaAudio, nil
	case MediaKindDocument:
		return whatsmeow.MediaDocument, nil
	default:
		return "", fmt.Errorf("wa: unknown media kind %q", kind)
	}
}

// uploadFunc is the upload seam of *whatsmeow.Client.Upload; injected so the
// prepare+build contract is unit-testable entirely offline.
type uploadFunc func(ctx context.Context, plaintext []byte, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error)

// sendFunc is the send seam of *whatsmeow.Client.SendMessage. Hooks and the
// marshal check still run before it, so protocol tests see the exact proto.
type sendFunc func(ctx context.Context, to types.JID, msg *waE2E.Message, extra *whatsmeow.SendRequestExtra) (SendResult, error)

// Outbound payload guards. An empty or mislabeled payload would be uploaded,
// marked as sent and charge credits while the device shows nothing usable.
const (
	maxImageDimension = 8192
	maxImagePixels    = media.MaxInlineImagePixels
	oggOpusScanBytes  = 4096
	// maxThumbnailBytes bounds the raw JPEG preview an image/video/document
	// message may carry, so a caller (or generator) cannot embed an
	// arbitrarily large blob.
	maxThumbnailBytes = media.MaxThumbnailBytes
	// Outbound caps follow the approved download-to-chat policy: a buffered
	// document may reach maxDocumentBytes, and an inline image/audio/video
	// follows the shared media caps. This shared validation is the last gate
	// before an upload, so every send path stays bounded even when a caller
	// forgets.
	maxInlineVideoBytes      = int64(media.MaxInlineVideoBytes)
	maxInlineImageAudioBytes = int64(media.MaxInlineImageAudioBytes)
	// maxDocumentBytes is the buffered document ceiling; a larger payload must
	// use PrepareDocumentReader, which streams it.
	maxDocumentBytes = int64(media.MaxDownloadBytes)
	// streamUploadThresholdBytes is where the buffered prepare path stops
	// handing []byte to client.Upload (which copies the whole payload) and
	// switches to client.UploadReader over the same bytes.
	streamUploadThresholdBytes = int64(media.StreamThresholdBytes)
	// maxSoundStickerAudioBytes bounds the Opus clip a sound sticker carries.
	// It matches the pack store's capture cap, so a send that could never be
	// captured into a pack is rejected here, not after it went out.
	maxSoundStickerAudioBytes = int64(media.MaxPackSoundBytes)
	maxSoundStickerMS         = media.MaxStickerSeconds * 1000
)

// NormalizeOversizeMedia routes an inline image/audio/video payload past its
// inline cap to a document bubble, up to the buffered document cap. Sticker
// keeps its inline-only contract and a document is already a document. The
// bytes, MIME, name, caption and quote carry over; nothing is retried or
// re-encoded, and the error is a typed media.TooLarge naming the real size and
// limit. Exported so a caller that decides the bubble kind (the adapter's send
// plan) applies the same rule as the transport.
func NormalizeOversizeMedia(spec MediaSpec) (MediaSpec, error) {
	return routeOversizeMedia(spec, int64(len(spec.Data)))
}

func routeOversizeMedia(spec MediaSpec, size int64) (MediaSpec, error) {
	limit := maxInlineImageAudioBytes
	switch spec.Kind {
	case MediaKindImage, MediaKindAudio:
	case MediaKindVideo:
		limit = maxInlineVideoBytes
	default:
		return spec, nil
	}
	if size <= limit {
		return spec, nil
	}
	if size > maxDocumentBytes {
		return spec, media.TooLarge(uint64(size), maxDocumentBytes)
	}
	doc := MediaSpec{
		Kind: MediaKindDocument, Data: spec.Data, Caption: spec.Caption,
		FileName: spec.FileName, JPEGThumbnail: spec.JPEGThumbnail, Quote: spec.Quote,
	}
	mimeType, err := documentFallbackMime(spec)
	if err != nil {
		return spec, err
	}
	doc.MimeType = mimeType
	if strings.TrimSpace(doc.FileName) == "" {
		doc.FileName = string(spec.Kind) + documentExtension(mimeType)
	}
	return doc, nil
}

// documentFallbackMime keeps the MIME truthful for a payload that becomes a
// document: the declared type is still checked against the bytes, and a voice
// note must still be real Ogg Opus instead of being relabelled by the fallback.
func documentFallbackMime(spec MediaSpec) (string, error) {
	var (
		mimeType string
		err      error
	)
	switch spec.Kind {
	case MediaKindImage, MediaKindVideo:
		mimeType, err = mediaMime(spec.Kind, spec.Data, spec.MimeType)
	case MediaKindAudio:
		mimeType, err = audioMime(spec.Data, spec.MimeType, spec.PTT)
	}
	if err != nil {
		return "", err
	}
	if base, _, err := mime.ParseMediaType(mimeType); err == nil {
		mimeType = base
	}
	return mimeType, nil
}

// documentExtension picks the file extension from the resolved MIME so the
// synthesized document name matches its content.
func documentExtension(mimeType string) string {
	switch mimeType {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "video/mp4":
		return ".mp4"
	case "video/webm":
		return ".webm"
	case "audio/ogg":
		return ".ogg"
	case "audio/mpeg":
		return ".mp3"
	case "audio/mp4":
		return ".m4a"
	case "audio/wave":
		return ".wav"
	}
	if exts, err := mime.ExtensionsByType(mimeType); err == nil && len(exts) > 0 {
		return exts[0]
	}
	return ".bin"
}

// validateMedia resolves the MIME type from the actual bytes before upload.
// Sticker/document keep their explicit semantics (their callers already build
// the payload and name), image/video/audio must agree with their bytes.
func validateMedia(spec MediaSpec) (MediaSpec, error) {
	if len(spec.Data) == 0 {
		return spec, fmt.Errorf("wa: empty %s payload", spec.Kind)
	}
	if spec.Sound != nil && spec.Kind != MediaKindSticker {
		return spec, fmt.Errorf("wa: sound audio requires sticker kind")
	}
	if err := validateJPEGThumbnail(spec.Kind, spec.JPEGThumbnail); err != nil {
		return spec, err
	}
	switch spec.Kind {
	case MediaKindImage, MediaKindVideo:
		limit := maxInlineImageAudioBytes
		if spec.Kind == MediaKindVideo {
			limit = maxInlineVideoBytes
		}
		if int64(len(spec.Data)) > limit {
			return spec, fmt.Errorf("wa: %s payload %d bytes exceeds %d: %w", spec.Kind, len(spec.Data), limit, media.TooLarge(uint64(len(spec.Data)), limit))
		}
		mimeType, err := mediaMime(spec.Kind, spec.Data, spec.MimeType)
		if err != nil {
			return spec, err
		}
		spec.MimeType = mimeType
		if spec.Kind == MediaKindImage {
			cfg, _, err := image.DecodeConfig(bytes.NewReader(spec.Data))
			if err != nil {
				return spec, fmt.Errorf("wa: image payload: %w", err)
			}
			if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxImageDimension || cfg.Height > maxImageDimension {
				return spec, fmt.Errorf("wa: image dimensions %dx%d exceed %d", cfg.Width, cfg.Height, maxImageDimension)
			}
			if int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
				return spec, fmt.Errorf("wa: image dimensions %dx%d exceed %d pixels", cfg.Width, cfg.Height, maxImagePixels)
			}
			spec.width, spec.height = uint32(cfg.Width), uint32(cfg.Height)
		}
	case MediaKindSticker:
		mimeType, err := mediaMime(MediaKindImage, spec.Data, spec.MimeType)
		if err != nil || mimeType != "image/webp" {
			return spec, fmt.Errorf("wa: sticker requires WebP bytes")
		}
		cfg, err := webp.DecodeConfig(bytes.NewReader(spec.Data))
		if err != nil {
			return spec, fmt.Errorf("wa: sticker canvas is unreadable: %w", err)
		}
		if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > sticker.MaxSide || cfg.Height > sticker.MaxSide {
			return spec, fmt.Errorf("wa: sticker canvas %dx%d is outside the 1..%d px limit", cfg.Width, cfg.Height, sticker.MaxSide)
		}
		spec.MimeType = mimeType
		spec.width, spec.height = uint32(cfg.Width), uint32(cfg.Height)
		spec.animated = webpIsAnimated(spec.Data)
		limit := ffmpeg.MaxStaticStickerBytes
		if spec.animated {
			limit = ffmpeg.MaxStickerBytes
		}
		if len(spec.Data) > limit {
			return spec, fmt.Errorf("wa: sticker %d bytes exceeds %d: %w", len(spec.Data), limit, media.TooLarge(uint64(len(spec.Data)), int64(limit)))
		}
		if spec.Sound != nil {
			spec.animated = true
			if spec.Sound.DurationMS == 0 || spec.Sound.DurationMS > maxSoundStickerMS {
				return spec, fmt.Errorf("wa: sound sticker duration %d ms is outside 1..%d ms", spec.Sound.DurationMS, maxSoundStickerMS)
			}
			if len(spec.Sound.Waveform) != 64 {
				return spec, fmt.Errorf("wa: sound sticker waveform is %d bars, need 64", len(spec.Sound.Waveform))
			}
			if int64(len(spec.Sound.Data)) > maxSoundStickerAudioBytes {
				return spec, fmt.Errorf("wa: sound sticker audio %d bytes exceeds %d: %w", len(spec.Sound.Data), maxSoundStickerAudioBytes,
					media.TooLarge(uint64(len(spec.Sound.Data)), maxSoundStickerAudioBytes))
			}
			if _, err := audioMime(spec.Sound.Data, "audio/ogg; codecs=opus", true); err != nil {
				return spec, err
			}
			if err := validateSoundWebP(spec.Data); err != nil {
				return spec, err
			}
		} else if spec.animated {
			// An ordinary animated sticker gets the same ANMF walk a sound
			// sticker gets, so its duration is bounded before the upload too.
			if err := validateAnimatedSticker(spec.Data); err != nil {
				return spec, err
			}
		}
	case MediaKindAudio:
		mimeType, err := ValidateInlineAudio(spec.Data, spec.PTT)
		if err != nil {
			return spec, err
		}
		// A declared MIME must still agree with the bytes; an empty declaration
		// reuses the preflight result instead of sniffing twice.
		if spec.MimeType != "" {
			if mimeType, err = audioMime(spec.Data, spec.MimeType, spec.PTT); err != nil {
				return spec, err
			}
		}
		spec.MimeType = mimeType
		if len(spec.Waveform) > 0 && (!spec.PTT || len(spec.Waveform) != waveformBars) {
			return spec, fmt.Errorf("wa: voice note waveform must be %d bars", waveformBars)
		}
	case MediaKindDocument:
		if strings.TrimSpace(spec.FileName) == "" {
			return spec, fmt.Errorf("wa: document requires a file name")
		}
		if int64(len(spec.Data)) > maxDocumentBytes {
			return spec, fmt.Errorf("wa: document payload %d bytes exceeds %d: %w", len(spec.Data), maxDocumentBytes, media.TooLarge(uint64(len(spec.Data)), maxDocumentBytes))
		}
	}
	return spec, nil
}

// validateJPEGThumbnail decodes a bounded image/video/document preview so a
// truncated or malformed image cannot be embedded. Dimensions reuse the image
// limits; the config decode bounds them cheaply, then the full decode rejects
// data truncated after a valid header. A nil thumbnail is a no-op, and
// sticker/audio stay thumbnail-free.
func validateJPEGThumbnail(kind MediaKind, thumb []byte) error {
	if len(thumb) == 0 {
		return nil
	}
	switch kind {
	case MediaKindImage, MediaKindVideo, MediaKindDocument:
	default:
		return fmt.Errorf("wa: %s cannot carry a jpeg thumbnail", kind)
	}
	if len(thumb) > maxThumbnailBytes {
		return fmt.Errorf("wa: %s thumbnail %d bytes exceeds %d: %w", kind, len(thumb), maxThumbnailBytes, media.TooLarge(uint64(len(thumb)), int64(maxThumbnailBytes)))
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(thumb))
	if err != nil || format != "jpeg" {
		return fmt.Errorf("wa: %s thumbnail is not a JPEG", kind)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxImageDimension || cfg.Height > maxImageDimension ||
		int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return fmt.Errorf("wa: %s thumbnail dimensions %dx%d exceed %d", kind, cfg.Width, cfg.Height, maxImageDimension)
	}
	if _, _, err := image.Decode(bytes.NewReader(thumb)); err != nil {
		return fmt.Errorf("wa: %s thumbnail is malformed: %w", kind, err)
	}
	return nil
}

// webpIsAnimated reports whether a WebP container declares or carries
// animation. The chunk walk mirrors validateSoundWebP without requiring the
// animation to be complete: ordinary stickers only need the proto flag. The
// RIFF size field is ignored, as it always was on this send-path probe.
func webpIsAnimated(data []byte) bool {
	if _, ok := mediaimage.WebPDeclaredEnd(data); !ok {
		return false
	}
	animated := false
	mediaimage.WebPChunks(data, len(data), func(c mediaimage.WebPChunk) bool {
		switch c.FourCC {
		case "ANIM", "ANMF":
			animated = true
		case "VP8X":
			animated = len(c.Data) >= 1 && c.Data[0]&0x02 != 0
		}
		return !animated
	})
	return animated
}

// webpAnimation validates one strict animation container and returns its total
// ANMF duration in milliseconds: the RIFF end must match the buffer, every
// chunk must fit, ANIM must be exactly 6 bytes and every ANMF at least 24, with
// at least one frame. This is the single ANMF walk every animated sticker uses.
func webpAnimation(data []byte) (uint64, error) {
	end, ok := mediaimage.WebPDeclaredEnd(data)
	if !ok || end != len(data) {
		return 0, fmt.Errorf("truncated WebP animation container")
	}
	animated, frames, short := false, 0, false
	duration := uint64(0)
	complete := mediaimage.WebPChunks(data, end, func(c mediaimage.WebPChunk) bool {
		switch c.FourCC {
		case "ANIM":
			animated = len(c.Data) == 6
		case "ANMF":
			if len(c.Data) < 24 {
				short = true
				return false
			}
			duration += uint64(c.Data[12]) | uint64(c.Data[13])<<8 | uint64(c.Data[14])<<16
			frames++
		}
		return true
	})
	if short {
		return 0, fmt.Errorf("empty WebP animation frame")
	}
	if !complete {
		return 0, fmt.Errorf("truncated WebP animation chunk payload")
	}
	if !animated || frames == 0 {
		return 0, fmt.Errorf("no ANIM or ANMF animation chunk")
	}
	return duration, nil
}

// validateSoundWebP keeps the strict sound-sticker contract: a complete
// Ogg-attached animation of 1..maxSoundStickerMS.
func validateSoundWebP(data []byte) error {
	duration, err := webpAnimation(data)
	if err != nil {
		return fmt.Errorf("wa: sound sticker: %w", err)
	}
	if duration == 0 || duration > maxSoundStickerMS {
		return fmt.Errorf("wa: sound sticker requires animation of 1..%d ms, got %d ms", maxSoundStickerMS, duration)
	}
	return nil
}

// validateAnimatedSticker applies the same ANMF walk and duration bound to an
// ordinary animated sticker, so a 10 s cap holds before every upload, not just
// for sound stickers.
func validateAnimatedSticker(data []byte) error {
	duration, err := webpAnimation(data)
	if err != nil {
		return fmt.Errorf("wa: sticker animation: %w", err)
	}
	if duration == 0 || duration > maxSoundStickerMS {
		return fmt.Errorf("wa: sticker animation duration %d ms is outside 1..%d ms", duration, maxSoundStickerMS)
	}
	return nil
}

// mediaMime keeps a declared type only when it agrees with the sniffed bytes.
func mediaMime(kind MediaKind, data []byte, declared string) (string, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("wa: empty %s payload", kind)
	}
	declaredType := ""
	if declared != "" {
		mt, _, err := mime.ParseMediaType(declared)
		if err != nil {
			return "", fmt.Errorf("wa: invalid %s mime %q: %w", kind, declared, err)
		}
		declaredType = mt
		if declaredType == "image/jpg" {
			declaredType = "image/jpeg"
		}
	}
	prefix := string(kind) + "/"
	if declaredType != "" && !strings.HasPrefix(declaredType, prefix) {
		return "", fmt.Errorf("wa: %s mime %q does not match kind", kind, declared)
	}
	sniffed := http.DetectContentType(data[:min(len(data), 512)])
	if sniffed == "application/octet-stream" {
		sniffed = ""
	}
	if sniffed == "" {
		return "", fmt.Errorf("wa: %s payload has no recognized media signature", kind)
	}
	if declaredType != "" && sniffed != "" && declaredType != sniffed {
		return "", fmt.Errorf("wa: %s mime %q does not match payload %q", kind, declaredType, sniffed)
	}
	if declaredType != "" {
		return declaredType, nil
	}
	if !strings.HasPrefix(sniffed, prefix) {
		return "", fmt.Errorf("wa: %s payload has no valid mime type (sniffed %q)", kind, sniffed)
	}
	return sniffed, nil
}

// ValidateInlineAudio is the exported preflight commands use to decide whether
// audio bytes may be sent inline or must fall back to a document BEFORE any
// upload. It returns the resolved MIME (audio/ogg; codecs=opus for PTT) and
// rejects empty, over the shared inline cap, non-audio and non-Opus voice
// payloads through the same audioMime parser the send path uses.
func ValidateInlineAudio(data []byte, ptt bool) (string, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("wa: empty audio payload")
	}
	if int64(len(data)) > maxInlineImageAudioBytes {
		return "", fmt.Errorf("wa: audio payload %d bytes exceeds %d: %w", len(data), maxInlineImageAudioBytes, media.TooLarge(uint64(len(data)), maxInlineImageAudioBytes))
	}
	return audioMime(data, "", ptt)
}

// audioMime requires PTT payloads to really be Ogg Opus, not relabelled audio.
func audioMime(data []byte, declared string, ptt bool) (string, error) {
	declaredType := ""
	if declared != "" {
		mt, _, err := mime.ParseMediaType(declared)
		if err != nil {
			return "", fmt.Errorf("wa: invalid audio mime %q: %w", declared, err)
		}
		declaredType = normalizeAudioMime(mt)
		if !strings.HasPrefix(declaredType, "audio/") {
			return "", fmt.Errorf("wa: audio mime %q does not match kind", declared)
		}
	}
	sniffed := sniffAudioType(data)
	if !strings.HasPrefix(sniffed, "audio/") {
		if sniffed == "" {
			return "", fmt.Errorf("wa: audio payload has no valid mime type")
		}
		return "", fmt.Errorf("wa: audio payload is %q, not audio", sniffed)
	}
	if declaredType != "" && declaredType != sniffed {
		return "", fmt.Errorf("wa: audio mime %q does not match payload %q", declared, sniffed)
	}
	if ptt {
		if !isOggOpus(data) {
			return "", fmt.Errorf("wa: voice note payload is not Ogg Opus")
		}
		return "audio/ogg; codecs=opus", nil
	}
	if declared != "" {
		return declared, nil
	}
	return sniffed, nil
}

func sniffAudioType(data []byte) string {
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		switch string(data[8:12]) {
		case "M4A ", "M4B ", "M4P ", "F4A ":
			return "audio/mp4"
		default:
			// HLS remuxes often carry a generic isom/mp42 brand even when
			// the file has only an audio track. The track handlers decide;
			// an unparseable file stays video/mp4 (conservative).
			video, audio := mp4TrackKinds(data)
			if !video && audio {
				return "audio/mp4"
			}
			return "video/mp4"
		}
	}
	switch m := http.DetectContentType(data[:min(len(data), 512)]); m {
	case "application/ogg":
		return "audio/ogg"
	case "audio/mpeg", "audio/wave", "audio/aiff", "audio/midi", "video/mp4", "video/webm":
		return m
	}
	if isMPEGAudioFrame(data) {
		return "audio/mpeg"
	}
	return ""
}

// mp4TrackKinds walks the ISO-BMFF container boxes and reports the track
// handlers present. Only moov/trak/mdia are descended, so a bounded read
// cannot be tricked into scanning media payloads.
func mp4TrackKinds(data []byte) (video, audio bool) {
	return walkMP4Boxes(data, 0, len(data), 0)
}

func walkMP4Boxes(data []byte, start, end, depth int) (video, audio bool) {
	if depth > 4 {
		return false, false
	}
	for off := start; off+8 <= end; {
		size := int(binary.BigEndian.Uint32(data[off : off+4]))
		typ := string(data[off+4 : off+8])
		header := 8
		if size == 1 {
			if off+16 > end {
				return video, audio
			}
			large := binary.BigEndian.Uint64(data[off+8 : off+16])
			if large > uint64(end-off) {
				return video, audio
			}
			size = int(large)
			header = 16
		}
		if size == 0 {
			size = end - off
		}
		if size < header || off+size > end {
			return video, audio
		}
		payload := off + header
		switch typ {
		case "moov", "trak", "mdia":
			v, a := walkMP4Boxes(data, payload, off+size, depth+1)
			video = video || v
			audio = audio || a
		case "hdlr":
			// version/flags (4) + pre_defined (4) + handler_type (4).
			if payload+12 <= off+size {
				switch string(data[payload+8 : payload+12]) {
				case "vide":
					video = true
				case "soun":
					audio = true
				}
			}
		}
		off += size
	}
	return video, audio
}

func normalizeAudioMime(s string) string {
	switch s {
	case "application/ogg":
		return "audio/ogg"
	case "audio/wav", "audio/x-wav":
		return "audio/wave"
	case "audio/mp3", "audio/x-mp3":
		return "audio/mpeg"
	case "audio/m4a", "audio/x-m4a":
		return "audio/mp4"
	default:
		return s
	}
}

func isOggOpus(data []byte) bool {
	if !bytes.HasPrefix(data, []byte("OggS\x00")) {
		return false
	}
	return bytes.Contains(data[:min(len(data), oggOpusScanBytes)], []byte("OpusHead"))
}

const (
	waveformBars = 64
	// maxWaveformPCM bounds one decoded 16 kHz mono s16 buffer (~4 minutes).
	maxWaveformPCM = 8 << 20
)

// WaveformFromOpus returns v1's 64-bar preview for an Ogg/Opus voice note.
// Best effort: any decode failure yields nil so the send still proceeds.
func WaveformFromOpus(ctx context.Context, data []byte) []byte {
	if !isOggOpus(data) {
		return nil
	}
	pcm, err := decodeOpusPCM(ctx, data)
	if err != nil {
		return nil
	}
	return waveformBarsFromPCM(pcm)
}

func decodeOpusPCM(ctx context.Context, data []byte) ([]byte, error) {
	r := ffmpeg.NewRunner()
	ctx, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.Bin, "-hide_banner", "-nostdin", "-loglevel", "error",
		"-protocol_whitelist", "file,pipe", "-format_whitelist", "ogg",
		"-i", "pipe:0", "-map", "0:a:0", "-vn", "-ac", "1", "-ar", "16000", "-f", "s16le", "pipe:1")
	proctree.Configure(cmd, proctree.DefaultGrace)
	cmd.Stdin = bytes.NewReader(data)
	out := &cappedBuffer{max: maxWaveformPCM}
	var stderr bytes.Buffer
	cmd.Stdout = out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("wa: waveform ffmpeg: %w", ctxErr)
		}
		return nil, fmt.Errorf("wa: waveform ffmpeg: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if out.overflow {
		return nil, fmt.Errorf("wa: waveform pcm exceeds %d bytes", maxWaveformPCM)
	}
	return out.buf.Bytes(), nil
}

type cappedBuffer struct {
	buf      bytes.Buffer
	max      int
	overflow bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	room := c.max - c.buf.Len()
	if len(p) > room {
		c.overflow = true
		if room > 0 {
			c.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return c.buf.Write(p)
}

// shortcut: duplicates commands.soundWaveform until that package is in scope.
func waveformBarsFromPCM(pcm []byte) []byte {
	bars := make([]byte, waveformBars)
	samples, block := len(pcm)/2, (len(pcm)/2+waveformBars-1)/waveformBars
	var levels [waveformBars]float64
	peak := 0.001
	for bar := range bars {
		start, end := bar*block, min((bar+1)*block, samples)
		for i := start; i < end; i++ {
			v := int32(int16(binary.LittleEndian.Uint16(pcm[2*i:])))
			if v < 0 {
				v = -v
			}
			levels[bar] += float64(v) / 32768
		}
		if end > start {
			levels[bar] /= float64(end - start)
		}
		peak = max(peak, levels[bar])
	}
	for i := range bars {
		bars[i] = byte(levels[i] / peak * 100)
	}
	return bars
}

func isMPEGAudioFrame(data []byte) bool {
	if len(data) < 4 {
		return false
	}
	h := uint32(data[0])<<24 | uint32(data[1])<<16 | uint32(data[2])<<8 | uint32(data[3])
	if h&0xFFE00000 != 0xFFE00000 {
		return false
	}
	layer := (h >> 17) & 3
	bitrate := (h >> 12) & 0xF
	sampleRate := (h >> 10) & 3
	return layer != 0 && bitrate != 0 && bitrate != 0xF && sampleRate != 3
}

// prepareMedia validates spec, derives a missing image/video preview, then
// uploads spec.Data and projects the response onto the typed waE2E leaf. No
// client, connection check or send - so a test can drive the exact field
// contract through the injected upload seam.
func prepareMedia(ctx context.Context, spec MediaSpec, upload uploadFunc) (*waE2E.Message, error) {
	spec, err := NormalizeOversizeMedia(spec)
	if err != nil {
		return nil, err
	}
	spec, err = validateMedia(spec)
	if err != nil {
		return nil, err
	}
	if spec, err = ensureThumbnail(ctx, spec); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("wa: prepare %s: %w", spec.Kind, err)
	}
	appInfo, err := mediaAppInfo(spec.Kind)
	if err != nil {
		return nil, err
	}
	resp, err := upload(ctx, spec.Data, appInfo)
	if err != nil {
		return nil, fmt.Errorf("wa: upload %s: %w", spec.Kind, err)
	}
	msg := buildMediaMessage(spec, resp)
	if spec.Sound != nil {
		audio, err := prepareMedia(ctx, MediaSpec{Kind: MediaKindAudio, Data: spec.Sound.Data, MimeType: "audio/ogg; codecs=opus", PTT: true}, upload)
		if err != nil {
			return nil, err
		}
		am := audio.GetAudioMessage()
		am.Seconds = proto.Uint32((spec.Sound.DurationMS + 999) / 1000)
		am.Waveform = spec.Sound.Waveform
		sm := msg.GetStickerMessage()
		sm.Audio = &waE2E.StickerMessage_AudioMessage{AudioMessage: am}
	}
	return msg, nil
}

// PrepareMedia resolves the live client and prepares the typed media message
// (upload + build) WITHOUT sending it. An image/audio/video payload over its
// inline cap is prepared as a document bubble (see NormalizeOversizeMedia).
// Callers that must wrap the leaf before a send - e.g. the group-status V2
// envelope - share this instead of duplicating the upload/build step, and must
// reject media their envelope cannot carry before calling. Returns
// whatsmeow.ErrNotConnected (a provably pre-send failure) when no client is
// bound.
func (s *Sender) PrepareMedia(ctx context.Context, spec MediaSpec) (*waE2E.Message, error) {
	msg, err := s.prepareMedia(ctx, spec)
	if err != nil {
		// Observe pre-send failures only: a successful prepare is followed by
		// exactly one SendProto send observation, so success is never doubled.
		s.observeSend(SendObservation{
			Context: ctx,
			To:      sendDestination(ctx),
			Phase:   SendPhasePrepare,
			Err:     err,
			Media:   mediaMeta(spec),
		})
	}
	return msg, err
}

func (s *Sender) prepareMedia(ctx context.Context, spec MediaSpec) (*waE2E.Message, error) {
	upload := s.upload
	if upload == nil {
		client := s.activeClient()
		if client == nil {
			return nil, whatsmeow.ErrNotConnected
		}
		upload = func(ctx context.Context, data []byte, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
			if int64(len(data)) <= streamUploadThresholdBytes {
				return client.Upload(ctx, data, appInfo)
			}
			// A large buffered payload streams through whatsmeow's temp file
			// instead of the extra whole-buffer copy client.Upload makes.
			return client.UploadReader(ctx, bytes.NewReader(data), nil, appInfo)
		}
	}
	return prepareMedia(ctx, spec, func(ctx context.Context, data []byte, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
		ctx, cancel := context.WithTimeout(ctx, uploadTimeout(int64(len(data))))
		defer cancel()
		return upload(ctx, data, appInfo)
	})
}

// uploadTimeout bounds one media upload: whatsmeow's media client has no
// deadline, so a silent server would hold the worker until restart. One minute
// plus the time the bytes need at 512 KiB/s; a healthy upload never gets near.
func uploadTimeout(size int64) time.Duration {
	return time.Minute + time.Duration(size/(512<<10))*time.Second
}

// SendMedia uploads the media to WhatsApp servers and sends the typed message.
// An image/audio/video payload over its inline cap goes out as a document, up
// to the buffered document cap; a failure is returned, never retried.
func (s *Sender) SendMedia(ctx context.Context, to types.JID, spec MediaSpec) (SendResult, error) {
	// Tag the destination so a prepare failure still reports the real chat; the
	// send itself reports To directly.
	msg, err := s.PrepareMedia(withSendDestination(ctx, to), spec)
	if err != nil {
		return SendResult{}, err
	}
	return s.SendProto(ctx, to, msg, nil)
}

// buildMediaMessage projects one uploaded media spec onto the typed waE2E leaf:
// the upload's URL/keys, the caller's MIME/caption/file name, and the optional
// quote, PTT and gif-playback flags (v1 buildMediaProto). Pure — no network — so
// the field contract is unit-testable in isolation.
func buildMediaMessage(spec MediaSpec, resp whatsmeow.UploadResponse) *waE2E.Message {
	length := resp.FileLength
	var quote *waE2E.ContextInfo
	if spec.Quote != nil {
		quote = replyContextInfo(*spec.Quote)
	}
	switch spec.Kind {
	case MediaKindImage:
		return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			URL:           proto.String(resp.URL),
			DirectPath:    proto.String(resp.DirectPath),
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    proto.Uint64(length),
			Mimetype:      proto.String(spec.MimeType),
			Caption:       proto.String(spec.Caption),
			Width:         proto.Uint32(spec.width),
			Height:        proto.Uint32(spec.height),
			JPEGThumbnail: spec.JPEGThumbnail,
			ContextInfo:   quote,
		}}
	case MediaKindVideo:
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			URL:              proto.String(resp.URL),
			DirectPath:       proto.String(resp.DirectPath),
			MediaKey:         resp.MediaKey,
			FileEncSHA256:    resp.FileEncSHA256,
			FileSHA256:       resp.FileSHA256,
			FileLength:       proto.Uint64(length),
			StreamingSidecar: resp.StreamingSidecar,
			Mimetype:         proto.String(spec.MimeType),
			Caption:          proto.String(spec.Caption),
			GifPlayback:      proto.Bool(spec.GifPlayback),
			JPEGThumbnail:    spec.JPEGThumbnail,
			ContextInfo:      quote,
		}}
	case MediaKindSticker:
		sm := &waE2E.StickerMessage{
			URL:           proto.String(resp.URL),
			DirectPath:    proto.String(resp.DirectPath),
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    proto.Uint64(length),
			Mimetype:      proto.String(spec.MimeType),
			ContextInfo:   quote,
		}
		if spec.width > 0 && spec.height > 0 {
			sm.Width = proto.Uint32(spec.width)
			sm.Height = proto.Uint32(spec.height)
		}
		if spec.animated {
			sm.IsAnimated = proto.Bool(true)
		}
		return &waE2E.Message{StickerMessage: sm}
	case MediaKindAudio:
		am := &waE2E.AudioMessage{
			URL:           proto.String(resp.URL),
			DirectPath:    proto.String(resp.DirectPath),
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    proto.Uint64(length),
			Mimetype:      proto.String(spec.MimeType),
			PTT:           proto.Bool(spec.PTT),
			ContextInfo:   quote,
		}
		if spec.PTT {
			am.Waveform = spec.Waveform
		}
		return &waE2E.Message{AudioMessage: am}
	case MediaKindDocument:
		return &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
			URL:           proto.String(resp.URL),
			DirectPath:    proto.String(resp.DirectPath),
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    proto.Uint64(length),
			Mimetype:      proto.String(spec.MimeType),
			Title:         proto.String(spec.FileName),
			FileName:      proto.String(spec.FileName),
			Caption:       proto.String(spec.Caption),
			JPEGThumbnail: spec.JPEGThumbnail,
			ContextInfo:   quote,
		}}
	}
	return nil
}

// SendAmbiguousError marks a send that reached the socket boundary but whose
// outcome is unknown: the stanza may have been delivered even though the server
// acknowledgement timed out, disconnected or failed. Replaying it could deliver
// a duplicate, so dispatchers must journal the frame as no-retry. A provably
// pre-send failure or an explicit server rejection is NOT wrapped in this type
// and stays retryable.
type SendAmbiguousError struct{ Err error }

func (e *SendAmbiguousError) Error() string { return "wa: ambiguous send: " + e.Err.Error() }
func (e *SendAmbiguousError) Unwrap() error { return e.Err }

// IsSendAmbiguous reports whether err came from a send whose delivery is
// unknown. Callers use it to mark a no-retry boundary while keeping the cause.
func IsSendAmbiguous(err error) bool {
	var target *SendAmbiguousError
	return errors.As(err, &target)
}

// preSendSentinel are the whatsmeow errors returned before the message node is
// written to the socket, so retrying them cannot duplicate a delivered message.
// ErrNotConnected is deliberately absent: SendProto/PrepareMedia return it
// directly before any attempt, but the same sentinel surfacing from SendMessage
// itself can follow a send (reconnect recovery), so it stays ambiguous there.
var preSendSentinel = []error{
	whatsmeow.ErrClientIsNil,
	whatsmeow.ErrNotLoggedIn,
	whatsmeow.ErrRecipientADJID,
	whatsmeow.ErrNoSession,
	whatsmeow.ErrNoPermissionInGroup,
	whatsmeow.ErrRecipientNotOnWhatsApp,
	whatsmeow.ErrUnknownServer,
	whatsmeow.ErrInvalidInlineBotID,
	whatsmeow.ErrBroadcastListUnsupported,
}

// classifySendError separates a send attempt from a safe-to-retry failure. Only
// an unknown outcome is ambiguous; a proven server rejection or a pre-send
// sentinel keeps the cause and stays replayable.
func classifySendError(err error) error {
	if err == nil || IsSendAmbiguous(err) {
		return err
	}
	if errors.Is(err, whatsmeow.ErrServerReturnedError) {
		return err
	}
	for _, sentinel := range preSendSentinel {
		if errors.Is(err, sentinel) {
			return err
		}
	}
	return &SendAmbiguousError{Err: err}
}

// SendProto is the single funnel: hooks run, AdditionalNodes ride along, then
// the message goes out via whatsmeow. Interactive sends pass extra from
// interactive.InteractiveAdditionalNodes.
func (s *Sender) SendProto(ctx context.Context, to types.JID, msg *waE2E.Message, extra *whatsmeow.SendRequestExtra) (result SendResult, err error) {
	// The caller-supplied ID is an attempt hint, never an ACK.
	attemptedID := ""
	if extra != nil {
		attemptedID = string(extra.ID)
	}
	// Observe exactly one attempt at every exit — including nil/dropped/
	// not-connected/marshal pre-send failures — with the real post-hook message.
	// A panic is reported as an unknown outcome (never "delivered") and the
	// original panic is re-raised unchanged.
	defer func() {
		if r := recover(); r != nil {
			s.observeSend(SendObservation{Context: ctx, To: to, Message: msg, Phase: SendPhaseSend, Err: errSendPanic, Unknown: true, AttemptedID: attemptedID})
			panic(r)
		}
		s.observeSend(SendObservation{Context: ctx, To: to, Message: msg, Phase: SendPhaseSend, Result: result, Err: err, Unknown: IsSendAmbiguous(err), AttemptedID: attemptedID})
	}()
	if msg == nil {
		return SendResult{}, fmt.Errorf("wa: nil message")
	}
	// whatsmeow rejects user recipients that carry a device part. Inbound
	// sender JIDs can include one, so normalize once for every send shape.
	to = to.ToNonAD()

	// Hooks run before the connection check: they rewrite the payload
	// (ephemeral policy), which is independent of socket state and must stay
	// observable even when the client is not connected yet.
	s.hookMu.RLock()
	hooks := append([]SendHook{}, s.hooks...)
	s.hookMu.RUnlock()
	for _, h := range hooks {
		if h != nil {
			msg = h(to, msg)
			if msg == nil {
				return SendResult{}, fmt.Errorf("wa: send hook dropped the message")
			}
		}
	}
	if s.send != nil {
		if _, err := proto.Marshal(msg); err != nil {
			return SendResult{}, fmt.Errorf("wa: marshal message: %w", err)
		}
		result, err := s.send(ctx, to, msg, extra)
		return result, classifySendError(err)
	}
	client := s.activeClient()
	if client == nil {
		return SendResult{}, whatsmeow.ErrNotConnected
	}
	if _, err := proto.Marshal(msg); err != nil {
		return SendResult{}, fmt.Errorf("wa: marshal message: %w", err)
	}
	var extraArg []whatsmeow.SendRequestExtra
	if extra != nil {
		extraArg = append(extraArg, *extra)
	}
	resp, err := client.SendMessage(ctx, to, msg, extraArg...)
	if err != nil {
		return SendResult{}, classifySendError(fmt.Errorf("wa: send to %s: %w", to.String(), err))
	}
	return SendResult{ID: resp.ID}, nil
}

// MarkRead submits a read receipt to the Service's tracked bounded aux lane
// (v1 client.js autoreadpc/gc: Promise.resolve(sendReceipt).catch(() => {})).
// Errors are logged, never returned — reading must never break dispatch. There
// is no goroutine per event: the lane is fixed, joined at shutdown, and the
// receipt context derives from the service lifecycle.
func (s *Sender) MarkRead(chat, sender types.JID, ids []types.MessageID) {
	client := s.activeClient()
	if client == nil || len(ids) == 0 {
		return
	}
	s.dispatchAux(func(ctx context.Context) {
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := client.MarkRead(rctx, ids, time.Now(), chat, sender); err != nil {
			s.logger.Warn("wa_markread_failed", "err", err)
		}
	})
}

// AdditionalNodesHelper re-exports the binary node type so call sites can build
// SendRequestExtra without importing whatsmeow/binary themselves.
type Node = wabinary.Node
