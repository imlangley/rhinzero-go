package commands

// ios_quote_test.go — reply-sourced .qc/.iqc: an empty text with a quoted
// message renders that message as the bubble content; no text and no quote is
// still a usage miss. The quoted speaker's name comes from trusted local state
// (stanza-proven self pair, stored profile, live contact/LID store), never from
// the requester's name or JID digits.

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	ffmpeg "github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// localNameMedia is the live-adapter seam for tests: the same fakeMedia plus a
// per-JID local display-name table.
type localNameMedia struct {
	*fakeMedia
	names map[string]string
}

func (m *localNameMedia) LocalDisplayName(_ context.Context, jid string) string {
	return m.names[jid]
}

// cancelingNameMedia cancels the command context while the resolver reads,
// proving a canceled resolution never reaches render/send.
type cancelingNameMedia struct {
	*fakeMedia
	cancel context.CancelFunc
}

func (m *cancelingNameMedia) LocalDisplayName(context.Context, string) string {
	m.cancel()
	return "Dimas"
}

func TestIQCReplyWithoutTextUsesQuotedContent(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("iqc", ingest.MediaNone, "")
	cc.Envelope.IsGroup = true
	cc.Envelope.PushName = "Raka"
	cc.Envelope.Quoted = &ingest.QuotedMessage{
		Text:        "info mabar malam ini ges",
		Participant: "62812@s.whatsapp.net",
	}
	if err := h.m.iqcCmd()(context.Background(), cc); err != nil {
		t.Fatalf("iqc reply: %v", err)
	}
	if len(h.media.stickers) != 1 {
		t.Fatalf("stickers = %d, want 1", len(h.media.stickers))
	}
	if h.media.unpacked != 1 {
		t.Fatal("a qc sticker must stay out of the sticker pool")
	}
	st := h.media.stickers[0]
	if !bytes.HasPrefix(st, []byte("RIFF")) || len(st) > ffmpeg.MaxStaticStickerBytes {
		t.Fatalf("sticker = %d bytes, not a bounded WebP", len(st))
	}
	if h.gets != 0 || len(h.postBodies) != 0 {
		t.Fatalf("reply path touched the network: gets=%d posts=%d", h.gets, len(h.postBodies))
	}
}

func TestQCReplyWithoutTextUsesQuotedContent(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("qc", ingest.MediaNone, "")
	cc.Envelope.Quoted = &ingest.QuotedMessage{Text: "halo dari pesan lama"}
	if err := h.m.deps.qcCmd()(context.Background(), cc); err != nil {
		t.Fatalf("qc reply: %v", err)
	}
	if len(h.media.stickers) != 1 {
		t.Fatalf("stickers = %d, want 1", len(h.media.stickers))
	}
}

func TestQCReplyWithoutContentIsUsage(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("qc", ingest.MediaNone, "")
	cc.Envelope.Quoted = &ingest.QuotedMessage{}
	_ = requireUsage(t, h.m.deps.qcCmd()(context.Background(), cc))
	if len(h.media.stickers) != 0 {
		t.Fatal("empty reply content must not render a sticker")
	}
}

// TestQCReplyOtherSpeakerResolvesQuotedName is the device regression: an empty
// .qc reply to another group member renders their text with THEIR name, read
// from the live adapter's local contact/LID store, not the requester's name.
func TestQCReplyOtherSpeakerResolvesQuotedName(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.m.deps.Media = &localNameMedia{fakeMedia: h.media, names: map[string]string{"998877@lid": "Dimas"}}
	cc := h.cc("qc", ingest.MediaNone, "")
	cc.Envelope.IsGroup = true
	cc.Envelope.SenderJID = "628111@s.whatsapp.net"
	cc.Envelope.SenderLID = "111@lid"
	cc.Envelope.PushName = "Raka"
	cc.Envelope.Quoted = &ingest.QuotedMessage{Text: "info mabar malam ini ges", Participant: "998877@lid"}

	in, err := h.m.deps.iosQuoteInput(context.Background(), cc.Envelope, "", "")
	if err != nil {
		t.Fatalf("input: %v", err)
	}
	if in.SenderName != "Dimas" {
		t.Fatalf("bubble name = %q, want Dimas", in.SenderName)
	}
	if in.Text != "info mabar malam ini ges" || in.Quote != nil {
		t.Fatalf("reply-sourced bubble = %q quote=%v", in.Text, in.Quote)
	}

	if err := h.m.deps.qcCmd()(context.Background(), cc); err != nil {
		t.Fatalf("qc reply: %v", err)
	}
	if len(h.media.stickers) != 1 {
		t.Fatalf("stickers = %d, want 1", len(h.media.stickers))
	}
}

