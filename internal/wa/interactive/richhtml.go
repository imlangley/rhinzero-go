// richhtml.go - rich-HTML chat bubble builder, the Go port of v1
// toolkit/ui/richHtml.js: the wire shape proven to render inline HTML in a
// WhatsApp chat bubble (v1 live-tested 2026-09-04).
//
// Envelope: botForwardedMessage.message.richResponseMessage with a
// GenAIaeacdsnwHtmlPrimitive carrying the raw markup inside the base64
// unifiedResponse JSON. Android shows a one-time "Unduh" confirmation for
// unsigned bot content - every third-party bot ships with the same tap.
package interactive

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	waAICommon "go.mau.fi/whatsmeow/proto/waAICommon"
	waAICommonDeprecated "go.mau.fi/whatsmeow/proto/waAICommonDeprecated"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// gameBotJID is v1's GAME_BOT_JID ("0@bot"): the forwarded-AI-bot identity,
// never a human JID.
const gameBotJID = "0@bot"

// MaxHTMLBytes is the payload cap (v1 MAX_HTML_BYTES 900_000).
const MaxHTMLBytes = 900_000

const htmlPrimitiveType = "GenAIaeacdsnwHtmlPrimitive"
const singleLayoutViewModelType = "GenAISingleLayoutViewModel"

// generateID produces a random 8-4-4-4-12 hex ID (v1 randomUUID response_id
// is a client-generated opaque token; hex UUID keeps the same shape without
// importing a UUID package).
func generateID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("richhtml: response id: %w", err)
	}
	s := hex.EncodeToString(b[:])
	return s[0:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:32], nil
}

// Header mirrors the __typename'd JSON the Android client parses out of the
// unified response. Field names are the pinned proto JSON contract.
type Header struct {
	ResponseID string `json:"response_id"`
	Sections   []struct {
		ViewModel struct {
			Primitive struct {
				TypeName       string   `json:"__typename"`
				Payload        string   `json:"payload"`
				TrustedSources []string `json:"trusted_sources"`
			} `json:"primitive"`
			TypeName string `json:"__typename"`
		} `json:"view_model"`
	} `json:"sections"`
}

// Build assembles the bot-forwarded rich-HTML message: the raw HTML rides a
// GenAIaeacdsnwHtmlPrimitive inside base64(unifiedResponse JSON) - the JSON
// is the ONLY serialization of the data field (proto bytes, never re-encoded);
// title becomes the bot disclaimer text (<= 120 chars) and fallbackText the
// always-shown text submessage (the grace for clients that cannot render
// rich HTML). Errors on empty HTML or size overrun.
func Build(html, title, fallbackText string) (*waE2E.Message, error) {
	markup := html
	if strings.TrimSpace(markup) == "" {
		return nil, errors.New("richhtml: html is required")
	}
	if len(markup) > MaxHTMLBytes {
		return nil, fmt.Errorf("richhtml: payload too large (%d bytes, max %d)", len(markup), MaxHTMLBytes)
	}
	responseID, err := generateID()
	if err != nil {
		return nil, err
	}
	var h Header
	h.ResponseID = responseID
	h.Sections = make([]struct {
		ViewModel struct {
			Primitive struct {
				TypeName       string   `json:"__typename"`
				Payload        string   `json:"payload"`
				TrustedSources []string `json:"trusted_sources"`
			} `json:"primitive"`
			TypeName string `json:"__typename"`
		} `json:"view_model"`
	}, 1)
	if err := json.Unmarshal([]byte(fmt.Sprintf(
		`{"response_id":%q,"sections":[{"view_model":{"primitive":{"__typename":"%s","payload":%s,"trusted_sources":[]},"__typename":"%s"}}]}`,
		responseID, htmlPrimitiveType,
		mustJSONString(markup), singleLayoutViewModelType,
	)), &h); err != nil {
		return nil, err
	}
	data, err := json.Marshal(h)
	if err != nil {
		return nil, fmt.Errorf("richhtml: unified response: %w", err)
	}
	messageText := fallbackText
	if strings.TrimSpace(messageText) == "" {
		messageText = "game"
	}
	if len(messageText) > 400 {
		messageText = messageText[:400]
	}
	disclaimer := title
	if len(disclaimer) > 120 {
		disclaimer = disclaimer[:120]
	}
	msgType := waAICommonDeprecated.AIRichResponseMessageType_AI_RICH_RESPONSE_TYPE_STANDARD
	subType := waAICommonDeprecated.AIRichResponseSubMessageType_AI_RICH_RESPONSE_TEXT
	forwardOrigin := waE2E.ContextInfo_META_AI
	isForwarded := true
	var forwardingScore uint32 = 1
	deviceMetaVersion := int32(2)

	return &waE2E.Message{
		MessageContextInfo: &waE2E.MessageContextInfo{
			DeviceListMetadata:        &waE2E.DeviceListMetadata{},
			DeviceListMetadataVersion: &deviceMetaVersion,
			BotMetadata: &waAICommon.BotMetadata{
				MessageDisclaimerText:       &disclaimer,
				RichResponseSourcesMetadata: &waAICommon.BotSourcesMetadata{Sources: []*waAICommon.BotSourcesMetadata_BotSourceItem{}},
			},
		},
		BotForwardedMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{
				RichResponseMessage: &waE2E.AIRichResponseMessage{
					MessageType: &msgType,
					Submessages: []*waAICommonDeprecated.AIRichResponseSubMessage{
						{MessageType: &subType, MessageText: &messageText},
					},
					UnifiedResponse: &waAICommon.AIRichResponseUnifiedResponse{Data: data},
					ContextInfo: &waE2E.ContextInfo{
						ForwardingScore: &forwardingScore,
						IsForwarded:     &isForwarded,
						ForwardedAiBotMessageInfo: &waAICommon.ForwardedAIBotMessageInfo{
							BotJID: proto.String(gameBotJID),
						},
						ForwardOrigin: &forwardOrigin,
					},
				},
			},
		},
	}, nil
}

// mustJSONString JSON-escapes s for inline template assembly.
func mustJSONString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		// json.Marshal of a string cannot fail; never bet the payload on it.
		return `""`
	}
	return string(b)
}
