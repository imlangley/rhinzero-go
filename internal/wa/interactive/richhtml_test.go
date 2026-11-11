package interactive

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	waAICommonDeprecated "go.mau.fi/whatsmeow/proto/waAICommonDeprecated"
	"google.golang.org/protobuf/proto"
)

// decodeUnifiedResponse extracts the unifiedResponse.data bytes - the JSON is
// the ONLY serialization there; no double base64/byte encoding.
func decodeUnifiedResponse(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unifiedResponse.data is not valid JSON: %v\nraw: %s", err, data)
	}
	return decoded
}

func TestBuildRichHTMLWireShape(t *testing.T) {
	msg, err := BuildRichHTML("<!DOCTYPE html><html><body>hi</body></html>", "Tic Tac Toe", "Tic Tac Toe")
	if err != nil {
		t.Fatalf("BuildRichHTML: %v", err)
	}
	mci := msg.GetMessageContextInfo()
	if mci == nil || mci.GetBotMetadata() == nil {
		t.Fatalf("missing messageContextInfo.botMetadata: %+v", msg)
	}
	bm := mci.GetBotMetadata()
	if bm.GetMessageDisclaimerText() != "Tic Tac Toe" {
		t.Fatalf("botMetadata.messageDisclaimerText = %q", bm.GetMessageDisclaimerText())
	}
	if len(bm.GetRichResponseSourcesMetadata().GetSources()) != 0 {
		t.Fatalf("richResponseSourcesMetadata.sources must be empty")
	}
	if mci.GetDeviceListMetadataVersion() != 2 {
		t.Fatalf("deviceListMetadataVersion = %d", mci.GetDeviceListMetadataVersion())
	}

	bfm := msg.GetBotForwardedMessage().GetMessage()
	if bfm == nil {
		t.Fatal("missing botForwardedMessage.message")
	}
	rrm := bfm.GetRichResponseMessage()
	if rrm == nil {
		t.Fatal("missing richResponseMessage")
	}
	if rrm.GetMessageType() != waAICommonDeprecated.AIRichResponseMessageType_AI_RICH_RESPONSE_TYPE_STANDARD {
		t.Fatalf("richResponseMessage.messageType = %v", rrm.GetMessageType())
	}
	subs := rrm.GetSubmessages()
	if len(subs) != 1 {
		t.Fatalf("submessages = %d, want 1", len(subs))
	}
	if subs[0].GetMessageType() != waAICommonDeprecated.AIRichResponseSubMessageType_AI_RICH_RESPONSE_TEXT {
		t.Fatalf("submessage messageType = %v", subs[0].GetMessageType())
	}
	if subs[0].GetMessageText() != "Tic Tac Toe" {
		t.Fatalf("submessage messageText = %q", subs[0].GetMessageText())
	}

	ci := rrm.GetContextInfo()
	if ci == nil || !ci.GetIsForwarded() || ci.GetForwardingScore() != 1 || ci.GetForwardOrigin() != 4 {
		t.Fatalf("contextInfo forward shape wrong: %+v", ci)
	}
	// Stanza claims a bot identity ("0@bot"), never a human one.
	if got := ci.GetForwardedAiBotMessageInfo().GetBotJID(); got != "0@bot" {
		t.Fatalf("forwardedAiBotMessageInfo.botJID = %q, want 0@bot", got)
	}
}

func TestBuildRichHTMLUnifiedResponsePayload(t *testing.T) {
	markup := "<!DOCTYPE html><title>T</title><p>aq\"ui' `test`</p>"
	msg, err := BuildRichHTML(markup, "2048", "2048")
	if err != nil {
		t.Fatalf("BuildRichHTML: %v", err)
	}
	ur := msg.GetBotForwardedMessage().GetMessage().GetRichResponseMessage().GetUnifiedResponse()
	if ur == nil || len(ur.GetData()) == 0 {
		t.Fatal("missing unifiedResponse.data")
	}
	payload := decodeUnifiedResponse(t, ur.GetData())

	sections, ok := payload["sections"].([]any)
	if !ok || len(sections) != 1 {
		t.Fatalf("sections = %#v, want exactly 1", payload["sections"])
	}
	section := sections[0].(map[string]any)
	vm := section["view_model"].(map[string]any)
	if vm["__typename"] != "GenAISingleLayoutViewModel" {
		t.Fatalf("view_model.__typename = %v", vm["__typename"])
	}
	prim := vm["primitive"].(map[string]any)
	if prim["__typename"] != "GenAIaeacdsnwHtmlPrimitive" {
		t.Fatalf("primitive.__typename = %v", prim["__typename"])
	}
	// Markup must round-trip byte-exact through the JSON payload.
	if prim["payload"] != markup {
		t.Fatalf("primitive.payload round-trip mismatch:\n got %q\nwant %q", prim["payload"], markup)
	}
	ts, ok := prim["trusted_sources"].([]any)
	if !ok || len(ts) != 0 {
		t.Fatalf("trusted_sources = %#v, want empty array", prim["trusted_sources"])
	}
	// response_id: v1 randomUUID shape + real v4 version/variant bits.
	responseID, _ := payload["response_id"].(string)
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).
		MatchString(responseID) {
		t.Fatalf("response_id is not a v4 UUID: %q", responseID)
	}
}

