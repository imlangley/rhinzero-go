package wa

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/jpeg"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"go.mau.fi/whatsmeow"
	wabinary "go.mau.fi/whatsmeow/binary"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// A device-suffixed recipient (common for inbound DM senders) must reach the
// wire as a plain user JID; whatsmeow rejects the AD form for messages.
func TestSendProtoStripsDeviceFromRecipient(t *testing.T) {
	var got types.JID
	s := &Sender{send: func(_ context.Context, to types.JID, _ *waE2E.Message, _ *whatsmeow.SendRequestExtra) (SendResult, error) {
		got = to
		return SendResult{ID: "msg"}, nil
	}}
	to := types.JID{User: "62811", Server: types.DefaultUserServer, Device: 7}
	if _, err := s.SendProto(context.Background(), to, &waE2E.Message{Conversation: proto.String("hi")}, nil); err != nil {
		t.Fatal(err)
	}
	if got.Device != 0 || got.User != to.User || got.Server != to.Server {
		t.Fatalf("seam recipient = %+v, want non-AD %s", got, to.ToNonAD())
	}
}

// The reply ContextInfo must carry stanzaId + participant (v1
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

// TestReplyContextInfoStripsQuotedContext proves the quote never re-embeds the
// original message's ContextInfo/MessageContextInfo: copying a mention list,
// group mentions or status context is a local defect that can re-notify members
// or skew quote attribution on some clients (the exact on-device cause is
// unverified). Real content survives, the outgoing mention list stays empty, and
// the inbound proto is never mutated.
func TestReplyContextInfoStripsQuotedContext(t *testing.T) {
	leaf := &waE2E.Message{
		MessageContextInfo: &waE2E.MessageContextInfo{},
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String("pesan asli"),
			ContextInfo: &waE2E.ContextInfo{
				StanzaID:     proto.String("ORIG"),
				RemoteJID:    proto.String("status@broadcast"),
				MentionedJID: []string{"628111@s.whatsapp.net"},
				GroupMentions: []*waE2E.GroupMention{{
					GroupJID: proto.String("120363021212121212@g.us"),
				}},
			},
		},
	}
	ci := replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MSG-5", Participant: "30168034869324@lid", Quoted: leaf})
	if got := ci.GetMentionedJID(); len(got) != 0 {
		t.Fatalf("outgoing mentions = %v, want empty without an explicit mention", got)
	}
	if ci.GetParticipant() != "30168034869324@lid" {
		t.Fatalf("participant = %q, want the wire sender", ci.GetParticipant())
	}
	q := ci.GetQuotedMessage()
	if q == leaf {
		t.Fatal("quote aliases the inbound leaf")
	}
	if q.GetMessageContextInfo() != nil {
		t.Fatal("quoted MessageContextInfo not stripped")
	}
	if q.GetExtendedTextMessage().GetContextInfo() != nil {
		t.Fatal("quoted ContextInfo not stripped")
	}
	if q.GetExtendedTextMessage().GetText() != "pesan asli" {
		t.Fatalf("quoted text = %q, want the original content", q.GetExtendedTextMessage().GetText())
	}
	if leaf.GetExtendedTextMessage().GetContextInfo() == nil {
		t.Fatal("inbound leaf was mutated")
	}
}

// TestReplyContextInfoStripsWrappedQuotedContext covers a wrapper chain
// (ephemeral -> image): media and caption survive, the inner ContextInfo does not.
func TestReplyContextInfoStripsWrappedQuotedContext(t *testing.T) {
	leaf := &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{
			Caption:     proto.String("foto"),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"628111@s.whatsapp.net"}},
		},
	}}}
	ci := replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MSG-6", Quoted: leaf})
	img := ci.GetQuotedMessage().GetEphemeralMessage().GetMessage().GetImageMessage()
	if img == nil || img.GetCaption() != "foto" {
		t.Fatalf("quoted image = %+v, want the caption preserved", img)
	}
	if img.GetContextInfo() != nil {
		t.Fatal("wrapped ContextInfo not stripped")
	}
}