// TestQuoteInputNeutralizesMentions proves the rendered bubble text and inner quote
// never carry a raw "@<number>" (the sticker is an image, so a raw token would
// just print digits and could expose a LID).
func TestQuoteInputNeutralizesMentions(t *testing.T) {
	h := newMediaToolsHarness(t)
	env := ingest.Envelope{
		SenderJID:     "628111@s.whatsapp.net",
		PushName:      "Raka",
		MentionedJIDs: []string{"555000111@s.whatsapp.net"},
		Quoted:        &ingest.QuotedMessage{Text: "cek @30168034869324 ya", Participant: "62812@s.whatsapp.net"},
	}
	in, err := h.m.deps.iosQuoteInput(context.Background(), env, "halo @555000111", "")
	if err != nil {
		t.Fatalf("input: %v", err)
	}
	if in.Text != "halo anggota" {
		t.Fatalf("bubble text = %q", in.Text)
	}
	if in.Quote == nil || in.Quote.Text != "cek anggota ya" {
		t.Fatalf("quote text = %+v", in.Quote)
	}
	// A reply-sourced bubble (empty text) is neutralized too.
	in2, err := h.m.deps.iosQuoteInput(context.Background(), env, "", "")
	if err != nil {
		t.Fatalf("reply input: %v", err)
	}
	if in2.Text != "cek anggota ya" || in2.Quote != nil {
		t.Fatalf("reply-sourced bubble = %q quote=%v", in2.Text, in2.Quote)
	}
}

// TestQuoteInputNeutralizesQuotedMentions proves the quote's OWN mention targets
// (carried on RawQuoted.ContextInfo) neutralize a short "@<number>" that the
// digit-length heuristic alone would miss.
func TestQuoteInputNeutralizesQuotedMentions(t *testing.T) {
	h := newMediaToolsHarness(t)
	env := ingest.Envelope{
		SenderJID: "628111@s.whatsapp.net",
		Quoted: &ingest.QuotedMessage{
			Text: "hai @555000111",
			RawQuoted: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text:        proto.String("hai @555000111"),
				ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"555000111@s.whatsapp.net"}},
			}},
		},
	}
	in, err := h.m.deps.iosQuoteInput(context.Background(), env, "", "")
	if err != nil {
		t.Fatalf("input: %v", err)
	}
	if in.Text != "hai anggota" {
		t.Fatalf("quoted bubble text = %q", in.Text)
	}
	if env.Quoted.RawQuoted.GetExtendedTextMessage().GetText() != "hai @555000111" {
		t.Fatal("quoted source must not be mutated")
	}
}

// TestQCReplySelfQuoteUsesSenderPushName covers the stanza-proven self pair in
// both directions: the quote participant may be the sender's LID or its phone
// form; neither may be matched by digit similarity.
func TestQCReplySelfQuoteUsesSenderPushName(t *testing.T) {
	for _, tc := range []struct{ name, participant, alt string }{
		{"lid form", "111@lid", ""},
		{"paired phone form", "111@lid", "628111@s.whatsapp.net"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			cc := h.cc("qc", ingest.MediaNone, "")
			cc.Envelope.SenderJID = "628111@s.whatsapp.net"
			cc.Envelope.SenderLID = "111@lid"
			cc.Envelope.PushName = "Raka"
			cc.Envelope.Quoted = &ingest.QuotedMessage{Text: "pesan sendiri", Participant: tc.participant}
			cc.Envelope.QuotedParticipantAlt = tc.alt

			in, err := h.m.deps.iosQuoteInput(context.Background(), cc.Envelope, "", "")
			if err != nil {
				t.Fatalf("input: %v", err)
			}
			if in.SenderName != "Raka" {
				t.Fatalf("bubble name = %q, want Raka", in.SenderName)
			}
		})
	}
}

// TestQCReplyPrefersPairedPhoneCandidate proves the stanza-verified phone form
// wins when present, and an unknown phone form must not hide the usable raw
// participant name. An unpaired LID still resolves through its own namespace.
func TestQCReplyPrefersPairedPhoneCandidate(t *testing.T) {
	h := newMediaToolsHarness(t)
	names := map[string]string{}
	names["998877@lid"] = "Dimas LID"
	names["628998877@s.whatsapp.net"] = "Dimas"
	h.m.deps.Media = &localNameMedia{fakeMedia: h.media, names: names}
	cc := h.cc("qc", ingest.MediaNone, "")
	cc.Envelope.Quoted = &ingest.QuotedMessage{Text: "halo", Participant: "998877@lid"}
	cc.Envelope.QuotedParticipantAlt = "628998877@s.whatsapp.net"

	in, err := h.m.deps.iosQuoteInput(context.Background(), cc.Envelope, "", "")
	if err != nil {
		t.Fatalf("input: %v", err)
	}
	if in.SenderName != "Dimas" {
		t.Fatalf("paired form name = %q, want Dimas", in.SenderName)
	}

	// The paired phone form is unknown here: fall through to the raw LID name
	// instead of dropping a name the stanza already proved.
	delete(names, "628998877@s.whatsapp.net")
	in, err = h.m.deps.iosQuoteInput(context.Background(), cc.Envelope, "", "")
	if err != nil {
		t.Fatalf("input: %v", err)
	}
	if in.SenderName != "Dimas LID" {
		t.Fatalf("raw fallback after unknown alt = %q, want Dimas LID", in.SenderName)
	}

	cc.Envelope.QuotedParticipantAlt = ""
	in, err = h.m.deps.iosQuoteInput(context.Background(), cc.Envelope, "", "")
	if err != nil {
		t.Fatalf("input: %v", err)
	}
	if in.SenderName != "Dimas LID" {
		t.Fatalf("raw LID fallback = %q, want Dimas LID", in.SenderName)
	}
}

