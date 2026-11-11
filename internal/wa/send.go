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
	client *whatsmeow.Client

	hookMu sync.RWMutex
	hooks  []SendHook

	logger *slog.Logger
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
}

// replyContextInfo builds the quote envelope (v1 messageBuilders.js
// buildContextInfo: stanzaId + participant + quotedMessage; WhatsApp renders
// an empty quote bubble when participant is missing).
func replyContextInfo(reply ReplyKey) *waE2E.ContextInfo {
	participant := reply.Participant
	if participant == "" {
		participant = reply.RemoteJID // v1: quoted.key?.participant || quoted.key?.remoteJid
	}
	return &waE2E.ContextInfo{
		StanzaID:      proto.String(reply.ID),
		Participant:   proto.String(participant),
		QuotedMessage: &waE2E.Message{Conversation: proto.String("")},
	}
}

// SendReply sends text quoting another message.
func (s *Sender) SendReply(ctx context.Context, to types.JID, text string, reply ReplyKey) (SendResult, error) {
	msg := &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(text),
			ContextInfo: replyContextInfo(reply),
		},
	}
	return s.SendProto(ctx, to, msg, nil)
}

// SendChatState shows or clears the typing indicator in a chat (v1
// Exp.indicateChatState / presence.sendChatstate, gated on cfg.autotyping).
func (s *Sender) SendChatState(ctx context.Context, to types.JID, composing bool) error {
	state := types.ChatPresencePaused
	if composing {
		state = types.ChatPresenceComposing
	}
	if s.client == nil {
		return whatsmeow.ErrNotConnected
	}
	return s.client.SendChatPresence(ctx, to, state, types.ChatPresenceMediaText)
}

// SendReaction sends an emoji reaction ("" removes it).
func (s *Sender) SendReaction(ctx context.Context, to types.JID, text string, reply ReplyKey) (SendResult, error) {
	key := &waCommon.MessageKey{RemoteJID: proto.String(reply.RemoteJID), FromMe: proto.Bool(false), ID: proto.String(reply.ID)}
	if reply.Participant != "" {
		key.Participant = proto.String(reply.Participant)
	}
	msg := &waE2E.Message{
		ReactionMessage: &waE2E.ReactionMessage{
			Key:               key,
			Text:              proto.String(text),
			SenderTimestampMS: proto.Int64(nowMillis()),
		},
	}
	return s.SendProto(ctx, to, msg, nil)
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
}

// SendMedia uploads the media to WhatsApp servers and sends the typed message.
func (s *Sender) SendMedia(ctx context.Context, to types.JID, spec MediaSpec) (SendResult, error) {
	if s.client == nil {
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
	resp, err := s.client.Upload(ctx, spec.Data, appInfo)
	if err != nil {
		return SendResult{}, fmt.Errorf("wa: upload %s: %w", spec.Kind, err)
	}
	length := resp.FileLength
	var msg *waE2E.Message
	switch spec.Kind {
	case MediaKindImage:
		msg = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			URL:           proto.String(resp.URL),
			DirectPath:    proto.String(resp.DirectPath),
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    proto.Uint64(length),
			Mimetype:      proto.String(spec.MimeType),
			Caption:       proto.String(spec.Caption),
		}}
	case MediaKindVideo:
		msg = &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			URL:           proto.String(resp.URL),
			DirectPath:    proto.String(resp.DirectPath),
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    proto.Uint64(length),
			Mimetype:      proto.String(spec.MimeType),
			Caption:       proto.String(spec.Caption),
		}}
	case MediaKindSticker:
		msg = &waE2E.Message{StickerMessage: &waE2E.StickerMessage{
			URL:           proto.String(resp.URL),
			DirectPath:    proto.String(resp.DirectPath),
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    proto.Uint64(length),
			Mimetype:      proto.String(spec.MimeType),
		}}
	case MediaKindAudio:
		msg = &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
			URL:           proto.String(resp.URL),
			DirectPath:    proto.String(resp.DirectPath),
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    proto.Uint64(length),
			Mimetype:      proto.String(spec.MimeType),
		}}
	case MediaKindDocument:
		msg = &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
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
		}}
	}
	return s.SendProto(ctx, to, msg, nil)
}

// SendProto is the single funnel: hooks run, AdditionalNodes ride along, then
// the message goes out via whatsmeow. Interactive sends pass extra from
// interactive.InteractiveAdditionalNodes.
func (s *Sender) SendProto(ctx context.Context, to types.JID, msg *waE2E.Message, extra *whatsmeow.SendRequestExtra) (SendResult, error) {
	if msg == nil {
		return SendResult{}, fmt.Errorf("wa: nil message")
	}
	if s.client == nil {
		return SendResult{}, whatsmeow.ErrNotConnected
	}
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
	if _, err := proto.Marshal(msg); err != nil {
		return SendResult{}, fmt.Errorf("wa: marshal message: %w", err)
	}
	var extraArg []whatsmeow.SendRequestExtra
	if extra != nil {
		extraArg = append(extraArg, *extra)
	}
	resp, err := s.client.SendMessage(ctx, to, msg, extraArg...)
	if err != nil {
		return SendResult{}, fmt.Errorf("wa: send to %s: %w", to.ToNonAD().String(), err)
	}
	return SendResult{ID: resp.ID}, nil
}

// MarkRead fire-and-forgets a read receipt (v1 client.js autoreadpc/gc:
// Promise.resolve(sendReceipt).catch(() => {})). Errors are logged, never
// returned — reading must never break dispatch.
func (s *Sender) MarkRead(chat, sender types.JID, ids []types.MessageID) {
	if s.client == nil || len(ids) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.client.MarkRead(ctx, ids, time.Now(), chat, sender); err != nil {
			s.logger.Warn("wa_markread_failed", "err", err)
		}
	}()
}

// AdditionalNodesHelper re-exports the binary node type so call sites can build
// SendRequestExtra without importing whatsmeow/binary themselves.
type Node = binary.Node