// TestReplyContextInfoStripsGeneratedContexts proves the sanitizer is a
// descriptor walk, not a hand-maintained type table: leaves the earlier list
// missed (interactive, contacts array, template) and an unlisted wrapper
// (bot invoke) lose their ContextInfo while their content survives and the
// inbound proto stays untouched.
func TestReplyContextInfoStripsGeneratedContexts(t *testing.T) {
	mention := []string{"628111@s.whatsapp.net"}
	cases := []struct {
		name string
		leaf *waE2E.Message
		ok   func(*waE2E.Message) bool
	}{
		{"interactive", &waE2E.Message{InteractiveMessage: &waE2E.InteractiveMessage{
			Body:        &waE2E.InteractiveMessage_Body{Text: proto.String("pilih")},
			ContextInfo: &waE2E.ContextInfo{MentionedJID: mention},
		}}, func(m *waE2E.Message) bool {
			im := m.GetInteractiveMessage()
			return im != nil && im.GetBody().GetText() == "pilih" && im.GetContextInfo() == nil
		}},
		{"contacts array", &waE2E.Message{ContactsArrayMessage: &waE2E.ContactsArrayMessage{
			DisplayName: proto.String("dua kontak"),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: mention},
		}}, func(m *waE2E.Message) bool {
			cm := m.GetContactsArrayMessage()
			return cm != nil && cm.GetDisplayName() == "dua kontak" && cm.GetContextInfo() == nil
		}},
		{"template", &waE2E.Message{TemplateMessage: &waE2E.TemplateMessage{
			TemplateID:  proto.String("tpl"),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: mention},
		}}, func(m *waE2E.Message) bool {
			tm := m.GetTemplateMessage()
			return tm != nil && tm.GetTemplateID() == "tpl" && tm.GetContextInfo() == nil
		}},
		{"bot invoke wrapper", &waE2E.Message{BotInvokeMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text:        proto.String("dibungkus"),
				ContextInfo: &waE2E.ContextInfo{MentionedJID: mention},
			},
		}}}, func(m *waE2E.Message) bool {
			et := m.GetBotInvokeMessage().GetMessage().GetExtendedTextMessage()
			return et != nil && et.GetText() == "dibungkus" && et.GetContextInfo() == nil
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := proto.Clone(tc.leaf)
			ci := replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MSG-8", Quoted: tc.leaf})
			if q := ci.GetQuotedMessage(); !tc.ok(q) {
				t.Fatalf("quoted leaf = %v, want content kept and ContextInfo stripped", q)
			}
			if !proto.Equal(before, tc.leaf) {
				t.Fatal("inbound leaf was mutated")
			}
		})
	}
}

