// richhtml.go - rich-HTML chat bubble builder, the Go port of v1
// toolkit/ui/richHtml.js Source v1 wire contract (v1 live-tested 2026-09-04,
// its own repo note); current-device render QA is pending on this port.
//
// Envelope: botForwardedMessage.message.richResponseMessage with a
// GenAIaeacdsnwHtmlPrimitive carrying the raw markup inside the
// unifiedResponse JSON. The v1 note about a one-time "Unduh" confirmation
// for unsigned bot content is the v1 client observation; device QA on this
// port is pending.
package interactive

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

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

// generateID produces a random RFC 4122 v4-shaped ID (version and variant
// bits set) matching v1's crypto.randomUUID response_id token shape.
func generateID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("richhtml: response id: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	s := hex.EncodeToString(b[:])
	return s[0:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:32], nil
}

// richResponse is the __typename'd unified-response JSON the client parses.
// Field names are the pinned v1 wire contract (camelCase + __typename), not
// Go conventions, hence the non-standard tags.
type richResponse struct {
	ResponseID string        `json:"response_id"`
	Sections   []richSection `json:"sections"`
}

type richSection struct {
	ViewModel richViewModel `json:"view_model"`
}

type richViewModel struct {
	Primitive richPrimitive `json:"primitive"`
	TypeName  string        `json:"__typename"`
}

type richPrimitive struct {
	TypeName       string   `json:"__typename"`
	Payload        string   `json:"payload"`
	TrustedSources []string `json:"trusted_sources"`
}

// truncateRunes caps s to max runes (byte slicing would split multi-byte
// characters).
func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max])
}

// BuildRichHTML assembles the bot-forwarded rich-HTML message: the raw HTML
// rides a GenAIaeacdsnwHtmlPrimitive inside the unifiedResponse JSON, whose
// bytes are stored directly in the proto data field (bytes on the wire,
// base64 appears only in JSON serializers of that field - one serialization,
// never re-encoded). Source v1 wire contract; device render QA pending.
// title becomes the bot disclaimer text (<= 120 runes) and fallbackText the
// always-shown text submessage (the grace for clients that cannot render
// rich HTML). Errors on empty HTML or size overrun.
func BuildRichHTML(html, title, fallbackText string) (*waE2E.Message, error) {
	if strings.TrimSpace(html) == "" {
		return nil, errors.New("richhtml: html is required")
	}
	if len(html) > MaxHTMLBytes {
		return nil, fmt.Errorf("richhtml: payload too large (%d bytes, max %d)", len(html), MaxHTMLBytes)
	}
	responseID, err := generateID()
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(richResponse{
		ResponseID: responseID,
		Sections: []richSection{{
			ViewModel: richViewModel{
				Primitive: richPrimitive{
					TypeName:       htmlPrimitiveType,
					Payload:        html,
					TrustedSources: []string{},
				},
				TypeName: singleLayoutViewModelType,
			},
		}},
	})
	if err != nil {
		return nil, fmt.Errorf("richhtml: unified response: %w", err)
	}
	messageText := fallbackText
	if strings.TrimSpace(messageText) == "" {
		messageText = "game"
	}
	messageText = truncateRunes(messageText, 400)
	disclaimer := truncateRunes(title, 120)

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
