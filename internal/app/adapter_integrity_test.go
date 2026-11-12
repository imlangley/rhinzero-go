package app

// adapter_integrity_test.go — focused, hermetic tests for the transport
// integrity fixes in adapter.go: revoke sender classification (own vs foreign),
// group-mutation error/partial-result handling, participant device-stripping,
// bot-leave identity matching, and the bounded download path. No live socket.

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/store"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// fakeClientWithOwnIDs builds a hermetic whatsmeow client whose Store exposes
// the given own phone + LID, so BuildRevoke's FromMe classification can be
// exercised without a socket.
func fakeClientWithOwnIDs(pn, lid string) *whatsmeow.Client {
	p, _ := types.ParseJID(pn)
	l, _ := types.ParseJID(lid)
	return whatsmeow.NewClient(&wastore.Device{ID: &p, LID: l}, nil)
}

// revokeCapture records the message handed to the injected sendProto seam.
func revokeCapture(got **waE2E.Message) func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
	return func(_ context.Context, _ types.JID, m *waE2E.Message, _ *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
		*got = m
		return wapkg.SendResult{ID: "sent"}, nil
	}
}

// TestRevokeMessageSenderClassification pins the core revoke fix: the captured
// stanza carries the correct FromMe/Participant for own (empty + PN + LID) and
// foreign PN/LID senders.
func TestRevokeMessageSenderClassification(t *testing.T) {
	const chat = "120363021212121212@g.us"
	const msgID = "MSG1"
	ownPN, ownLID := "628123456789@s.whatsapp.net", "30168034869324@lid"
	otherPN, otherLID := "628999999999@s.whatsapp.net", "20998877665544@lid"

	cases := []struct {
		name            string
		sender          string
		wantFromMe      bool
		wantParticipant string
	}{
		{"empty sender (own)", "", true, ""},
		{"own phone", ownPN, true, ""},
		{"own LID", ownLID, true, ""},
		{"other phone", otherPN, false, otherPN},
		{"other LID", otherLID, false, otherLID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got *waE2E.Message
			w := &waAdapter{
				client:    fakeClientWithOwnIDs(ownPN, ownLID),
				sendProto: revokeCapture(&got),
			}
			if err := w.RevokeMessage(context.Background(), chat, tc.sender, msgID); err != nil {
				t.Fatalf("RevokeMessage(%q): %v", tc.sender, err)
			}
			if got == nil {
				t.Fatal("no proto sent")
			}
			pm := got.GetProtocolMessage()
			if pm.GetType() != waE2E.ProtocolMessage_REVOKE {
				t.Fatalf("protocol type = %v, want REVOKE", pm.GetType())
			}
			key := pm.GetKey()
			if key.GetFromMe() != tc.wantFromMe {
				t.Fatalf("FromMe = %v, want %v", key.GetFromMe(), tc.wantFromMe)
			}
			if key.GetParticipant() != tc.wantParticipant {
				t.Fatalf("Participant = %q, want %q", key.GetParticipant(), tc.wantParticipant)
			}
			if key.GetRemoteJID() != chat || key.GetID() != msgID {
				t.Fatalf("key target = (%q, %q), want (%q, %q)", key.GetRemoteJID(), key.GetID(), chat, msgID)
			}
		})
	}
}