// TestReplyContextInfoFailsClosedPastDepth proves the cap counts protobuf tree
// nodes, not wrapper levels: one wrapper is Message -> FutureProofMessage ->
// Message (two nodes), so the deepest sanitizable chain puts the leaf's
// ExtendedTextMessage at maxQuotedContextDepth-1 (an odd depth) and the next
// wrapper jumps past the cap. The crossing quote is dropped to the empty
// placeholder, so an original mention list can never ride the quote at any depth.
func TestReplyContextInfoFailsClosedPastDepth(t *testing.T) {
	leaf := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("dalam"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"628111@s.whatsapp.net"}},
	}}
	wrap := func(inner *waE2E.Message, levels int) *waE2E.Message {
		for i := 0; i < levels; i++ {
			inner = &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: inner}}
		}
		return inner
	}

	// levels wrappers put the content Message at 2*levels and its
	// ExtendedTextMessage at 2*levels+1; this is the deepest one that fits.
	levels := (maxQuotedContextDepth - 1) / 2
	atCap := wrap(leaf, levels)
	ci := replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MSG-7", Quoted: atCap})
	m := ci.GetQuotedMessage()
	for i := 0; i < levels; i++ {
		m = m.GetEphemeralMessage().GetMessage()
	}
	if et := m.GetExtendedTextMessage(); et == nil || et.GetText() != "dalam" || et.GetContextInfo() != nil {
		t.Fatalf("quote at the depth cap = %v, want content kept and context stripped", m)
	}

	past := wrap(leaf, levels+1)
	ci = replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MSG-9", Quoted: past})
	if q := ci.GetQuotedMessage(); q.GetConversation() != "" || q.GetExtendedTextMessage() != nil || q.GetEphemeralMessage() != nil {
		t.Fatalf("quote past the depth cap = %v, want the empty placeholder", q)
	}
	// The wire form must carry no residual mention either.
	if raw, err := proto.Marshal(ci.GetQuotedMessage()); err != nil || bytes.Contains(raw, []byte("628111")) {
		t.Fatalf("deep quote still carries the mention: %v (err %v)", raw, err)
	}
	if leaf.GetExtendedTextMessage().GetContextInfo() == nil {
		t.Fatal("inbound leaf was mutated")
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

// TestBuildMediaMessageDocumentThumbnail proves the optional raw JPEG preview
// lands on DocumentMessage.JPEGThumbnail and stays nil when unset.
func TestBuildMediaMessageDocumentThumbnail(t *testing.T) {
	thumb := jpegThumbnailFixture(t)
	doc := buildMediaMessage(MediaSpec{
		Kind: MediaKindDocument, MimeType: "application/pdf", FileName: "Rhinzero Menu.pdf",
		Caption: "menu", JPEGThumbnail: thumb,
	}, whatsmeow.UploadResponse{})
	if !bytes.Equal(doc.GetDocumentMessage().GetJPEGThumbnail(), thumb) {
		t.Fatalf("document thumbnail = %x, want %x", doc.GetDocumentMessage().GetJPEGThumbnail(), thumb)
	}
	bare := buildMediaMessage(MediaSpec{Kind: MediaKindDocument, MimeType: "application/pdf", FileName: "x.pdf"}, whatsmeow.UploadResponse{})
	if bare.GetDocumentMessage().GetJPEGThumbnail() != nil {
		t.Fatal("unset document thumbnail must stay nil")
	}
}

// jpegThumbnailFixture returns a small, real JPEG the decoder accepts.
func jpegThumbnailFixture(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestPrepareMediaThumbnailValidation proves an image/video/document thumbnail
// is a bounded, fully-decoded JPEG validated BEFORE the upload: a payload
// truncated after a valid header, and a malformed one with a correct SOI
// prefix, are both rejected; a real JPEG passes; sticker/audio stay
// thumbnail-free.
func TestPrepareMediaThumbnailValidation(t *testing.T) {
	valid := jpegThumbnailFixture(t)
	truncated := valid[:len(valid)-1] // DecodeConfig succeeds, full decode fails
	doc := []byte("%PDF-1.4\n")
	cases := []struct {
		name    string
		kind    MediaKind
		data    []byte
		mime    string
		file    string
		thumb   []byte
		wantErr bool
	}{
		{name: "none", kind: MediaKindDocument, data: doc, mime: "application/pdf", file: "Rhinzero Menu.pdf"},
		{name: "real jpeg", kind: MediaKindDocument, data: doc, mime: "application/pdf", file: "Rhinzero Menu.pdf", thumb: valid},
		{name: "image", kind: MediaKindImage, data: pngFixture(t), mime: "image/png", thumb: valid},
		{name: "video", kind: MediaKindVideo, data: []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"), mime: "video/mp4", thumb: valid},
		{name: "truncated after valid header", kind: MediaKindDocument, data: doc, mime: "application/pdf", file: "Rhinzero Menu.pdf", thumb: truncated, wantErr: true},
		{name: "malformed with soi prefix", kind: MediaKindDocument, data: doc, mime: "application/pdf", file: "Rhinzero Menu.pdf", thumb: []byte{0xff, 0xd8, 0xff, 0}, wantErr: true},
		{name: "oversize", kind: MediaKindDocument, data: doc, mime: "application/pdf", file: "Rhinzero Menu.pdf", thumb: append([]byte{0xff, 0xd8, 0xff}, make([]byte, maxThumbnailBytes)...), wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := &fakeUpload{resp: whatsmeow.UploadResponse{FileLength: 9}}
			_, err := prepareMedia(context.Background(), MediaSpec{
				Kind: tc.kind, Data: tc.data, MimeType: tc.mime,
				FileName: tc.file, JPEGThumbnail: tc.thumb,
			}, up.fn)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tc.wantErr)
			}
			if tc.wantErr && up.calls != 0 {
				t.Fatalf("upload ran %d times before rejecting the thumbnail", up.calls)
			}
		})
	}

	for _, kind := range []MediaKind{MediaKindSticker, MediaKindAudio} {
		up := &fakeUpload{}
		if _, err := prepareMedia(context.Background(), MediaSpec{
			Kind: kind, Data: []byte("x"), JPEGThumbnail: valid,
		}, up.fn); err == nil {
			t.Fatalf("%s thumbnail must be rejected", kind)
		}
		if up.calls != 0 {
			t.Fatalf("%s uploaded before rejecting the thumbnail", kind)
		}
	}
}

