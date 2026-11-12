// send.go — outbound sender (v1 connection/send.js subset for M1.6).
//
// Every send path funnels through SendProto, which applies the SendHook chain
// first — M6.2's applyEphemeralPolicy will hook every outbound path
// automatically by registering a single hook here.
package wa

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waCommon"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func nowMillis() int64 { return time.Now().UnixMilli() }

// SendHook rewrites (or replaces) an outgoing message before it is serialized
// and sent. Registered hooks run in order on every outbound path.
type SendHook func(to types.JID, msg *waE2E.Message) *waE2E.Message

// Sender sends messages over the underlying whatsmeow client.
type Sender struct {
	clientMu sync.RWMutex
	client   *whatsmeow.Client

	hookMu sync.RWMutex
	hooks  []SendHook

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
// an empty quote bubble when participant is missing).
func replyContextInfo(reply ReplyKey) *waE2E.ContextInfo {
	participant := reply.Participant
	if participant == "" {
		participant = reply.RemoteJID // v1: quoted.key?.participant || quoted.key?.remoteJid
	}
	quoted := reply.Quoted
	if quoted == nil {
		quoted = &waE2E.Message{Conversation: proto.String("")}
	}
	return &waE2E.ContextInfo{
		StanzaID:      proto.String(reply.ID),
		Participant:   proto.String(participant),
		QuotedMessage: quoted,
	}
}

// QuoteContextInfo exposes the reply contextInfo builder to callers that merge
// a resolved quote with other context fields (e.g. mention lists). The shape
// stays owned here.
func QuoteContextInfo(reply ReplyKey) *waE2E.ContextInfo { return replyContextInfo(reply) }

// SendReply sends text quoting another message.
func (s *Sender) SendReply(ctx context.Context, to types.JID, text string, reply ReplyKey) (SendResult, error) {
	return s.SendProto(ctx, to, ReplyProto(text, reply), nil)
}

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

// SendReaction sends an emoji reaction ("" removes it). The key mirrors the
// reacted-to message's real identity: fromMe reflects whether WE sent it (v1
// cht.react carries the original key's fromMe, never a hardcoded false), and
// participant is the original sender for a foreign group message.
func (s *Sender) SendReaction(ctx context.Context, to types.JID, text string, reply ReplyKey) (SendResult, error) {
	return s.SendProto(ctx, to, ReactionProto(text, reply), nil)
}

// ReactionProto builds the reaction message for one target key. Exposed so a
// caller funnelling through the adapter's injectable sendProto reuses the same
// key shape as SendReaction instead of rebuilding it.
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
	// Quote, when set, bubbles the media under the quoted message (v1
	// buildMediaProto contextInfo). Nil sends an unquoted media message.
	Quote *ReplyKey
	// PTT marks an audio message as a push-to-talk voice note (v1
	// audioMessage.PTT). The caller is responsible for the OGG/Opus payload.
	PTT bool
	// GifPlayback marks an MP4 video as WhatsApp's GIF-playback clip (v1
	// videoMessage.gifPlayback). Only meaningful for a real MP4 payload.
	GifPlayback bool
}

// SendMedia uploads the media to WhatsApp servers and sends the typed message.
func (s *Sender) SendMedia(ctx context.Context, to types.JID, spec MediaSpec) (SendResult, error) {
	client := s.activeClient()
	if client == nil {
		return SendResult{}, whatsmeow.ErrNotConnected
	}
	var appInfo whatsmeow.MediaType
	switch spec.Kind {
	case MediaKindImage, MediaKindSticker:
		appInfo = whatsmeow.MediaImage
	case MediaKindVideo:
		appInfo = whatsmeow.MediaVideo
	case MediaKindAudio:
		appInfo = whatsmeow.MediaAudio
	case MediaKindDocument:
		appInfo = whatsmeow.MediaDocument
	default:
		return SendResult{}, fmt.Errorf("wa: unknown media kind %q", spec.Kind)
	}
	resp, err := client.Upload(ctx, spec.Data, appInfo)
	if err != nil {
		return SendResult{}, fmt.Errorf("wa: upload %s: %w", spec.Kind, err)
	}
	return s.SendProto(ctx, to, buildMediaMessage(spec, resp), nil)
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
			ContextInfo:   quote,
		}}
	case MediaKindVideo:
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			URL:           proto.String(resp.URL),
			DirectPath:    proto.String(resp.DirectPath),
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    proto.Uint64(length),
			Mimetype:      proto.String(spec.MimeType),
			Caption:       proto.String(spec.Caption),
			GifPlayback:   proto.Bool(spec.GifPlayback),
			ContextInfo:   quote,
		}}
	case MediaKindSticker:
		return &waE2E.Message{StickerMessage: &waE2E.StickerMessage{
			URL:           proto.String(resp.URL),
			DirectPath:    proto.String(resp.DirectPath),
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    proto.Uint64(length),
			Mimetype:      proto.String(spec.MimeType),
			ContextInfo:   quote,
		}}
	case MediaKindAudio:
		return &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
			URL:           proto.String(resp.URL),
			DirectPath:    proto.String(resp.DirectPath),
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    proto.Uint64(length),
			Mimetype:      proto.String(spec.MimeType),
			PTT:           proto.Bool(spec.PTT),
			ContextInfo:   quote,
		}}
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
			ContextInfo:   quote,
		}}
	}
	return nil
}

// SendProto is the single funnel: hooks run, AdditionalNodes ride along, then
// the message goes out via whatsmeow. Interactive sends pass extra from
// interactive.InteractiveAdditionalNodes.
func (s *Sender) SendProto(ctx context.Context, to types.JID, msg *waE2E.Message, extra *whatsmeow.SendRequestExtra) (SendResult, error) {
	if msg == nil {
		return SendResult{}, fmt.Errorf("wa: nil message")
	}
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
		return SendResult{}, fmt.Errorf("wa: send to %s: %w", to.ToNonAD().String(), err)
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
type Node = binary.Node