// TestRevokeMessageRejectsUnsafeInput proves validation happens before any send:
// malformed chat/sender/msgID and a same-user foreign sender all error with no
// stanza emitted (so the bot can never accidentally revoke its own message).
func TestRevokeMessageRejectsUnsafeInput(t *testing.T) {
	ownPN, ownLID := "628123456789@s.whatsapp.net", "30168034869324@lid"
	cases := []struct {
		name    string
		chat    string
		sender  string
		msgID   string
		wantSub string
	}{
		{"empty chat", "", "", "ID", "invalid chat"},
		{"malformed chat", "not-a-jid", "", "ID", "invalid chat"},
		{"empty msg id", "120363021212121212@g.us", "", "", "empty message id"},
		{"malformed sender", "120363021212121212@g.us", "not-a-jid", "ID", "invalid sender"},
		{"empty-user sender", "120363021212121212@g.us", "@s.whatsapp.net", "ID", "invalid sender"},
		{"own user as foreign", "120363021212121212@g.us", "628123456789@lid", "ID", "not verifiably"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got *waE2E.Message
			w := &waAdapter{
				client:    fakeClientWithOwnIDs(ownPN, ownLID),
				sendProto: revokeCapture(&got),
			}
			err := w.RevokeMessage(context.Background(), tc.chat, tc.sender, tc.msgID)
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantSub)
			}
			if got != nil {
				t.Fatal("stanza sent despite invalid input")
			}
		})
	}
}

// TestRevokeMessageSendErrorPropagates proves a transport failure surfaces (so
// the dispatcher refund path still runs) rather than reporting success.
func TestRevokeMessageSendErrorPropagates(t *testing.T) {
	w := &waAdapter{
		client: fakeClientWithOwnIDs("628123456789@s.whatsapp.net", "30168034869324@lid"),
		sendProto: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
			return wapkg.SendResult{}, whatsmeow.ErrNotConnected
		},
	}
	err := w.RevokeMessage(context.Background(), "120363021212121212@g.us", "", "ID")
	if err == nil || !errors.Is(err, whatsmeow.ErrNotConnected) {
		t.Fatalf("err = %v, want ErrNotConnected wrapped", err)
	}
}

// ── groupMemberMutation ─────────────────────────────────────────────────────

// mutationStub is the injected UpdateGroupParticipants seam.
type mutationStub struct {
	results []types.GroupParticipant
	err     error
	gotGrp  types.JID
	gotU    []types.JID
	gotAct  whatsmeow.ParticipantChange
}

func (s *mutationStub) fn(_ context.Context, g types.JID, u []types.JID, a whatsmeow.ParticipantChange) ([]types.GroupParticipant, error) {
	s.gotGrp, s.gotU, s.gotAct = g, u, a
	return s.results, s.err
}

// TestGroupMemberMutationErrorContract proves a mutation reports success ONLY
// when the top-level call succeeded, the target row is present, and its Error
// is zero. Partial/error/missing results must surface as errors.
func TestGroupMemberMutationErrorContract(t *testing.T) {
	const group, user = "120363021212121212@g.us", "628999999999@s.whatsapp.net"
	target := mustJID(t, user)

	t.Run("success", func(t *testing.T) {
		st := &mutationStub{results: []types.GroupParticipant{{JID: target}}}
		w := &waAdapter{updateParticipants: st.fn}
		if err := w.GroupKick(context.Background(), group, user); err != nil {
			t.Fatalf("success case errored: %v", err)
		}
		if st.gotGrp.String() != group || len(st.gotU) != 1 || st.gotAct != whatsmeow.ParticipantChangeRemove {
			t.Fatalf("seam not called correctly: grp=%s u=%v act=%s", st.gotGrp, st.gotU, st.gotAct)
		}
	})

	t.Run("top-level error", func(t *testing.T) {
		st := &mutationStub{err: whatsmeow.ErrNotConnected}
		w := &waAdapter{updateParticipants: st.fn}
		if err := w.GroupKick(context.Background(), group, user); err == nil {
			t.Fatal("top-level error reported as success")
		}
	})

	t.Run("empty result", func(t *testing.T) {
		st := &mutationStub{results: nil}
		w := &waAdapter{updateParticipants: st.fn}
		if err := w.GroupKick(context.Background(), group, user); err == nil {
			t.Fatal("empty result reported as success")
		}
	})

	t.Run("partial error on target", func(t *testing.T) {
		st := &mutationStub{results: []types.GroupParticipant{{JID: target, Error: 403}}}
		w := &waAdapter{updateParticipants: st.fn}
		err := w.GroupKick(context.Background(), group, user)
		if err == nil || !strings.Contains(err.Error(), "403") {
			t.Fatalf("err = %v, want server-error 403 surfaced", err)
		}
	})

	t.Run("missing target", func(t *testing.T) {
		other := mustJID(t, "628111111111@s.whatsapp.net")
		st := &mutationStub{results: []types.GroupParticipant{{JID: other}}}
		w := &waAdapter{updateParticipants: st.fn}
		err := w.GroupKick(context.Background(), group, user)
		if err == nil || !strings.Contains(err.Error(), "missing") {
			t.Fatalf("err = %v, want missing-target error", err)
		}
	})

	t.Run("target matched via phone/lid alt", func(t *testing.T) {
		lid := mustJID(t, "20998877665544@lid")
		st := &mutationStub{results: []types.GroupParticipant{{JID: lid, PhoneNumber: target}}}
		w := &waAdapter{updateParticipants: st.fn}
		if err := w.GroupKick(context.Background(), group, user); err != nil {
			t.Fatalf("alt-identity match errored: %v", err)
		}
	})
}