// opusFixture is real FFmpeg libopus output: 200 ms mono silence.
func opusFixture(t *testing.T) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString("T2dnUwACAAAAAAAAAAAIAMO1AAAAAH2I3G4BE09wdXNIZWFkAQE4AYC7AAAAAABPZ2dTAAAAAAAAAAAAAAgAw7UBAAAAjA56LQE9T3B1c1RhZ3MMAAAATGF2ZjYzLjcuMTAwAQAAAB0AAABlbmNvZGVyPUxhdmM2My4xNS4xMDAgbGlib3B1c09nZ1MABLgmAAAAAAAACADDtQIAAACQDYSTCwMDAwMDAwMDAwMD+P/++P/++P/++P/++P/++P/++P/++P/++P/++P/++P/++P/+")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestWaveformFromOpusProduces64Bars(t *testing.T) {
	if !ffmpeg.NewRunner().Available() {
		t.Skip("ffmpeg not available")
	}
	if bars := WaveformFromOpus(context.Background(), opusFixture(t)); len(bars) != waveformBars {
		t.Fatalf("bars = %d, want %d", len(bars), waveformBars)
	}
}

func TestWaveformFromOpusBestEffortNil(t *testing.T) {
	if got := WaveformFromOpus(context.Background(), []byte("not opus")); got != nil {
		t.Fatalf("non-opus waveform = %x, want nil", got)
	}
	corrupt := append([]byte("OggS\x00"), make([]byte, 32)...)
	corrupt = append(corrupt, []byte("OpusHead")...)
	corrupt = append(corrupt, bytes.Repeat([]byte{0xFF}, 64)...)
	if got := WaveformFromOpus(context.Background(), corrupt); got != nil {
		t.Fatalf("corrupt opus waveform = %x, want nil", got)
	}
}

func TestPTTWaveformProtoRoundTrip(t *testing.T) {
	wf := make([]byte, waveformBars)
	for i := range wf {
		wf[i] = byte(i)
	}
	msg := buildMediaMessage(MediaSpec{
		Kind: MediaKindAudio, MimeType: "audio/ogg; codecs=opus", PTT: true, Waveform: wf,
	}, whatsmeow.UploadResponse{})
	wire, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var decoded waE2E.Message
	if err := proto.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	am := decoded.GetAudioMessage()
	if !am.GetPTT() || !bytes.Equal(am.GetWaveform(), wf) {
		t.Fatalf("waveform roundtrip = %x, want %x", am.GetWaveform(), wf)
	}
}

func TestNonPTTWaveformNotSerialized(t *testing.T) {
	am := buildMediaMessage(MediaSpec{
		Kind: MediaKindAudio, MimeType: "audio/mpeg", Waveform: make([]byte, waveformBars),
	}, whatsmeow.UploadResponse{}).GetAudioMessage()
	if am.GetPTT() || am.GetWaveform() != nil {
		t.Fatalf("non-PTT audio ptt=%v waveform=%x", am.GetPTT(), am.GetWaveform())
	}
}

func TestPTTWaveformValidation(t *testing.T) {
	up := &fakeUpload{}
	_, err := prepareMedia(context.Background(), MediaSpec{
		Kind: MediaKindAudio, Data: opusFixture(t), MimeType: "audio/ogg; codecs=opus",
		PTT: true, Waveform: make([]byte, 10),
	}, up.fn)
	if err == nil || up.calls != 0 {
		t.Fatalf("malformed waveform accepted: err=%v uploads=%d", err, up.calls)
	}
	msg, err := prepareMedia(context.Background(), MediaSpec{
		Kind: MediaKindAudio, Data: opusFixture(t), MimeType: "audio/ogg; codecs=opus", PTT: true,
	}, up.fn)
	if err != nil {
		t.Fatal(err)
	}
	if msg.GetAudioMessage().GetWaveform() != nil {
		t.Fatal("nil waveform was serialized")
	}
}