// TestQCReplySelfQuoteFallsBackWhenPushNameEmpty: a stanza-proven self quote
// with no current push name still tries the stored/local name instead of
// stopping at the empty requester name.
func TestQCReplySelfQuoteFallsBackWhenPushNameEmpty(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.m.deps.Media = &localNameMedia{fakeMedia: h.media, names: map[string]string{"111@lid": "Raka Lama"}}
	cc := h.cc("qc", ingest.MediaNone, "")
	cc.Envelope.SenderJID = "628111@s.whatsapp.net"
	cc.Envelope.SenderLID = "111@lid"
	cc.Envelope.Quoted = &ingest.QuotedMessage{Text: "pesan sendiri", Participant: "111@lid"}

	in, err := h.m.deps.iosQuoteInput(context.Background(), cc.Envelope, "", "")
	if err != nil {
		t.Fatalf("input: %v", err)
	}
	if in.SenderName != "Raka Lama" {
		t.Fatalf("self fallback name = %q, want Raka Lama", in.SenderName)
	}
}

// TestQCReplySameDigitsLIDIsNotSender: equal digits in different namespaces
// are different people; the requester's push name must not leak onto them.
func TestQCReplySameDigitsLIDIsNotSender(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("qc", ingest.MediaNone, "")
	cc.Envelope.SenderJID = "628111@s.whatsapp.net"
	cc.Envelope.SenderLID = "999@lid"
	cc.Envelope.PushName = "Raka"
	cc.Envelope.Quoted = &ingest.QuotedMessage{Text: "halo", Participant: "628111@lid"}

	in, err := h.m.deps.iosQuoteInput(context.Background(), cc.Envelope, "", "")
	if err != nil {
		t.Fatalf("input: %v", err)
	}
	if in.SenderName != "" {
		t.Fatalf("same-digit LID matched sender: %q", in.SenderName)
	}
}

// TestQCReplyCanceledDuringNameResolutionDoesNotSend: cancellation observed by
// the name source aborts before render/send.
func TestQCReplyCanceledDuringNameResolutionDoesNotSend(t *testing.T) {
	h := newMediaToolsHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.m.deps.Media = &cancelingNameMedia{fakeMedia: h.media, cancel: cancel}
	cc := h.cc("qc", ingest.MediaNone, "")
	cc.Envelope.Quoted = &ingest.QuotedMessage{Text: "halo", Participant: "998877@lid"}

	err := h.m.deps.qcCmd()(ctx, cc)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(h.media.stickers) != 0 {
		t.Fatalf("stickers = %d, want 0 after cancellation", len(h.media.stickers))
	}
}

// TestQCReplyMissingNameStaysBlank: an unknown speaker omits the name row; the
// requester's push name is never substituted, and the sticker still sends.
func TestQCReplyMissingNameStaysBlank(t *testing.T) {
	h := newMediaToolsHarness(t)
	cc := h.cc("qc", ingest.MediaNone, "")
	cc.Envelope.PushName = "Raka"
	cc.Envelope.Quoted = &ingest.QuotedMessage{Text: "halo", Participant: "998877@lid"}

	in, err := h.m.deps.iosQuoteInput(context.Background(), cc.Envelope, "", "")
	if err != nil {
		t.Fatalf("input: %v", err)
	}
	if in.SenderName != "" {
		t.Fatalf("unknown speaker name = %q, want blank", in.SenderName)
	}
	if err := h.m.deps.qcCmd()(context.Background(), cc); err != nil {
		t.Fatalf("qc reply: %v", err)
	}
	if len(h.media.stickers) != 1 {
		t.Fatalf("stickers = %d, want 1", len(h.media.stickers))
	}
}