// TestGroupMemberMutationValidatesBoundary proves bad JIDs are rejected before
// the IQ seam is called.
func TestGroupMemberMutationValidatesBoundary(t *testing.T) {
	called := false
	w := &waAdapter{updateParticipants: func(context.Context, types.JID, []types.JID, whatsmeow.ParticipantChange) ([]types.GroupParticipant, error) {
		called = true
		return nil, nil
	}}
	if err := w.GroupKick(context.Background(), "not-a-jid", "628999999999@s.whatsapp.net"); err == nil {
		t.Fatal("bad group jid accepted")
	}
	if err := w.GroupKick(context.Background(), "120363021212121212@g.us", "note-a-jid"); err == nil {
		t.Fatal("bad user jid accepted")
	}
	if called {
		t.Fatal("seam called despite invalid boundary input")
	}
}

// ── GroupParticipants / participantJIDs ─────────────────────────────────────

// TestParticipantJIDsNormalized proves participant addresses are device-stripped
// (so admin/mention matching against phone JIDs holds) for both PN and LID.
func TestParticipantJIDsNormalized(t *testing.T) {
	pnDev := mustJID(t, "628999999999:14@s.whatsapp.net")
	lidDev := mustJID(t, "20998877665544:0@lid")
	got := participantJIDs([]types.GroupParticipant{{JID: pnDev}, {JID: lidDev}})
	want := []string{"628999999999@s.whatsapp.net", "20998877665544@lid"}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("participant[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// ── forgetOnBotLeave ────────────────────────────────────────────────────────

// TestForgetOnBotLeaveLIDIdentity proves a leave event carrying the bot's LID
// (not its configured phone JID) still drops the archive record — the mixed
// PN/LID identity gap the original botJID-only comparison missed.
func TestForgetOnBotLeaveLIDIdentity(t *testing.T) {
	db := openTestAppDB(t)
	ctx := context.Background()
	const group = "120363021212121212@g.us"
	if err := db.UpsertGroupSettings(ctx, store.GroupSettings{GroupJID: group, UpdatedAt: 1}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	w := &waAdapter{
		db:     db,
		botJID: "628123456789@s.whatsapp.net",
		client: fakeClientWithOwnIDs("628123456789@s.whatsapp.net", "30168034869324@lid"),
		logger: slog.New(slog.DiscardHandler),
	}

	// Someone else (a third JID) leaves: record stays.
	w.forgetOnBotLeave(ctx, &events.GroupInfo{
		JID:   mustJID(t, group),
		Leave: []types.JID{mustJID(t, "628555000000@s.whatsapp.net")},
	})
	if known, _ := db.ListKnownGroupJIDs(ctx); len(known) != 1 {
		t.Fatalf("record removed on other's leave: %v", known)
	}

	// Bot leaves addressed by its LID: record must go.
	w.forgetOnBotLeave(ctx, &events.GroupInfo{
		JID:   mustJID(t, group),
		Leave: []types.JID{mustJID(t, "30168034869324@lid")},
	})
	if known, _ := db.ListKnownGroupJIDs(ctx); len(known) != 0 {
		t.Fatalf("record not forgotten on LID leave: %v", known)
	}
}

// ── downloadMedia bounds ────────────────────────────────────────────────────

// TestDownloadMediaRejectsOversizeByMetadata proves an over-cap FileLength is
// refused BEFORE the download seam runs (DownloadAny allocates up front).
func TestDownloadMediaRejectsOversizeByMetadata(t *testing.T) {
	called := false
	w := &waAdapter{download: func(context.Context, *waE2E.Message) ([]byte, error) {
		called = true
		return pngPayload, nil
	}}
	env := ingest.Envelope{
		MessageID: "m1",
		Media:     ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4", Size: 17 << 20},
		Raw:       &waE2E.Message{VideoMessage: &waE2E.VideoMessage{}},
	}
	_, _, err := w.downloadMedia(context.Background(), env)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v, want a too-large rejection", err)
	}
	if called {
		t.Fatal("download ran despite oversize metadata")
	}
}

// TestDownloadMediaRejectsOversizeByLength proves the fetched size is re-checked
// even when the declared metadata lied (a too-small FileLength).
func TestDownloadMediaRejectsOversizeByLength(t *testing.T) {
	w := &waAdapter{download: func(context.Context, *waE2E.Message) ([]byte, error) {
		return make([]byte, (16<<20)+1), nil
	}}
	env := ingest.Envelope{
		MessageID: "m1",
		Media:     ingest.MediaInfo{Kind: ingest.MediaAudio, MimeType: "audio/mpeg", Size: 10},
		Raw:       &waE2E.Message{AudioMessage: &waE2E.AudioMessage{}},
	}
	_, _, err := w.downloadMedia(context.Background(), env)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v, want a too-large rejection on actual length", err)
	}
}

// TestDownloadMediaMagicMimeAuthoritative proves sniffed image magic bytes win
// over a wrong declared MIME, while an inconclusive sniff (undetectable audio
// container) keeps the declared MIME.
func TestDownloadMediaMagicMimeAuthoritative(t *testing.T) {
	w := &waAdapter{download: func(context.Context, *waE2E.Message) ([]byte, error) { return pngPayload, nil }}

	// Declared jpeg but the bytes are a PNG: the sniffed type wins (safety).
	env := ingest.Envelope{
		MessageID: "m1",
		Media:     ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
		Raw:       &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}},
	}
	if _, mime, err := w.downloadMedia(context.Background(), env); err != nil || mime != "image/png" {
		t.Fatalf("mime = %q err = %v, want sniffed image/png", mime, err)
	}

	// Undetectable audio container: keep the declared MIME.
	w.download = func(context.Context, *waE2E.Message) ([]byte, error) { return []byte("#!AMR\n....."), nil }
	env = ingest.Envelope{
		MessageID: "m2",
		Media:     ingest.MediaInfo{Kind: ingest.MediaAudio, MimeType: "audio/amr"},
		Raw:       &waE2E.Message{AudioMessage: &waE2E.AudioMessage{}},
	}
	if _, mime, err := w.downloadMedia(context.Background(), env); err != nil || mime != "audio/amr" {
		t.Fatalf("mime = %q err = %v, want declared audio/amr fallback", mime, err)
	}
}