// TestRouteOversizeMediaBoundaries pins the inline→document routing: at the
// inline cap the kind is untouched, one byte over becomes a document up to the
// buffered document cap, and beyond that the numeric error names both limits.
// The size argument keeps the 200 MB boundary test allocation-free.
func TestRouteOversizeMediaBoundaries(t *testing.T) {
	img := pngFixture(t)
	opus := opusFixture(t)
	quote := ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "Q1", Participant: "628111@s.whatsapp.net"}

	if got, err := routeOversizeMedia(MediaSpec{Kind: MediaKindImage, Data: img}, maxInlineImageAudioBytes); err != nil || got.Kind != MediaKindImage {
		t.Fatalf("at inline cap = %+v, %v; want image untouched", got, err)
	}
	got, err := routeOversizeMedia(MediaSpec{
		Kind: MediaKindImage, Data: img, MimeType: "image/png", Caption: "cap", Quote: &quote,
	}, maxInlineImageAudioBytes+1)
	if err != nil || got.Kind != MediaKindDocument {
		t.Fatalf("image over cap = %+v, %v; want document", got, err)
	}
	if got.FileName != "image.png" || got.MimeType != "image/png" || got.Caption != "cap" || got.Quote != &quote {
		t.Fatalf("image document = %+v; want synthesized name + kept mime/caption/quote", got)
	}

	got, err = routeOversizeMedia(MediaSpec{
		Kind: MediaKindVideo, Data: []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"),
		MimeType: "video/mp4", GifPlayback: true,
	}, maxInlineVideoBytes+1)
	if err != nil || got.Kind != MediaKindDocument || got.FileName != "video.mp4" || got.GifPlayback {
		t.Fatalf("gif over cap = %+v, %v; want a plain mp4 document", got, err)
	}

	got, err = routeOversizeMedia(MediaSpec{
		Kind: MediaKindAudio, Data: opus, MimeType: "audio/ogg; codecs=opus", PTT: true, Waveform: make([]byte, waveformBars),
	}, maxInlineImageAudioBytes+1)
	if err != nil || got.Kind != MediaKindDocument || got.FileName != "audio.ogg" || got.MimeType != "audio/ogg" || got.PTT {
		t.Fatalf("ptt over cap = %+v, %v; want an ogg document", got, err)
	}

	if _, err := routeOversizeMedia(MediaSpec{Kind: MediaKindAudio, Data: []byte("ID3\x03\x00\x00\x00\x00\x00\x00"), PTT: true}, maxInlineImageAudioBytes+1); err == nil {
		t.Fatal("a relabelled voice note must not become a document")
	}
	if got, err := routeOversizeMedia(MediaSpec{Kind: MediaKindSticker, Data: img}, maxDocumentBytes+1); err != nil || got.Kind != MediaKindSticker {
		t.Fatalf("sticker = %+v, %v; want untouched", got, err)
	}
	if got, err := routeOversizeMedia(MediaSpec{Kind: MediaKindDocument, Data: img, FileName: "d.png"}, maxDocumentBytes); err != nil || got.Kind != MediaKindDocument {
		t.Fatalf("document at cap = %+v, %v; want untouched", got, err)
	}
	if _, err := routeOversizeMedia(MediaSpec{Kind: MediaKindImage, Data: img}, maxDocumentBytes+1); err == nil ||
		!strings.Contains(err.Error(), strconv.FormatInt(maxDocumentBytes+1, 10)) {
		t.Fatalf("over document cap err = %v, want numeric size", err)
	} else {
		var size *media.SizeError
		if !errors.As(err, &size) || size.Size != uint64(maxDocumentBytes+1) || size.Cap != maxDocumentBytes {
			t.Fatalf("over document cap err = %v, want typed media TooLarge with real numbers", err)
		}
	}
}

// TestPrepareMediaRoutesOversizePTTToDocument drives the whole buffered prepare
// with an over-cap Ogg/Opus payload (one zero-filled slice, no copy): it must
// upload MediaDocument and build a document leaf, never a PTT that WhatsApp
// would render as broken.
func TestPrepareMediaRoutesOversizePTTToDocument(t *testing.T) {
	size := maxInlineImageAudioBytes + 1
	data := make([]byte, size)
	copy(data, "OggS\x00")
	copy(data[28:], "OpusHead")
	quote := ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "Q1", Participant: "628111@s.whatsapp.net"}
	up := &fakeUpload{resp: whatsmeow.UploadResponse{URL: "https://media.example/d", DirectPath: "/d", FileLength: uint64(len(data))}}
	msg, err := prepareMedia(context.Background(), MediaSpec{
		Kind: MediaKindAudio, Data: data, PTT: true, Caption: "cap", Quote: &quote,
	}, up.fn)
	if err != nil {
		t.Fatalf("prepareMedia: %v", err)
	}
	if up.calls != 1 || up.appInfo != whatsmeow.MediaDocument {
		t.Fatalf("upload calls=%d appInfo=%v, want one MediaDocument", up.calls, up.appInfo)
	}
	dm := msg.GetDocumentMessage()
	if dm == nil || dm.GetFileName() != "audio.ogg" || dm.GetMimetype() != "audio/ogg" ||
		dm.GetCaption() != "cap" || dm.GetContextInfo().GetStanzaID() != "Q1" {
		t.Fatalf("document = %+v", dm)
	}
	if msg.GetAudioMessage() != nil {
		t.Fatal("over-cap PTT must not stay an audio message")
	}
}

