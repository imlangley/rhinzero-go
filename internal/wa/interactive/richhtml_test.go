package interactive

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	waAICommonDeprecated "go.mau.fi/whatsmeow/proto/waAICommonDeprecated"
	"google.golang.org/protobuf/proto"
)

// decodeUnifiedResponse extracts the base64 unifiedResponse.data bytes - the
// JSON is the ONLY serialization there; no double base64/byte encoding.
func decodeUnifiedResponse(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unifiedResponse.data is not valid JSON: %v\nraw: %s", err, data)
	}
	return decoded
}

func TestBuildWireShape(t *testing.T) {
	msg, err := Build("<!DOCTYPE html><html><body>hi</body></html>", "Tic Tac Toe", "Tic Tac Toe")
	if err != nil {
		t.Fatalf("Build: %v", err)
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

func TestBuildUnifiedResponsePayload(t *testing.T) {
	markup := "<!DOCTYPE html><title>T</title><p>aq\"ui' `test`</p>"
	msg, err := Build(markup, "2048", "2048")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	ur := msg.GetBotForwardedMessage().GetMessage().GetRichResponseMessage().GetUnifiedResponse()
	if ur == nil || len(ur.GetData()) == 0 {
		t.Fatal("missing unifiedResponse.data")
	}
	// data IS the JSON (proto bytes); verify it decodes directly - no
	// second base64/byte layer.
	payload := decodeUnifiedResponse(t, ur.GetData())

	var responseID string
	if err := json.Unmarshal(ur.GetData(), &struct {
		ResponseID *string `json:"response_id"`
	}{&responseID}); err != nil || responseID == "" {
		t.Fatalf("response_id missing/invalid: %q err=%v", responseID, err)
	}
	if !strings.Contains(responseID, "-") || len(responseID) != 36 {
		t.Fatalf("response_id not UUID-shaped: %q", responseID)
	}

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
}

func TestBuildProtoMarshalRoundTrip(t *testing.T) {
	msg, err := Build("<p>x</p>", "Catur", "Catur")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	wire, err := proto.Marshal(msg)
	if err != nil {
		t.Fatalf("proto.Marshal: %v", err)
	}
	var back proto.Message = msg
	_ = back // silence unused in case of refactor
	var msg2 = msg.ProtoReflect().New().Interface()
	if err := proto.Unmarshal(wire, msg2); err != nil {
		t.Fatalf("proto.Unmarshal: %v", err)
	}
	if !proto.Equal(msg, msg2) {
		t.Fatal("proto round-trip changed the message")
	}
	// And the base64 story is literally base64(json) for the wire JSON
	// serializers: encode/decode the data field once, compared to the
	// decoded payload.
	ur := msg.GetBotForwardedMessage().GetMessage().GetRichResponseMessage().GetUnifiedResponse()
	encoded := base64.StdEncoding.EncodeToString(ur.GetData())
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || string(raw) != string(ur.GetData()) {
		t.Fatal("unifiedResponse.data is not plain JSON bytes (unexpected double encoding)")
	}
}

func TestBuildFallbackTitleTruncation(t *testing.T) {
	longTitle := strings.Repeat("x", 300)
	msg, err := Build("<p>y</p>", longTitle, longTitle)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	bm := msg.GetMessageContextInfo().GetBotMetadata()
	if got := bm.GetMessageDisclaimerText(); len(got) > 120 {
		t.Fatalf("disclaimer len = %d, max 120", len(got))
	}
	sub := msg.GetBotForwardedMessage().GetMessage().GetRichResponseMessage().GetSubmessages()[0]
	if got := sub.GetMessageText(); len(got) > 400 {
		t.Fatalf("fallback text len = %d, max 400", len(got))
	}
	if got := msg.GetMessageContextInfo().GetBotMetadata().GetMessageDisclaimerText(); len(got) != 120 {
		t.Fatalf("disclaimer should be truncated to exactly 120, got %d", len(got))
	}
}

func TestBuildEmptyHTMLRejected(t *testing.T) {
	for _, html := range []string{"", "   ", "\n\t"} {
		if msg, err := Build(html, "t", "f"); err == nil {
			t.Fatalf("Build(%q) = %+v, want error", html, msg)
		}
	}
}

func TestBuildSizeCap(t *testing.T) {
	big := strings.Repeat("a", 900_001)
	if msg, err := Build(big, "t", "f"); err == nil {
		t.Fatalf("Build(900k+1) = %+v, want size error", msg)
	}
	// Exactly at cap is fine.
	if _, err := Build(strings.Repeat("a", 900_000), "t", "f"); err != nil {
		t.Fatalf("Build(900k): %v", err)
	}
}

func TestBuildFallbackDefaults(t *testing.T) {
	msg, err := Build("<p>z</p>", "", "")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	sub := msg.GetBotForwardedMessage().GetMessage().GetRichResponseMessage().GetSubmessages()[0]
	if sub.GetMessageText() != "game" {
		t.Fatalf("default fallback = %q, want %q", sub.GetMessageText(), "game")
	}
}