// TestMediaSizeCapTable pins the per-kind caps so a future kind cannot silently
// become unbounded.
func TestMediaSizeCapTable(t *testing.T) {
	cases := []struct {
		kind ingest.MediaKind
		want int64
	}{
		{ingest.MediaImage, 8 << 20},
		{ingest.MediaSticker, 8 << 20},
		{ingest.MediaAnimatedSticker, 8 << 20},
		{ingest.MediaVideo, 16 << 20},
		{ingest.MediaGif, 16 << 20},
		{ingest.MediaAudio, 16 << 20},
		{ingest.MediaVoiceNote, 16 << 20},
		{ingest.MediaDocument, 32 << 20},
		{ingest.MediaContact, 32 << 20},
		{ingest.MediaNone, 32 << 20},
	}
	for _, tc := range cases {
		if got := mediaSizeCap(tc.kind); got != tc.want {
			t.Fatalf("mediaSizeCap(%d) = %d, want %d", tc.kind, got, tc.want)
		}
	}
}

// ── SendDocument (.ytmp3 document path) ─────────────────────────────────────

// documentMessenger mirrors commands.DocumentMessenger's signature. That
// interface is defined in the downloader lane (internal/commands), which this
// lane does not own, so the seam is asserted structurally here: once merged,
// waAdapter satisfies the real interface with no change.
type documentMessenger interface {
	SendDocument(ctx context.Context, chatJID, quotedID, fileName, mime string, data []byte) error
}