// TestWALoggerOmitsRawNodeContents proves a whatsmeow warning that formats a
// protocol node cannot leak its attributes (names, URLs, ids) into the sink.
func TestWALoggerOmitsRawNodeContents(t *testing.T) {
	var buf bytes.Buffer
	l := &waLogger{log: slog.New(slog.NewTextHandler(&buf, nil))}
	node := &wabinary.Node{Tag: "message", Attrs: wabinary.Attrs{
		"name": "alice secret", "url": "https://example.test/private", "id": "ABCDEF123",
	}}
	l.Warnf("Node handling took 9s for %s", node)
	out := buf.String()
	for _, leaked := range []string{"alice secret", "example.test", "ABCDEF123"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("raw node leaked %q in %q", leaked, out)
		}
	}
	if !strings.Contains(out, "<message>") {
		t.Fatalf("node tag missing: %q", out)
	}
}

// TestReplyContextInfoKeepsQuotedText pins that a quote shows what the person
// wrote: the text is verbatim and keeps its own visible mentions so the client
// can draw names, the outgoing mention list stays empty (a quote is not mention
// permission), and the inbound leaf is never mutated.
func TestReplyContextInfoKeepsQuotedText(t *testing.T) {
	plain := &waE2E.Message{Conversation: proto.String("@628111@s.whatsapp.net halo")}
	ci := replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MQ-1", Quoted: plain})
	if got := ci.GetQuotedMessage().GetConversation(); got != "@628111@s.whatsapp.net halo" {
		t.Fatalf("plain quote = %q, want it verbatim", got)
	}
	if plain.GetConversation() != "@628111@s.whatsapp.net halo" {
		t.Fatal("inbound plain leaf was mutated")
	}

	leaf := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("hai @628111 dan @12345"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"628111@s.whatsapp.net", "12345@lid", "628999@s.whatsapp.net"}},
	}}
	before := proto.Clone(leaf)
	ci = replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MQ-2", Quoted: leaf})
	q := ci.GetQuotedMessage().GetExtendedTextMessage()
	if q.GetText() != "hai @628111 dan @12345" {
		t.Fatalf("extended quote = %q, want it verbatim", q.GetText())
	}
	// 628999 is tagged without being visible (hidetag): it must not travel.
	if got := strings.Join(q.GetContextInfo().GetMentionedJID(), ","); got != "628111@s.whatsapp.net,12345@lid" {
		t.Fatalf("quoted mentions = %q, want only the visible ones", got)
	}
	if got := ci.GetMentionedJID(); len(got) != 0 {
		t.Fatalf("outgoing mentions = %v, want empty", got)
	}
	if !proto.Equal(before, leaf) {
		t.Fatal("inbound extended leaf was mutated")
	}
}

// TestReplyContextInfoKeepsWrappedCaptionAndInteractiveText covers a wrapper
// caption and interactive body text.
func TestReplyContextInfoKeepsWrappedCaptionAndInteractiveText(t *testing.T) {
	image := &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{Caption: proto.String("foto @628111:2@s.whatsapp.net")},
	}}}
	ci := replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MQ-3", Quoted: image})
	if got := ci.GetQuotedMessage().GetEphemeralMessage().GetMessage().GetImageMessage().GetCaption(); got != "foto @628111:2@s.whatsapp.net" {
		t.Fatalf("wrapped caption = %q, want it verbatim", got)
	}

	interactive := &waE2E.Message{InteractiveMessage: &waE2E.InteractiveMessage{
		Body: &waE2E.InteractiveMessage_Body{Text: proto.String("@30168034869324 pilih")},
	}}
	ci = replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MQ-4", Quoted: interactive})
	if got := ci.GetQuotedMessage().GetInteractiveMessage().GetBody().GetText(); got != "@30168034869324 pilih" {
		t.Fatalf("interactive text = %q, want it verbatim", got)
	}
}