func TestBuildRichHTMLProtoMarshalRoundTrip(t *testing.T) {
	msg, err := BuildRichHTML("<p>x</p>", "Catur", "Catur")
	if err != nil {
		t.Fatalf("BuildRichHTML: %v", err)
	}
	wire, err := proto.Marshal(msg)
	if err != nil {
		t.Fatalf("proto.Marshal: %v", err)
	}
	msg2 := msg.ProtoReflect().New().Interface()
	if err := proto.Unmarshal(wire, msg2); err != nil {
		t.Fatalf("proto.Unmarshal: %v", err)
	}
	if !proto.Equal(msg, msg2) {
		t.Fatal("proto round-trip changed the message")
	}
}

func TestBuildRichHTMLTruncatesByRunes(t *testing.T) {
	// Multi-byte runes must not be split: 150 runes of "é" (2 bytes each)
	// become exactly 120 intact runes, never a broken sequence.
	longTitle := strings.Repeat("é", 150)
	msg, err := BuildRichHTML("<p>y</p>", longTitle, longTitle)
	if err != nil {
		t.Fatalf("BuildRichHTML: %v", err)
	}
	disclaimer := msg.GetMessageContextInfo().GetBotMetadata().GetMessageDisclaimerText()
	if got := len([]rune(disclaimer)); got != 120 {
		t.Fatalf("disclaimer runes = %d, want 120", got)
	}
	if !strings.HasPrefix(longTitle, disclaimer) {
		t.Fatal("disclaimer is not a rune prefix of the title (split multi-byte rune)")
	}
	sub := msg.GetBotForwardedMessage().GetMessage().GetRichResponseMessage().GetSubmessages()[0]
	if got := len([]rune(sub.GetMessageText())); got > 400 {
		t.Fatalf("fallback text runes = %v, max 400", got)
	}
	// ASCII cap still lands exactly on 120.
	ascii := strings.Repeat("x", 300)
	msg2, err := BuildRichHTML("<p>y</p>", ascii, "")
	if err != nil {
		t.Fatalf("BuildRichHTML: %v", err)
	}
	if got := msg2.GetMessageContextInfo().GetBotMetadata().GetMessageDisclaimerText(); len(got) != 120 {
		t.Fatalf("ascii disclaimer len = %d, want 120", len(got))
	}
}

func TestBuildRichHTMLEmptyHTMLRejected(t *testing.T) {
	for _, html := range []string{"", "   ", "\n\t"} {
		if msg, err := BuildRichHTML(html, "t", "f"); err == nil {
			t.Fatalf("BuildRichHTML(%q) = %+v, want error", html, msg)
		}
	}
}

func TestBuildRichHTMLSizeCap(t *testing.T) {
	big := strings.Repeat("a", 900_001)
	if msg, err := BuildRichHTML(big, "t", "f"); err == nil {
		t.Fatalf("BuildRichHTML(900k+1) = %+v, want size error", msg)
	}
	// Exactly at cap is fine and stays valid UTF-8 through the JSON encode.
	msg, err := BuildRichHTML(strings.Repeat("a", 900_000), "t", "f")
	if err != nil {
		t.Fatalf("BuildRichHTML(900k): %v", err)
	}
	if !json.Valid(msg.GetBotForwardedMessage().GetMessage().GetRichResponseMessage().GetUnifiedResponse().GetData()) {
		t.Fatal("unifiedResponse.data is not valid JSON at the size cap")
	}
}

func TestBuildRichHTMLFallbackDefaults(t *testing.T) {
	msg, err := BuildRichHTML("<p>z</p>", "", "")
	if err != nil {
		t.Fatalf("BuildRichHTML: %v", err)
	}
	sub := msg.GetBotForwardedMessage().GetMessage().GetRichResponseMessage().GetSubmessages()[0]
	if sub.GetMessageText() != "game" {
		t.Fatalf("default fallback = %q, want %q", sub.GetMessageText(), "game")
	}
}