// TestSendDocumentSeam pins the adapter's SendDocument signature so it cannot
// silently drift from the commands.DocumentMessenger contract `.ytmp3` uses.
func TestSendDocumentSeam(t *testing.T) {
	var _ documentMessenger = (*waAdapter)(nil)
}

// TestSendDocumentValidation proves bad input is rejected before any upload:
// empty payload, oversize body, and a blank file name never reach the sender.
func TestSendDocumentValidation(t *testing.T) {
	const chat = "120363021212121212@g.us"
	cases := []struct {
		name     string
		fileName string
		data     []byte
		wantSub  string
	}{
		{"empty payload", "a.mp3", nil, "empty payload"},
		{"oversize", "a.mp3", make([]byte, (32<<20)+1), "exceeds"},
		{"blank name", "   ", []byte("ID3\x04\x00\x00"), "empty file name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := &waAdapter{}
			err := w.SendDocument(context.Background(), chat, "", tc.fileName, "audio/mpeg", tc.data)
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantSub)
			}
		})
	}
}

// TestSendDocumentRoutesToSender proves a valid document passes validation and
// reaches the shared Sender funnel: a zero-value Sender has no client, so
// SendMedia returns ErrNotConnected (not a panic, not a validation error).
func TestSendDocumentRoutesToSender(t *testing.T) {
	w := &waAdapter{sender: &wapkg.Sender{}}
	err := w.SendDocument(context.Background(), "120363021212121212@g.us", "", "song.mp3", "audio/mpeg", []byte("ID3\x04\x00\x00\x00\x00"))
	if !errors.Is(err, whatsmeow.ErrNotConnected) {
		t.Fatalf("err = %v, want ErrNotConnected (reached the sender funnel)", err)
	}
}

// TestResolveDocumentMime proves a positive magic-byte match corrects a wrong
// declaration (PNG bytes labelled audio/mpeg), while an inconclusive sniff
// (MP3 with an ID3 tag, which Go still recognizes) keeps the declared MIME.
func TestResolveDocumentMime(t *testing.T) {
	cases := []struct {
		name     string
		declared string
		data     []byte
		want     string
	}{
		{"magic wins over declaration", "audio/mpeg", pngPayload, "image/png"},
		{"declared kept when sniff matches", "audio/mpeg", []byte("ID3\x04\x00\x00\x00\x00\x00\x00"), "audio/mpeg"},
		{"declared kept when sniff inconclusive", "audio/amr", []byte("#!AMR\n....."), "audio/amr"},
		{"empty declaration sniffs generic", "", []byte("\x00\x01\x02unrecognized-payload"), "application/octet-stream"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveDocumentMime(tc.declared, tc.data); got != tc.want {
				t.Fatalf("resolveDocumentMime(%q, ...) = %q, want %q", tc.declared, got, tc.want)
			}
		})
	}
}
