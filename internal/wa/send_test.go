package wa

import (
	"testing"

	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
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

// TestReplyContextInfoCarriesQuotedLeaf proves a Resolved quote bubbles under the
// real original leaf, while a nil Quote keeps v1's empty placeholder bubble that
// is never mistaken for real content.
func TestReplyContextInfoCarriesQuotedLeaf(t *testing.T) {
	leaf := &waE2E.Message{Conversation: proto.String("pesan asli")}
	ci := replyContextInfo(ReplyKey{RemoteJID: "62811@s.whatsapp.net", ID: "MSG-3", Quoted: leaf})
	if ci.GetQuotedMessage().GetConversation() != "pesan asli" {
		t.Fatalf("quoted leaf = %q, want the resolved original", ci.GetQuotedMessage().GetConversation())
	}
	empty := replyContextInfo(ReplyKey{RemoteJID: "62811@s.whatsapp.net", ID: "MSG-4"})
	if empty.GetQuotedMessage().GetConversation() != "" {
		t.Fatalf("no-quote leaf = %q, want empty placeholder", empty.GetQuotedMessage().GetConversation())
	}
}

// TestBuildMediaMessageFields pins the typed-media projection: caption, file
// name, PTT, GifPlayback and the optional quote land on the right leaf, and a
// non-document kind never carries a file name.
func TestBuildMediaMessageFields(t *testing.T) {
	resp := whatsmeow.UploadResponse{URL: "https://mm", DirectPath: "/p", FileLength: 42, StreamingSidecar: []byte("real-upload-sidecar")}
	quote := &ReplyKey{RemoteJID: "62811@s.whatsapp.net", ID: "Q1", Participant: "62822@s.whatsapp.net"}

	audio := buildMediaMessage(MediaSpec{Kind: MediaKindAudio, MimeType: "audio/ogg; codecs=opus", PTT: true, Quote: quote}, resp)
	am := audio.GetAudioMessage()
	if !am.GetPTT() {
		t.Fatal("audio PTT flag not set")
	}
	if am.GetMimetype() != "audio/ogg; codecs=opus" {
		t.Fatalf("audio mime = %q", am.GetMimetype())
	}
	if am.GetContextInfo().GetStanzaID() != "Q1" || am.GetContextInfo().GetParticipant() != "62822@s.whatsapp.net" {
		t.Fatalf("audio quote = %+v, want the resolved quote", am.GetContextInfo())
	}

	video := buildMediaMessage(MediaSpec{Kind: MediaKindVideo, MimeType: "video/mp4", Caption: "cap", GifPlayback: true}, resp)
	vm := video.GetVideoMessage()
	if string(vm.GetStreamingSidecar()) != string(resp.StreamingSidecar) {
		t.Fatal("video dropped streaming sidecar from the upload response")
	}
	if !vm.GetGifPlayback() {
		t.Fatal("gif playback flag not set")
	}
	if vm.GetCaption() != "cap" || vm.GetMimetype() != "video/mp4" {
		t.Fatalf("video = %+v, want caption+mime", vm)
	}

	doc := buildMediaMessage(MediaSpec{Kind: MediaKindDocument, MimeType: "audio/mpeg", FileName: "song.mp3"}, resp)
	dm := doc.GetDocumentMessage()
	if dm.GetFileName() != "song.mp3" || dm.GetTitle() != "song.mp3" {
		t.Fatalf("document = %+v, want file name+title", dm)
	}

	// A quote is optional: a bare video carries no ContextInfo.
	bare := buildMediaMessage(MediaSpec{Kind: MediaKindVideo, MimeType: "video/mp4"}, resp)
	if bare.GetVideoMessage().GetContextInfo() != nil {
		t.Fatal("unquoted video must not carry a ContextInfo")
	}
	// An unknown kind yields no leaf rather than a wrong one.
	if buildMediaMessage(MediaSpec{Kind: "bogus"}, resp) != nil {
		t.Fatal("unknown media kind must produce no message")
	}
}

// TestReactionProtoIdentity proves the reaction key mirrors the target's real
// identity: fromMe reflects whether WE sent it (never a hardcoded false), and a
// foreign group target keeps its original sender as participant.
func TestReactionProtoIdentity(t *testing.T) {
	// Our own message: fromMe true, no participant.
	own := ReactionProto("👍", ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "M1", FromMe: true})
	k := own.GetReactionMessage().GetKey()
	if !k.GetFromMe() || k.GetID() != "M1" {
		t.Fatalf("own-target key = %+v, want fromMe true M1", k)
	}
	if k.GetParticipant() != "" {
		t.Fatalf("own-target participant = %q, want empty", k.GetParticipant())
	}

	// A foreign group message: fromMe false, participant = its sender.
	foreign := ReactionProto("❌", ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "M2", Participant: "628222@s.whatsapp.net"})
	fk := foreign.GetReactionMessage().GetKey()
	if fk.GetFromMe() || fk.GetParticipant() != "628222@s.whatsapp.net" {
		t.Fatalf("foreign-target key = %+v, want fromMe false + sender", fk)
	}
	if foreign.GetReactionMessage().GetText() != "❌" {
		t.Fatalf("emoji = %q, want ❌", foreign.GetReactionMessage().GetText())
	}
}
