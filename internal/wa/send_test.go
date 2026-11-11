package wa

import (
	"testing"
)

// SendReply must build a quotable ContextInfo: stanzaId + participant (v1
// messageBuilders.js buildContextInfo). A missing participant makes WhatsApp
// render an empty quote bubble.
func TestReplyContextInfo(t *testing.T) {
	ci := replyContextInfo(ReplyKey{RemoteJID: "62811@s.whatsapp.net", ID: "MSG-1", Participant: "62822@s.whatsapp.net"})
	if ci.GetStanzaID() != "MSG-1" {
		t.Fatalf("stanzaId = %q, want MSG-1", ci.GetStanzaID())
	}
	if ci.GetParticipant() != "62822@s.whatsapp.net" {
		t.Fatalf("participant = %q, want the quoted sender", ci.GetParticipant())
	}
	if ci.GetQuotedMessage() == nil {
		t.Fatal("quotedMessage missing")
	}

	// v1: participant: quoted.key?.participant || quoted.key?.remoteJid
	fallback := replyContextInfo(ReplyKey{RemoteJID: "62811@s.whatsapp.net", ID: "MSG-2"})
	if fallback.GetParticipant() != "62811@s.whatsapp.net" {
		t.Fatalf("participant fallback = %q, want remoteJid", fallback.GetParticipant())
	}
}
