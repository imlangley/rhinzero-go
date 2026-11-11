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
)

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
		var next *waE2E.Message
		var nextKind string
		switch {
		case msg.GetEphemeralMessage().GetMessage() != nil:
			next, nextKind = msg.GetEphemeralMessage().GetMessage(), WrapperEphemeral
		case msg.GetViewOnceMessage().GetMessage() != nil:
			next, nextKind = msg.GetViewOnceMessage().GetMessage(), WrapperViewOnce
		case msg.GetViewOnceMessageV2().GetMessage() != nil:
			next, nextKind = msg.GetViewOnceMessageV2().GetMessage(), WrapperViewOnceV2
		case msg.GetViewOnceMessageV2Extension().GetMessage() != nil:
			next, nextKind = msg.GetViewOnceMessageV2Extension().GetMessage(), WrapperViewOnceV2Extension
		case msg.GetDocumentWithCaptionMessage().GetMessage() != nil:
			next, nextKind = msg.GetDocumentWithCaptionMessage().GetMessage(), WrapperDocumentWithCaption
		case msg.GetEditedMessage().GetMessage() != nil:
			next, nextKind = msg.GetEditedMessage().GetMessage(), WrapperEdited
		case msg.GetDeviceSentMessage().GetMessage() != nil:
			next, nextKind = msg.GetDeviceSentMessage().GetMessage(), WrapperDeviceSent
		default:
			return msg, kind
		}
		msg, kind = next, nextKind
	}
	// Depth exhausted: hand back whatever we reached instead of looping.
	return msg, kind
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