// TestReplyContextInfoStickerQuoteHasNoMention proves a sticker quote carries no
// text and no inherited mention: the sticker survives, its context does not.
func TestReplyContextInfoStickerQuoteHasNoMention(t *testing.T) {
	leaf := &waE2E.Message{StickerMessage: &waE2E.StickerMessage{
		Mimetype:    proto.String("image/webp"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"628111@s.whatsapp.net"}},
	}}
	ci := replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MQ-5", Quoted: leaf})
	q := ci.GetQuotedMessage().GetStickerMessage()
	if q == nil || q.GetMimetype() != "image/webp" {
		t.Fatalf("quoted sticker = %v, want the sticker kept", q)
	}
	if q.GetContextInfo() != nil {
		t.Fatal("quoted sticker kept its ContextInfo")
	}
	if raw, err := proto.Marshal(ci.GetQuotedMessage()); err != nil || bytes.Contains(raw, []byte("628111")) {
		t.Fatalf("quoted sticker still carries the mention: %v (err %v)", raw, err)
	}
}

// TestReplyContextInfoStripsParticipantDevice keeps the participant's wire
// namespace (@s.whatsapp.net vs @lid) while dropping a personal device suffix.
func TestReplyContextInfoStripsParticipantDevice(t *testing.T) {
	cases := []struct{ in, want string }{
		{"62811:14@s.whatsapp.net", "62811@s.whatsapp.net"},
		{"30168034869324:3@lid", "30168034869324@lid"},
		{"62811@s.whatsapp.net", "62811@s.whatsapp.net"},
	}
	for _, tc := range cases {
		ci := replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MQ-6", Participant: tc.in})
		if got := ci.GetParticipant(); got != tc.want {
			t.Errorf("participant %q = %q, want %q", tc.in, got, tc.want)
		}
	}
	fallback := replyContextInfo(ReplyKey{RemoteJID: "62811:9@s.whatsapp.net", ID: "MQ-7"})
	if got := fallback.GetParticipant(); got != "62811@s.whatsapp.net" {
		t.Errorf("participant fallback = %q, want device stripped", got)
	}
}

// TestReplyContextInfoKeepsNestedShortLID proves a leaf's mention list is
// matched against text nested below it, and only the mention list survives.
func TestReplyContextInfoKeepsNestedShortLID(t *testing.T) {
	leaf := &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
		InteractiveMessage: &waE2E.InteractiveMessage{
			Body:        &waE2E.InteractiveMessage_Body{Text: proto.String("halo @abc123")},
			ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"abc123@lid"}, RemoteJID: proto.String("status@broadcast")},
		},
	}}}
	ci := replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MQ-8", Quoted: leaf})
	im := ci.GetQuotedMessage().GetEphemeralMessage().GetMessage().GetInteractiveMessage()
	if im == nil || im.GetBody().GetText() != "halo @abc123" {
		t.Fatalf("nested short LID = %v, want it verbatim", im)
	}
	if want := (&waE2E.ContextInfo{MentionedJID: []string{"abc123@lid"}}); !proto.Equal(im.GetContextInfo(), want) {
		t.Fatalf("nested context = %v, want only the visible mention", im.GetContextInfo())
	}
}

// TestReplyContextInfoMentionMetadataDoesNotCrossSiblings proves one card's
// mention list never reaches a sibling card.
func TestReplyContextInfoMentionMetadataDoesNotCrossSiblings(t *testing.T) {
	leaf := &waE2E.Message{InteractiveMessage: &waE2E.InteractiveMessage{
		InteractiveMessage: &waE2E.InteractiveMessage_CarouselMessage_{
			CarouselMessage: &waE2E.InteractiveMessage_CarouselMessage{Cards: []*waE2E.InteractiveMessage{
				{
					Body:        &waE2E.InteractiveMessage_Body{Text: proto.String("kartu @6281")},
					ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"6281@s.whatsapp.net"}},
				},
				{
					Body: &waE2E.InteractiveMessage_Body{Text: proto.String("lain @6281")},
				},
			}},
		},
	}}
	ci := replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MQ-9", Quoted: leaf})
	cards := ci.GetQuotedMessage().GetInteractiveMessage().GetCarouselMessage().GetCards()
	if len(cards) != 2 {
		t.Fatalf("cards = %d, want 2", len(cards))
	}
	if got := cards[0].GetBody().GetText(); got != "kartu @6281" {
		t.Fatalf("first card = %q, want it verbatim", got)
	}
	if a, b := cards[0].GetContextInfo().GetMentionedJID(), cards[1].GetContextInfo(); len(a) != 1 || b != nil {
		t.Fatalf("card mentions = %v / %v, want the first card only", a, b)
	}
	if got := cards[1].GetBody().GetText(); got != "lain @6281" {
		t.Fatalf("second card = %q, want the sibling untouched", got)
	}
}

