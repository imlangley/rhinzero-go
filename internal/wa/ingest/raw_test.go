package ingest

import (
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// TestNormalizePopulatesRaw checks that Envelope.Raw always holds the attached
// media leaf (the download path), including through an edited-media frame,
// and that quoted media keeps its own RawQuoted untouched.
func TestNormalizePopulatesRaw(t *testing.T) {
	leaf := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Caption:    ptrStr(".sticker"),
		Mimetype:   ptrStr("image/jpeg"),
		FileLength: ptrU64(10),
	}}

	// Attached image, plain.
	env, decision, _ := Normalize(msgEvent(userJID("628123456789"), userJID("628123456789"), false, leaf), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %v, want next", decision)
	}
	if env.Raw != leaf {
		t.Errorf("env.Raw = %v, want the attached image leaf", env.Raw)
	}
	if env.Media.Kind != MediaImage {
		t.Errorf("env.Media.Kind = %v, want MediaImage", env.Media.Kind)
	}

	// Edited image frame: Raw must track the edited payload, not the wrapper.
	edited := &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type:          waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(),
		EditedMessage: leaf,
	}}
	env, decision, _ = Normalize(msgEvent(userJID("628123456789"), userJID("628123456789"), false, edited), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("edited decision = %v, want next", decision)
	}
	if env.Raw != leaf {
		t.Errorf("edited env.Raw = %v, want the edited image leaf", env.Raw)
	}

	// Quoted media: Raw is the attached (text) leaf; RawQuoted stays the quote.
	quotedImg := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: ptrStr("image/jpeg")}}
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: ptrStr(".sticker"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:      ptrStr("QM1"),
			Participant:   ptrStr("628123456789@s.whatsapp.net"),
			QuotedMessage: quotedImg,
		},
	}}
	env, decision, _ = Normalize(msgEvent(userJID("628123456789"), userJID("628123456789"), false, msg), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("quoted decision = %v, want next", decision)
	}
	if env.Quoted == nil || env.Quoted.RawQuoted != quotedImg {
		t.Errorf("Quoted.RawQuoted = %v, want the quoted image", env.Quoted)
	}
	if env.Quoted.Media.Kind != MediaImage {
		t.Errorf("Quoted.Media.Kind = %v, want MediaImage", env.Quoted.Media.Kind)
	}
	if env.Raw == nil || env.Raw.GetImageMessage() != nil {
		t.Errorf("env.Raw = %v, want the attached text leaf, not the quote", env.Raw)
	}
}
