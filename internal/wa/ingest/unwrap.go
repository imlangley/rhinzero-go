// Package ingest normalizes raw WhatsApp inbound events into a single,
// deduplicated Envelope contract for the dispatcher (blueprint step M2.1).
//
// The unwrapping layer mirrors v1's connection/ingest.js + helpers/utils.js:
// recursively peeling wrapper frames (ephemeral, view-once, document-with-
// caption, edited, device-sent), extracting the leaf text/button id, and
// detecting media metadata without touching bytes.
package ingest

import (
	"encoding/json"
	"strings"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// maxUnwrapDepth guards against crafted self-referential wrapper loops; real
// WhatsApp chains (ephemeral -> viewOnce -> leaf) never exceed 2-3 levels.
const maxUnwrapDepth = 8

// Wrapper kinds returned by UnwrapMessage. Empty string means the message was
// not wrapped at all.
const (
	WrapperEphemeral           = "ephemeral"
	WrapperViewOnce            = "view_once"
	WrapperViewOnceV2          = "view_once_v2"
	WrapperViewOnceV2Extension = "view_once_v2_extension"
	WrapperDocumentWithCaption = "document_with_caption"
	WrapperEdited              = "edited"
	WrapperDeviceSent          = "device_sent"
	// WrapperAudioSticker marks a sound-sticker frame (Message field 134,
	// FutureProofMessage). WhatsApp Web/Android wrap a sticker that carries
	// stickerMessage.audioMessage in it when sending, so unwrapping keeps the
	// sticker leaf (with its audio oneof) visible to every consumer.
	WrapperAudioSticker = "audio_sticker"
	// WrapperGroupStatusMention marks a group status ("status mention") frame
	// (v1 `cht.type == "groupStatusMentionMessage"`, utils.js:641). It is the
	// trigger for the antitagsw feature, so it must survive unwrapping as an
	// explicit envelope flag rather than being flattened into ordinary text.
	WrapperGroupStatusMention = "group_status_mention"
)

// unwrapStep peels exactly one wrapper level from msg, returning the inner
// message and its wrapper kind ("" when msg is already a leaf). It is the single
// wrapper table shared by UnwrapMessage and the whole-chain privacy scan, so a
// new wrapper type is handled in exactly one place.
func unwrapStep(msg *waE2E.Message) (*waE2E.Message, string) {
	switch {
	case msg.GetEphemeralMessage().GetMessage() != nil:
		return msg.GetEphemeralMessage().GetMessage(), WrapperEphemeral
	case msg.GetViewOnceMessage().GetMessage() != nil:
		return msg.GetViewOnceMessage().GetMessage(), WrapperViewOnce
	case msg.GetViewOnceMessageV2().GetMessage() != nil:
		return msg.GetViewOnceMessageV2().GetMessage(), WrapperViewOnceV2
	case msg.GetViewOnceMessageV2Extension().GetMessage() != nil:
		return msg.GetViewOnceMessageV2Extension().GetMessage(), WrapperViewOnceV2Extension
	case msg.GetDocumentWithCaptionMessage().GetMessage() != nil:
		return msg.GetDocumentWithCaptionMessage().GetMessage(), WrapperDocumentWithCaption
	case msg.GetEditedMessage().GetMessage() != nil:
		return msg.GetEditedMessage().GetMessage(), WrapperEdited
	case msg.GetDeviceSentMessage().GetMessage() != nil:
		return msg.GetDeviceSentMessage().GetMessage(), WrapperDeviceSent
	case msg.GetAudioStickerMessage().GetMessage() != nil:
		return msg.GetAudioStickerMessage().GetMessage(), WrapperAudioSticker
	case msg.GetGroupStatusMentionMessage().GetMessage() != nil:
		return msg.GetGroupStatusMentionMessage().GetMessage(), WrapperGroupStatusMention
	default:
		return nil, ""
	}
}

// isViewOnceWrapper reports whether a wrapper kind is one of the view-once
// variants.
func isViewOnceWrapper(kind string) bool { return strings.HasPrefix(kind, "view_once") }

// ChainPrivacy is the privacy provenance of an ENTIRE wrapper chain, not just
// its innermost wrapper: a frame's view-once/ephemeral status must be read from
// every level, so a device-sent or document-with-caption wrapper around a
// view-once leaf cannot conceal the flag.
type ChainPrivacy struct {
	// ViewOnce is true when any wrapper or direct media leaf is view-once.
	ViewOnce bool
	// Ephemeral is true when ANY level is an ephemeral (disappearing) wrapper.
	Ephemeral bool
	// Expiration is the disappearing-message timer in seconds: the first non-zero
	// ContextInfo.Expiration found on any chain level, else the protocol
	// EphemeralExpiration. 0 = not a disappearing frame.
	Expiration uint32
}

// ChainPrivacyFlags walks the whole wrapper chain plus every level's ContextInfo
// and returns the frame's view-once/ephemeral/expiration provenance. Depth-capped
// like UnwrapMessage, so a crafted loop terminates. This is the authoritative
// source for Envelope.IsViewOnce/EphemeralExpiration, so a nested document or
// device wrapper cannot hide a private flag from antidelete, custom mapping,
// broadcast replay or SWGC.
func ChainPrivacyFlags(msg *waE2E.Message) ChainPrivacy {
	var p ChainPrivacy
	if msg == nil {
		return p
	}
	protoExp := msg.GetProtocolMessage().GetEphemeralExpiration()
	cur := msg
	for depth := 0; depth <= maxUnwrapDepth; depth++ {
		if cur.GetImageMessage().GetViewOnce() || cur.GetVideoMessage().GetViewOnce() ||
			cur.GetPtvMessage().GetViewOnce() || cur.GetAudioMessage().GetViewOnce() {
			p.ViewOnce = true
		}
		if ci := ctxInfoOfLeaf(cur); ci != nil && ci.GetExpiration() != 0 && p.Expiration == 0 {
			p.Expiration = ci.GetExpiration()
		}
		next, kind := unwrapStep(cur)
		if next == nil {
			break
		}
		switch {
		case isViewOnceWrapper(kind):
			p.ViewOnce = true
		case kind == WrapperEphemeral:
			p.Ephemeral = true
		}
		cur = next
	}
	// A protocol EphemeralExpiration marks the frame ephemeral too (v1 reads it
	// off the protocol frame); fold it in when no ContextInfo.Expiration won.
	if protoExp != 0 {
		p.Ephemeral = true
		if p.Expiration == 0 {
			p.Expiration = protoExp
		}
	}
	// A view-once frame carries no disappearing timer even when a wrapper sets
	// one; keep Expiration only for real ephemeral content.
	if p.ViewOnce && !p.Ephemeral {
		p.Expiration = 0
	}
	return p
}

// ctxInfoOfLeaf returns the ContextInfo of a single (already peeled) message
// level, without unwrapping further.
func ctxInfoOfLeaf(msg *waE2E.Message) *waE2E.ContextInfo {
	switch {
	case msg.GetExtendedTextMessage() != nil:
		return msg.GetExtendedTextMessage().GetContextInfo()
	case msg.GetImageMessage() != nil:
		return msg.GetImageMessage().GetContextInfo()
	case msg.GetVideoMessage() != nil:
		return msg.GetVideoMessage().GetContextInfo()
	case msg.GetPtvMessage() != nil:
		return msg.GetPtvMessage().GetContextInfo()
	case msg.GetDocumentMessage() != nil:
		return msg.GetDocumentMessage().GetContextInfo()
	case msg.GetAudioMessage() != nil:
		return msg.GetAudioMessage().GetContextInfo()
	case msg.GetStickerMessage() != nil:
		return msg.GetStickerMessage().GetContextInfo()
	default:
		return nil
	}
}

// UnwrapMessage recursively peels WhatsApp wrapper frames and returns the
// innermost payload message plus the innermost wrapper kind ("" when the
// message arrived unwrapped). Depth is capped at maxUnwrapDepth so a crafted
// looping payload terminates instead of recursing forever.
func UnwrapMessage(msg *waE2E.Message) (inner *waE2E.Message, wrapperKind string) {
	if msg == nil {
		return nil, ""
	}
	kind := ""
	for depth := 0; depth < maxUnwrapDepth; depth++ {
		next, nextKind := unwrapStep(msg)
		if next == nil {
			return msg, kind
		}
		msg, kind = next, nextKind
	}
	// Depth exhausted: hand back whatever we reached instead of looping.
	return msg, kind
}

// HasPrivateWrapper reports whether msg contains a view-once or ephemeral
// (disappearing) wrapper ANYWHERE in its tree — including the quoted message.
// A privacy-sensitive consumer (antidelete) must refuse such content: v1's
// antidelete blindly resurrects the leaf (interactive.js:1004-1052), which is a
// privacy defect v2 deliberately does not port. The scan is depth-capped like
// UnwrapMessage so a crafted loop terminates.
func HasPrivateWrapper(msg *waE2E.Message) bool { return hasPrivateWrapper(msg, 0) }

func hasPrivateWrapper(msg *waE2E.Message, depth int) bool {
	if msg == nil || depth > maxUnwrapDepth {
		return false
	}
	if msg.GetImageMessage().GetViewOnce() || msg.GetVideoMessage().GetViewOnce() ||
		msg.GetPtvMessage().GetViewOnce() || msg.GetAudioMessage().GetViewOnce() {
		return true
	}
	switch {
	case msg.GetEphemeralMessage() != nil,
		msg.GetViewOnceMessage() != nil,
		msg.GetViewOnceMessageV2() != nil,
		msg.GetViewOnceMessageV2Extension() != nil:
		return true
	}
	// Descend through non-private wrappers to the payload.
	var next *waE2E.Message
	switch {
	case msg.GetDeviceSentMessage().GetMessage() != nil:
		next = msg.GetDeviceSentMessage().GetMessage()
	case msg.GetDocumentWithCaptionMessage().GetMessage() != nil:
		next = msg.GetDocumentWithCaptionMessage().GetMessage()
	case msg.GetEditedMessage().GetMessage() != nil:
		next = msg.GetEditedMessage().GetMessage()
	case msg.GetLottieStickerMessage().GetMessage() != nil:
		next = msg.GetLottieStickerMessage().GetMessage()
	case msg.GetAudioStickerMessage().GetMessage() != nil:
		next = msg.GetAudioStickerMessage().GetMessage()
	case msg.GetBotInvokeMessage().GetMessage() != nil:
		next = msg.GetBotInvokeMessage().GetMessage()
	case msg.GetGroupStatusMentionMessage().GetMessage() != nil:
		next = msg.GetGroupStatusMentionMessage().GetMessage()
	}
	if next != nil && hasPrivateWrapper(next, depth+1) {
		return true
	}
	// The quoted target is part of the retained frame: a view-once/ephemeral
	// quote disqualifies it too.
	if q := ctxInfoOf(msg).GetQuotedMessage(); q != nil && hasPrivateWrapper(q, depth+1) {
		return true
	}
	return false
}

// CloneAllowedLeaf returns a deep clone of msg's actionable leaf (text / image /
// video / audio / document / sticker) with any unrelated quoted context cleared,
// or nil when the leaf is not an allowed content type. It is the only copy an
// in-memory antidelete history should retain: view-once is refused by the
// caller (HasPrivateWrapper), unsupported/protocol frames return nil, and the
// clone is done with proto.Clone so the stored copy never aliases the live
// inbound frame (the caller may otherwise mutate it).
func CloneAllowedLeaf(msg *waE2E.Message) *waE2E.Message {
	inner, _ := UnwrapMessage(msg)
	if inner == nil {
		return nil
	}
	var leaf *waE2E.Message
	switch {
	case inner.GetConversation() != "":
		leaf = &waE2E.Message{Conversation: proto.String(inner.GetConversation())}
	case inner.GetExtendedTextMessage() != nil:
		m := proto.Clone(inner.GetExtendedTextMessage()).(*waE2E.ExtendedTextMessage)
		m.ContextInfo = nil
		leaf = &waE2E.Message{ExtendedTextMessage: m}
	case inner.GetImageMessage() != nil:
		m := proto.Clone(inner.GetImageMessage()).(*waE2E.ImageMessage)
		m.ContextInfo = nil
		leaf = &waE2E.Message{ImageMessage: m}
	case inner.GetVideoMessage() != nil:
		m := proto.Clone(inner.GetVideoMessage()).(*waE2E.VideoMessage)
		m.ContextInfo = nil
		leaf = &waE2E.Message{VideoMessage: m}
	case inner.GetAudioMessage() != nil:
		m := proto.Clone(inner.GetAudioMessage()).(*waE2E.AudioMessage)
		m.ContextInfo = nil
		leaf = &waE2E.Message{AudioMessage: m}
	case inner.GetDocumentMessage() != nil:
		m := proto.Clone(inner.GetDocumentMessage()).(*waE2E.DocumentMessage)
		m.ContextInfo = nil
		leaf = &waE2E.Message{DocumentMessage: m}
	case inner.GetStickerMessage() != nil:
		m := proto.Clone(inner.GetStickerMessage()).(*waE2E.StickerMessage)
		m.ContextInfo = nil
		leaf = &waE2E.Message{StickerMessage: m}
	default:
		return nil
	}
	return leaf
}

// MediaKind classifies a message's media payload for downstream handlers
// (sticker conversion, autodownload, vision, ...).
type MediaKind uint8

const (
	MediaNone MediaKind = iota
	MediaImage
	MediaVideo
	MediaGif
	MediaSticker
	MediaAnimatedSticker
	MediaAudio
	MediaVoiceNote
	MediaDocument
	MediaContact
	MediaLocation
)

// MediaInfo carries media metadata extracted from protobuf fields only —
// bytes are never downloaded here.
type MediaInfo struct {
	Kind     MediaKind
	MimeType string
	Size     uint64
	Seconds  uint32
	FileName string
}

// DetectMediaKind unwraps msg (depth-capped) and classifies the leaf payload.
// PTV (playlist video) counts as video; PTT audio counts as a voice note.
func DetectMediaKind(msg *waE2E.Message) MediaKind {
	inner, _ := UnwrapMessage(msg)
	if inner == nil {
		return MediaNone
	}
	switch {
	case inner.GetImageMessage() != nil:
		return MediaImage
	case inner.GetVideoMessage() != nil && inner.GetVideoMessage().GetGifPlayback():
		return MediaGif
	case inner.GetVideoMessage() != nil, inner.GetPtvMessage() != nil:
		return MediaVideo
	case inner.GetStickerMessage() != nil:
		if inner.GetStickerMessage().GetIsAnimated() {
			return MediaAnimatedSticker
		}
		return MediaSticker
	case inner.GetAudioMessage() != nil:
		if inner.GetAudioMessage().GetPTT() {
			return MediaVoiceNote
		}
		return MediaAudio
	case inner.GetDocumentMessage() != nil:
		return MediaDocument
	case inner.GetContactMessage() != nil, inner.GetContactsArrayMessage() != nil:
		return MediaContact
	case inner.GetLocationMessage() != nil, inner.GetLiveLocationMessage() != nil:
		return MediaLocation
	default:
		return MediaNone
	}
}

// MediaInfoOf extracts MIME/size/seconds/file-name metadata without
// downloading bytes. Empty MediaInfo{} for non-media messages.
func MediaInfoOf(msg *waE2E.Message) MediaInfo {
	kind := DetectMediaKind(msg)
	if kind == MediaNone {
		return MediaInfo{}
	}
	inner, _ := UnwrapMessage(msg)
	info := MediaInfo{Kind: kind}
	switch {
	case inner.GetImageMessage() != nil:
		info.MimeType = inner.GetImageMessage().GetMimetype()
		info.Size = inner.GetImageMessage().GetFileLength()
	case inner.GetVideoMessage() != nil:
		info.MimeType = inner.GetVideoMessage().GetMimetype()
		info.Size = inner.GetVideoMessage().GetFileLength()
		info.Seconds = inner.GetVideoMessage().GetSeconds()
	case inner.GetPtvMessage() != nil:
		info.MimeType = inner.GetPtvMessage().GetMimetype()
		info.Size = inner.GetPtvMessage().GetFileLength()
		info.Seconds = inner.GetPtvMessage().GetSeconds()
	case inner.GetStickerMessage() != nil:
		info.MimeType = inner.GetStickerMessage().GetMimetype()
		info.Size = inner.GetStickerMessage().GetFileLength()
	case inner.GetAudioMessage() != nil:
		info.MimeType = inner.GetAudioMessage().GetMimetype()
		info.Size = inner.GetAudioMessage().GetFileLength()
		info.Seconds = inner.GetAudioMessage().GetSeconds()
	case inner.GetDocumentMessage() != nil:
		info.MimeType = inner.GetDocumentMessage().GetMimetype()
		info.Size = inner.GetDocumentMessage().GetFileLength()
		info.FileName = inner.GetDocumentMessage().GetFileName()
	}
	return info
}

// ExtractText returns the user-visible text and, for interactive/button/list
// responses, the selected button or row id. The id doubles as command input so
// native-flow taps like ".menu" / ".set ephemeral on" route straight into the
// command pipeline (v1: extractMessageText in connection/ingest.js).
func ExtractText(msg *waE2E.Message) (text string, buttonOrListID string) {
	inner, _ := UnwrapMessage(msg)
	if inner == nil {
		return "", ""
	}
	switch {
	case inner.GetConversation() != "":
		return inner.GetConversation(), ""
	case inner.GetExtendedTextMessage() != nil:
		return inner.GetExtendedTextMessage().GetText(), ""
	case inner.GetImageMessage() != nil:
		return inner.GetImageMessage().GetCaption(), ""
	case inner.GetVideoMessage() != nil:
		return inner.GetVideoMessage().GetCaption(), ""
	case inner.GetPtvMessage() != nil:
		return inner.GetPtvMessage().GetCaption(), ""
	case inner.GetDocumentMessage() != nil:
		return inner.GetDocumentMessage().GetCaption(), ""
	case inner.GetLiveLocationMessage() != nil:
		return inner.GetLiveLocationMessage().GetCaption(), ""
	case inner.GetButtonsResponseMessage() != nil:
		return "", inner.GetButtonsResponseMessage().GetSelectedButtonID()
	case inner.GetListResponseMessage() != nil:
		return "", inner.GetListResponseMessage().GetSingleSelectReply().GetSelectedRowID()
	case inner.GetTemplateButtonReplyMessage() != nil:
		return "", inner.GetTemplateButtonReplyMessage().GetSelectedID()
	case inner.GetInteractiveResponseMessage() != nil:
		return "", parseNativeFlowID(inner.GetInteractiveResponseMessage().GetNativeFlowResponseMessage().GetParamsJSON())
	default:
		return "", ""
	}
}

// parseNativeFlowID pulls the action id out of native-flow paramsJson. v1
// accepted both "id" and "selected_row_id" keys.
func parseNativeFlowID(paramsJSON string) string {
	if paramsJSON == "" {
		return ""
	}
	var params map[string]any
	if err := json.Unmarshal([]byte(paramsJSON), &params); err != nil {
		return ""
	}
	for _, key := range []string{"id", "selected_row_id"} {
		if v, ok := params[key].(string); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ctxInfoOf returns the ContextInfo of the leaf message (nil for plain
// conversations and unknown types).
func ctxInfoOf(msg *waE2E.Message) *waE2E.ContextInfo {
	inner, _ := UnwrapMessage(msg)
	if inner == nil {
		return nil
	}
	switch {
	case inner.GetExtendedTextMessage() != nil:
		return inner.GetExtendedTextMessage().GetContextInfo()
	case inner.GetImageMessage() != nil:
		return inner.GetImageMessage().GetContextInfo()
	case inner.GetVideoMessage() != nil:
		return inner.GetVideoMessage().GetContextInfo()
	case inner.GetPtvMessage() != nil:
		return inner.GetPtvMessage().GetContextInfo()
	case inner.GetDocumentMessage() != nil:
		return inner.GetDocumentMessage().GetContextInfo()
	case inner.GetAudioMessage() != nil:
		return inner.GetAudioMessage().GetContextInfo()
	case inner.GetStickerMessage() != nil:
		return inner.GetStickerMessage().GetContextInfo()
	case inner.GetContactMessage() != nil:
		return inner.GetContactMessage().GetContextInfo()
	case inner.GetLocationMessage() != nil:
		return inner.GetLocationMessage().GetContextInfo()
	case inner.GetLiveLocationMessage() != nil:
		return inner.GetLiveLocationMessage().GetContextInfo()
	case inner.GetButtonsResponseMessage() != nil:
		return inner.GetButtonsResponseMessage().GetContextInfo()
	case inner.GetListResponseMessage() != nil:
		return inner.GetListResponseMessage().GetContextInfo()
	case inner.GetTemplateButtonReplyMessage() != nil:
		return inner.GetTemplateButtonReplyMessage().GetContextInfo()
	case inner.GetInteractiveResponseMessage() != nil:
		return inner.GetInteractiveResponseMessage().GetContextInfo()
	default:
		return nil
	}
}

// MentionedJIDsOf returns the mention targets of msg's leaf ContextInfo, or nil.
// Read-only: it unwraps for inspection only and never mutates the caller's message.
func MentionedJIDsOf(msg *waE2E.Message) []string {
	return ctxInfoOf(msg).GetMentionedJID()
}

// ImageLike reports a picture a vision model can read: an image, a sticker or
// an image sent as a document (v1 aiInput.js isImageDocument).
func (mi MediaInfo) ImageLike() bool {
	switch mi.Kind {
	case MediaImage, MediaSticker, MediaAnimatedSticker:
		return true
	case MediaDocument:
		return strings.HasPrefix(strings.ToLower(mi.MimeType), "image/")
	}
	return false
}

// PromptLabel names the kind in the AI's reply block.
func (k MediaKind) PromptLabel() string {
	switch k {
	case MediaImage:
		return "image"
	case MediaVideo:
		return "video"
	case MediaGif:
		return "gif"
	case MediaSticker, MediaAnimatedSticker:
		return "sticker"
	case MediaAudio:
		return "audio"
	case MediaVoiceNote:
		return "voice"
	case MediaDocument:
		return "document"
	default:
		return "none"
	}
}