// TestReplyContextInfoKeepsLegacyTextFields covers buttons/template/list
// labels while their ids and structural fields stay intact.
func TestReplyContextInfoKeepsLegacyTextFields(t *testing.T) {
	buttons := &waE2E.Message{ButtonsMessage: &waE2E.ButtonsMessage{
		ContentText: proto.String("halo @628111"),
		FooterText:  proto.String("kaki @628111"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"628111@s.whatsapp.net"}},
		Buttons: []*waE2E.ButtonsMessage_Button{{
			ButtonID:   proto.String("btn-1"),
			ButtonText: &waE2E.ButtonsMessage_Button_ButtonText{DisplayText: proto.String("buka @628111")},
		}},
	}}
	ci := replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MQ-10", Quoted: buttons})
	bm := ci.GetQuotedMessage().GetButtonsMessage()
	if bm == nil {
		t.Fatal("quoted buttons message missing")
	}
	if bm.GetContentText() != "halo @628111" || bm.GetFooterText() != "kaki @628111" {
		t.Fatalf("buttons text = %q/%q, want it verbatim", bm.GetContentText(), bm.GetFooterText())
	}
	if b := bm.GetButtons(); len(b) != 1 || b[0].GetButtonID() != "btn-1" || b[0].GetButtonText().GetDisplayText() != "buka @628111" {
		t.Fatalf("button = %v, want id and label kept", b)
	}
	if got := bm.GetContextInfo().GetMentionedJID(); len(got) != 1 {
		t.Fatalf("buttons mentions = %v, want the visible one", got)
	}

	list := &waE2E.Message{ListMessage: &waE2E.ListMessage{
		Title:       proto.String("judul"),
		Description: proto.String("deskripsi @628111"),
		ButtonText:  proto.String("pilih @628111"),
		FooterText:  proto.String("kaki @628111"),
		Sections: []*waE2E.ListMessage_Section{{
			Title: proto.String("seksi"),
			Rows:  []*waE2E.ListMessage_Row{{Title: proto.String("baris"), Description: proto.String("baris @628111"), RowID: proto.String("row-1")}},
		}},
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"628111@s.whatsapp.net"}},
	}}
	ci = replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MQ-11", Quoted: list})
	lm := ci.GetQuotedMessage().GetListMessage()
	if lm == nil {
		t.Fatal("quoted list message missing")
	}
	if lm.GetTitle() != "judul" || lm.GetDescription() != "deskripsi @628111" || lm.GetButtonText() != "pilih @628111" || lm.GetFooterText() != "kaki @628111" {
		t.Fatalf("list text = %q/%q/%q/%q", lm.GetTitle(), lm.GetDescription(), lm.GetButtonText(), lm.GetFooterText())
	}
	if row := lm.GetSections()[0].GetRows()[0]; row.GetRowID() != "row-1" || row.GetTitle() != "baris" || row.GetDescription() != "baris @628111" {
		t.Fatalf("list row = %v, want it kept", row)
	}

	tpl := &waE2E.Message{TemplateMessage: &waE2E.TemplateMessage{
		TemplateID: proto.String("tpl-1"),
		HydratedTemplate: &waE2E.TemplateMessage_HydratedFourRowTemplate{
			HydratedContentText: proto.String("isi @628111"),
			HydratedFooterText:  proto.String("kaki @628111"),
			Title: &waE2E.TemplateMessage_HydratedFourRowTemplate_HydratedTitleText{
				HydratedTitleText: "judul @628111",
			},
		},
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"628111@s.whatsapp.net"}},
	}}
	ci = replyContextInfo(ReplyKey{RemoteJID: "120363021212121212@g.us", ID: "MQ-12", Quoted: tpl})
	tm := ci.GetQuotedMessage().GetTemplateMessage()
	if tm == nil || tm.GetTemplateID() != "tpl-1" {
		t.Fatalf("template = %v, want id kept", tm)
	}
	ht := tm.GetHydratedTemplate()
	if ht.GetHydratedContentText() != "isi @628111" || ht.GetHydratedFooterText() != "kaki @628111" || ht.GetHydratedTitleText() != "judul @628111" {
		t.Fatalf("template text = %q/%q/%q", ht.GetHydratedContentText(), ht.GetHydratedFooterText(), ht.GetHydratedTitleText())
	}
}