// TestQCTextKeepsSenderAndResolvesQuotedName proves the typed path is
// unchanged (bubble = requester) and its inner quote uses the same corrected
// quoted-speaker source.
func TestQCTextKeepsSenderAndResolvesQuotedName(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.m.deps.Media = &localNameMedia{fakeMedia: h.media, names: map[string]string{"998877@lid": "Dimas"}}
	cc := h.cc("qc", ingest.MediaNone, "halo semua")
	cc.Envelope.PushName = "Raka"
	cc.Envelope.Quoted = &ingest.QuotedMessage{Text: "info mabar", Participant: "998877@lid"}

	in, err := h.m.deps.iosQuoteInput(context.Background(), cc.Envelope, "halo semua", "")
	if err != nil {
		t.Fatalf("input: %v", err)
	}
	if in.Text != "halo semua" || in.SenderName != "Raka" {
		t.Fatalf("typed bubble = %q by %q", in.Text, in.SenderName)
	}
	if in.Quote == nil || in.Quote.SenderName != "Dimas" || in.Quote.Text != "info mabar" {
		t.Fatalf("inner quote = %+v", in.Quote)
	}
	cc.Envelope.PushName = "6281****89"
	h.m.deps.Media = &localNameMedia{fakeMedia: h.media, names: map[string]string{"998877@lid": "998877"}}
	in, err = h.m.deps.iosQuoteInput(context.Background(), cc.Envelope, "halo semua", "")
	if err != nil || in.Quote == nil || in.SenderName != "" || in.Quote.SenderName != "" {
		t.Fatalf("unsafe speaker labels: %+v, err=%v", in, err)
	}
}

// TestQCReplyUsesStoredProfileName keeps the existing hydration path: a stored
// profile push name is enough even when the live adapter has no contact row.
func TestQCReplyUsesStoredProfileName(t *testing.T) {
	h := newMediaToolsHarness(t)
	ctx := context.Background()
	db, err := store.Open(ctx, store.Options{AppDataPath: filepath.Join(t.TempDir(), "qc.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	defer db.Close()
	const who = "628998877@s.whatsapp.net"
	if _, err := db.GetOrCreateProfile(ctx, who, "Dimas"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	h.m.deps.DB = db
	cc := h.cc("qc", ingest.MediaNone, "")
	cc.Envelope.Quoted = &ingest.QuotedMessage{Text: "halo", Participant: who}

	in, err := h.m.deps.iosQuoteInput(ctx, cc.Envelope, "", "")
	if err != nil {
		t.Fatalf("input: %v", err)
	}
	if in.SenderName != "Dimas" {
		t.Fatalf("profile name = %q, want Dimas", in.SenderName)
	}
}

// TestQCTooLongTextUsesSpacedLimit guards the old "maks512" concat: the limit
// copy must keep its space between the word and the number.
func TestQCTooLongTextUsesSpacedLimit(t *testing.T) {
	h := newMediaToolsHarness(t)
	long := strings.Repeat("a", maxMediaToolText+1)
	_, err := h.m.deps.iosQuoteInput(context.Background(), ingest.Envelope{}, long, "")
	ue := requireUsage(t, err)
	if !strings.Contains(ue.Message, "maks 512 karakter") || strings.Contains(ue.Message, "maks512") {
		t.Fatalf("too-long copy = %q, want spaced limit", ue.Message)
	}
}

func TestIOSQuoteAvatarCachesAndFallsBack(t *testing.T) {
	const who = "628111111111@s.whatsapp.net"
	photo := &fakeNative{photoData: tinyPNG(t), photoOK: true}
	d := &Deps{GroupLister: photo}
	for range 3 {
		if d.iosQuoteAvatar(t.Context(), who) == nil {
			t.Fatal("visible photo was not used")
		}
	}
	if photo.photoCalls != 1 {
		t.Fatalf("photo fetched %d times, want 1", photo.photoCalls)
	}

	hidden := &fakeNative{}
	d = &Deps{GroupLister: hidden}
	if first, second := d.iosQuoteAvatar(t.Context(), who), d.iosQuoteAvatar(t.Context(), who); first != nil || second != nil || hidden.photoCalls != 1 {
		t.Fatalf("hidden photo: calls = %d, want one cached miss", hidden.photoCalls)
	}

	failing := &fakeNative{photoErr: errors.New("offline")}
	d = &Deps{GroupLister: failing}
	if first, second := d.iosQuoteAvatar(t.Context(), who), d.iosQuoteAvatar(t.Context(), who); first != nil || second != nil || failing.photoCalls != 2 {
		t.Fatalf("failed fetch: calls = %d, want a retry each time", failing.photoCalls)
	}
	if (&Deps{}).iosQuoteAvatar(t.Context(), who) != nil {
		t.Fatal("no transport must fall back to the default person")
	}
}
