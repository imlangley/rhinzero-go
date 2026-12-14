package app

// adapter_integrity_test.go — focused, hermetic tests for the transport
// integrity fixes in adapter.go: revoke sender classification (own vs foreign),
// group-mutation error/partial-result handling, bot-leave identity matching,
// and the bounded download path. No live socket.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/store"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	"time"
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
// refused BEFORE any fetch (and before a temp file is created), so a declared
// huge payload never reaches the downloader.
func TestDownloadMediaRejectsOversizeByMetadata(t *testing.T) {
	called := false
	w := &waAdapter{download: func(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
		called = true
		return pngPayload, nil
	}}
	declared := uint64(media.MaxInlineBytes) + 1
	env := ingest.Envelope{
		MessageID: "m1",
		Media:     ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4", Size: declared},
		Raw:       &waE2E.Message{VideoMessage: &waE2E.VideoMessage{DirectPath: proto.String("/v1/media/fake-oversize")}},
	}
	_, _, err := w.downloadMedia(context.Background(), env)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v, want a too-large rejection", err)
	}
	var tooLarge *media.SizeError
	if !errors.As(err, &tooLarge) || tooLarge.Size != declared || tooLarge.Cap != int64(media.MaxInlineBytes) {
		t.Fatalf("typed cause = %+v, want %d bytes over the %d byte inline cap", tooLarge, declared, int64(media.MaxInlineBytes))
	}
	if called {
		t.Fatal("download ran despite oversize metadata")
	}
}

// TestDownloadMediaRejectsOversizeByLength proves the real fetched size is
// re-checked through downloadMedia even when the declared metadata lied (a
// too-small FileLength). A sticker's WA cap is small enough to allocate the
// over-cap body, so this runs the live selection path instead of a seam.
func TestDownloadMediaRejectsOversizeByLength(t *testing.T) {
	actual := make([]byte, int(media.MaxStickerStaticBytes)+1)
	w := &waAdapter{download: func(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
		return actual, nil
	}}
	env := ingest.Envelope{
		MessageID: "m1",
		Media:     ingest.MediaInfo{Kind: ingest.MediaSticker, MimeType: "image/webp", Size: 10},
		Raw:       &waE2E.Message{StickerMessage: &waE2E.StickerMessage{DirectPath: proto.String("/v1/media/fake-sticker")}},
	}
	_, _, err := w.downloadMedia(context.Background(), env)
	var tooLarge *media.SizeError
	if !errors.As(err, &tooLarge) || tooLarge.Size != uint64(len(actual)) || tooLarge.Cap != int64(media.MaxStickerStaticBytes) || tooLarge.Minimum {
		t.Fatalf("err = %v, want the fetched %d bytes over the %d byte sticker cap", err, len(actual), int64(media.MaxStickerStaticBytes))
	}
}

// TestDownloadMediaMagicMimeAuthoritative proves sniffed image magic bytes win
// over a wrong declared MIME, while an inconclusive sniff (undetectable audio
// container) keeps the declared MIME.
func TestDownloadMediaMagicMimeAuthoritative(t *testing.T) {
	w := &waAdapter{download: func(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) { return pngPayload, nil }}

	// Declared jpeg but the bytes are a PNG: the sniffed type wins (safety).
	env := ingest.Envelope{
		MessageID: "m1",
		Media:     ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
		Raw:       &waE2E.Message{ImageMessage: &waE2E.ImageMessage{DirectPath: proto.String("/v1/media/fake-img")}},
	}
	if _, mime, err := w.downloadMedia(context.Background(), env); err != nil || mime != "image/png" {
		t.Fatalf("mime = %q err = %v, want sniffed image/png", mime, err)
	}

	// Undetectable audio container: keep the declared MIME.
	w.download = func(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
		return []byte("#!AMR\n....."), nil
	}
	env = ingest.Envelope{
		MessageID: "m2",
		Media:     ingest.MediaInfo{Kind: ingest.MediaAudio, MimeType: "audio/amr"},
		Raw:       &waE2E.Message{AudioMessage: &waE2E.AudioMessage{DirectPath: proto.String("/v1/media/fake-amr")}},
	}
	if _, mime, err := w.downloadMedia(context.Background(), env); err != nil || mime != "audio/amr" {
		t.Fatalf("mime = %q err = %v, want declared audio/amr fallback", mime, err)
	}
}

// TestMediaSizeCapTable pins the per-kind caps so a future kind cannot silently
// become unbounded: generic inline kinds share the 100 MB inline cap, stickers
// keep the WA sticker caps, and documents/unknown kinds take the 200 MB
// one-payload RAM cap.
func TestMediaSizeCapTable(t *testing.T) {
	inline := int64(media.MaxInlineBytes)
	document := int64(media.MaxDownloadBytes)
	cases := []struct {
		kind ingest.MediaKind
		want int64
	}{
		{ingest.MediaImage, inline},
		{ingest.MediaSticker, int64(media.MaxStickerStaticBytes)},
		{ingest.MediaAnimatedSticker, int64(media.MaxStickerAnimatedBytes)},
		{ingest.MediaVideo, inline},
		{ingest.MediaGif, inline},
		{ingest.MediaAudio, inline},
		{ingest.MediaVoiceNote, inline},
		{ingest.MediaDocument, document},
		{ingest.MediaContact, document},
		{ingest.MediaNone, document},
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
// empty payload and a blank file name never reach the sender. The 200 MB byte
// cap is a single length comparison enforced identically in the shared wa
// boundary, so it is not exercised here (a 200 MB allocation per test).
func TestSendDocumentValidation(t *testing.T) {
	const chat = "120363021212121212@g.us"
	cases := []struct {
		name     string
		fileName string
		data     []byte
		wantSub  string
	}{
		{"empty payload", "a.mp3", nil, "empty payload"},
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
// reaches the shared media funnel with the resolved document fields.
func TestSendDocumentRoutesToSender(t *testing.T) {
	var got wapkg.MediaSpec
	w := &waAdapter{sendMedia: func(_ context.Context, _ types.JID, s wapkg.MediaSpec) (wapkg.SendResult, error) {
		got = s
		return wapkg.SendResult{}, nil
	}}
	if err := w.SendDocument(context.Background(), "120363021212121212@g.us", "", "song.mp3", "audio/mpeg", []byte("ID3\x04\x00\x00\x00\x00")); err != nil {
		t.Fatalf("SendDocument: %v", err)
	}
	if got.Kind != wapkg.MediaKindDocument || got.FileName != "song.mp3" || got.MimeType != "audio/mpeg" {
		t.Fatalf("spec = %+v, want document song.mp3 audio/mpeg", got)
	}
}

// Above the buffered document ceiling neither inline nor fallback is possible.
func TestSendImageAndAudioRejectOversize(t *testing.T) {
	oversize := make([]byte, media.MaxDownloadBytes+1)
	w := &waAdapter{sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
		t.Fatal("oversize payload reached the sender")
		return wapkg.SendResult{}, nil
	}}
	const chat = "120363021212121212@g.us"
	for kind, err := range map[string]error{
		"image": w.SendImage(context.Background(), chat, "", "", oversize),
		"audio": w.SendAudio(context.Background(), chat, "", oversize, false),
	} {
		var size *media.SizeError
		if !errors.As(err, &size) || size.Size != uint64(len(oversize)) || size.Cap != media.MaxDownloadBytes {
			t.Fatalf("oversize %s: %v", kind, err)
		}
	}
}

func TestInlineMediaDelegatesSharedPolicy(t *testing.T) {
	chat := "120363021212121212@g.us"

	// The policy seam is exactly the shared caps; a lane that widens one of them
	// has to touch internal/media, not the adapter.
	for name, cap := range map[string]int64{
		"video": media.MaxInlineVideoBytes, "image/audio": media.MaxInlineImageAudioBytes,
	} {
		if cap != media.MaxInlineBytes {
			t.Fatalf("inline %s cap %d diverged from %d", name, cap, media.MaxInlineBytes)
		}
	}
	if media.MaxDownloadBytes > media.MaxDocumentBytes {
		t.Fatalf("buffered document cap %d exceeds the streamed ceiling %d", media.MaxDownloadBytes, media.MaxDocumentBytes)
	}

	t.Run("inline spec carries the sniffed mime", func(t *testing.T) {
		var seen, sent wapkg.MediaSpec
		w := &waAdapter{
			normalizeMedia: func(s wapkg.MediaSpec) (wapkg.MediaSpec, error) {
				seen = s
				return s, nil
			},
			sendMedia: func(_ context.Context, _ types.JID, s wapkg.MediaSpec) (wapkg.SendResult, error) {
				sent = s
				return wapkg.SendResult{}, nil
			},
		}
		img := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0}
		if err := w.SendImage(context.Background(), chat, "", "cap", img); err != nil {
			t.Fatal(err)
		}
		if seen.Kind != wapkg.MediaKindImage || seen.MimeType != "image/png" {
			t.Fatalf("normalizer saw %+v, want the sniffed image spec", seen)
		}
		if sent.Kind != wapkg.MediaKindImage || sent.Caption != "cap" || len(sent.Data) != len(img) {
			t.Fatalf("sent = %+v, want the unchanged inline spec", sent)
		}
	})

	t.Run("document fallback is sent as returned", func(t *testing.T) {
		var sent wapkg.MediaSpec
		w := &waAdapter{
			normalizeMedia: func(s wapkg.MediaSpec) (wapkg.MediaSpec, error) {
				s.Kind = wapkg.MediaKindDocument
				s.FileName = "image.png"
				return s, nil
			},
			sendMedia: func(_ context.Context, _ types.JID, s wapkg.MediaSpec) (wapkg.SendResult, error) {
				sent = s
				return wapkg.SendResult{}, nil
			},
		}
		if err := w.SendImage(context.Background(), chat, "", "cap", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0}); err != nil {
			t.Fatal(err)
		}
		if sent.Kind != wapkg.MediaKindDocument || sent.FileName != "image.png" || sent.Caption != "cap" {
			t.Fatalf("sent = %+v, want the policy's document spec", sent)
		}
	})

	t.Run("policy refusal is not sent", func(t *testing.T) {
		refused := media.TooLarge(200_000_001, int64(media.MaxDownloadBytes))
		w := &waAdapter{
			normalizeMedia: func(wapkg.MediaSpec) (wapkg.MediaSpec, error) { return wapkg.MediaSpec{}, refused },
			sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
				t.Fatal("refused media reached the sender")
				return wapkg.SendResult{}, nil
			},
		}
		err := w.SendVideo(context.Background(), chat, "", "", []byte{0, 0, 0, 0x20, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'})
		if !errors.Is(err, refused) {
			t.Fatalf("err = %v, want the policy cause", err)
		}
	})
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

// ── outbound quote resolution (the dispatch.ReplyEnvelope seam) ─────────────

// TestResolveQuoteCommandLeaf proves quoting the command's own message pairs the
// envelope's MessageID with its Raw leaf and its real SenderJID.
func TestResolveQuoteCommandLeaf(t *testing.T) {
	const chat = "120363021212121212@g.us"
	leaf := &waE2E.Message{Conversation: proto.String("hello bot")}
	env := ingest.Envelope{MessageID: "CMD1", ChatJID: chat, SenderJID: "628111@s.whatsapp.net", Raw: leaf}
	q := resolveQuote(env, chat, "CMD1", "ignored-fallback")
	if q == nil || q.ID != "CMD1" || q.Quoted != leaf || q.Participant != "628111@s.whatsapp.net" {
		t.Fatalf("resolveQuote(command) = %+v, want CMD1/leaf/real sender", q)
	}
}

// TestResolveQuoteQuotedTarget proves quoting the message the user replied to
// pairs the Quoted.StanzaID with its own RawQuoted leaf and its own participant,
// never the command's.
func TestResolveQuoteQuotedTarget(t *testing.T) {
	const chat = "120363021212121212@g.us"
	quotedLeaf := &waE2E.Message{Conversation: proto.String("pesan lama")}
	env := ingest.Envelope{
		MessageID: "CMD2", ChatJID: chat, SenderJID: "628111@s.whatsapp.net",
		Raw: &waE2E.Message{Conversation: proto.String("cmd")},
		Quoted: &ingest.QuotedMessage{
			StanzaID: "OLD9", Participant: "628999@s.whatsapp.net", RawQuoted: quotedLeaf,
		},
	}
	q := resolveQuote(env, chat, "OLD9", "")
	if q == nil || q.ID != "OLD9" || q.Quoted != quotedLeaf || q.Participant != "628999@s.whatsapp.net" {
		t.Fatalf("resolveQuote(quoted) = %+v, want OLD9/quoted leaf/own participant", q)
	}
}

// TestResolveQuoteNeverMismatches proves a caller id that belongs to neither the
// envelope's MessageID nor its Quoted.StanzaID is quoted by id only (v1 key-only
// fallback) and never drags in another message's leaf; a wrong chat id is
// likewise leaf-safe; and a bare caller (no envelope) keeps only the id.
func TestResolveQuoteNeverMismatches(t *testing.T) {
	const chat = "120363021212121212@g.us"
	env := ingest.Envelope{
		MessageID: "CMD3", ChatJID: chat, SenderJID: "628111@s.whatsapp.net",
		Raw:    &waE2E.Message{Conversation: proto.String("cmd")},
		Quoted: &ingest.QuotedMessage{StanzaID: "OLD1", RawQuoted: &waE2E.Message{Conversation: proto.String("old")}},
	}

	// Unknown id: key-only, no leaf.
	q := resolveQuote(env, chat, "OTHER", "628777@s.whatsapp.net")
	if q == nil || q.ID != "OTHER" || q.Quoted != nil {
		t.Fatalf("unknown id = %+v, want key-only with no leaf", q)
	}
	if q.Participant != "628777@s.whatsapp.net" {
		t.Fatalf("participant = %q, want the caller fallback", q.Participant)
	}

	// Right id, wrong chat: no leaf pairing (chat must match).
	wrongChat := resolveQuote(env, "999999@g.us", "CMD3", "")
	if wrongChat == nil || wrongChat.Quoted != nil {
		t.Fatalf("wrong-chat id = %+v, want no leaf pairing", wrongChat)
	}

	// Bare caller (no envelope): id quoted, no leaf.
	bare := resolveQuote(ingest.Envelope{}, chat, "CMD3", "628111@s.whatsapp.net")
	if bare == nil || bare.Quoted != nil || bare.ID != "CMD3" {
		t.Fatalf("bare caller = %+v, want key-only", bare)
	}

	// Empty id: no quote at all (bare send).
	if resolveQuote(env, chat, "", "x") != nil {
		t.Fatal("empty id must yield no quote")
	}
}

// TestResolveQuoteUsesWireSenderAddress proves a group quote echoes the sender's
// original wire address (the LID in a LID-addressed group), preserving its
// namespace rather than substituting a canonical phone identity. PN-addressed
// groups and DMs keep the previous (canonical) participant unchanged.
func TestResolveQuoteUsesWireSenderAddress(t *testing.T) {
	const chat = "120363021212121212@g.us"
	leaf := &waE2E.Message{Conversation: proto.String("hai")}

	lidEnv := ingest.Envelope{MessageID: "CMD1", ChatJID: chat, IsGroup: true,
		SenderJID: "628111@s.whatsapp.net", SenderLID: "30168034869324@lid",
		SenderAddress: "30168034869324@lid", Raw: leaf}
	if q := resolveQuote(lidEnv, chat, "CMD1", ""); q == nil || q.Participant != "30168034869324@lid" {
		t.Fatalf("LID group quote = %+v, want participant 30168034869324@lid", q)
	}

	pnEnv := ingest.Envelope{MessageID: "CMD2", ChatJID: chat, IsGroup: true,
		SenderJID: "628111@s.whatsapp.net", SenderAddress: "628111@s.whatsapp.net", Raw: leaf}
	if q := resolveQuote(pnEnv, chat, "CMD2", ""); q == nil || q.Participant != "628111@s.whatsapp.net" {
		t.Fatalf("PN group quote = %+v, want participant 628111@s.whatsapp.net", q)
	}

	// An envelope built before SenderAddress existed still resolves by SenderJID.
	legacy := ingest.Envelope{MessageID: "CMD3", ChatJID: chat, IsGroup: true,
		SenderJID: "628111@s.whatsapp.net", Raw: leaf}
	if q := resolveQuote(legacy, chat, "CMD3", ""); q == nil || q.Participant != "628111@s.whatsapp.net" {
		t.Fatalf("legacy quote = %+v, want SenderJID fallback", q)
	}

	// DM: the participant stays the chat-addressed phone form even when the
	// stanza also carries a LID.
	dmEnv := ingest.Envelope{MessageID: "CMD4", ChatJID: "628111@s.whatsapp.net",
		SenderJID: "628111@s.whatsapp.net", SenderLID: "30168034869324@lid",
		SenderAddress: "30168034869324@lid", Raw: leaf}
	if q := resolveQuote(dmEnv, "628111@s.whatsapp.net", "CMD4", ""); q == nil || q.Participant != "628111@s.whatsapp.net" {
		t.Fatalf("DM quote = %+v, want unchanged phone participant", q)
	}
}

// TestSendMentionsKeepsExactTargets proves the explicit-mention path still sets
// exactly the requested targets (no quote-derived additions) and quotes with the
// group wire sender.
func TestSendMentionsKeepsExactTargets(t *testing.T) {
	const chat = "120363021212121212@g.us"
	var got *waE2E.Message
	w := &waAdapter{sendProto: func(_ context.Context, _ types.JID, msg *waE2E.Message, _ *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
		got = msg
		return wapkg.SendResult{}, nil
	}}
	env := ingest.Envelope{MessageID: "CMD1", ChatJID: chat, IsGroup: true,
		SenderJID: "628111@s.whatsapp.net", SenderLID: "30168034869324@lid",
		SenderAddress: "30168034869324@lid", Raw: &waE2E.Message{Conversation: proto.String("tag")}}
	ctx := dispatch.WithReplyEnvelope(context.Background(), env)
	target := "628222@s.whatsapp.net"
	if err := w.SendMentions(ctx, chat, "CMD1", "", "halo @628222", []string{target}); err != nil {
		t.Fatalf("SendMentions: %v", err)
	}
	ci := got.GetExtendedTextMessage().GetContextInfo()
	if mentions := ci.GetMentionedJID(); len(mentions) != 1 || mentions[0] != target {
		t.Fatalf("mentions = %v, want exactly [%s]", mentions, target)
	}
	if ci.GetParticipant() != "30168034869324@lid" {
		t.Fatalf("quote participant = %q, want the group wire sender", ci.GetParticipant())
	}
}

func TestSendMentionsMatchesVisibleOrExplicitHidetag(t *testing.T) {
	const chat = "120363000000000001@g.us"
	const member = "628111@s.whatsapp.net"
	candidates := []string{member, "628111:3@s.whatsapp.net", "12345@lid", chat}
	for _, tc := range []struct{ cmd, text, want string }{
		{"tagall", "halo @628111, bukan @123456", member},
		{"rhin", "halo semua", ""},
		{"h", "pengumuman", member + ",12345@lid"},
		{"hidetag", "pengumuman", member + ",12345@lid"},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			var sent *waE2E.Message
			w := &waAdapter{sendProto: revokeCapture(&sent)}
			env := ingest.Envelope{MessageID: "CMD", ChatJID: chat, IsGroup: true, Command: tc.cmd,
				SenderAddress: "12346:1@lid", Raw: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
					Text: proto.String("@12345 bangun"), ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"12345@lid"}},
				}}}
			ctx := dispatch.WithReplyEnvelope(context.Background(), env)
			if err := w.SendMentions(ctx, chat, env.MessageID, "", tc.text, candidates); err != nil {
				t.Fatal(err)
			}
			ci := sent.GetExtendedTextMessage().GetContextInfo()
			if got := strings.Join(ci.GetMentionedJID(), ","); got != tc.want {
				t.Errorf("mentions = %q, want %q", got, tc.want)
			}
			q := ci.GetQuotedMessage().GetExtendedTextMessage()
			if q.GetText() != "anggota bangun" || q.GetContextInfo() != nil || ci.GetParticipant() != "12346@lid" {
				t.Errorf("quote text=%q participant=%q", q.GetText(), ci.GetParticipant())
			}
		})
	}
}

// ── media wrappers: quote/PTT/GIF fields reach the media funnel ─────────────

// mediaCapture records the last spec handed to the injected media seam.
type mediaCapture struct{ spec wapkg.MediaSpec }

func (m *mediaCapture) fn(_ context.Context, _ types.JID, s wapkg.MediaSpec) (wapkg.SendResult, error) {
	m.spec = s
	return wapkg.SendResult{}, nil
}

// TestMediaWrappersThreadFields proves each wrapper lands the right Kind and the
// quote/PTT/GIF flags the command consumers (converter .togif, tts/mp3 audio)
// need, without a live socket.
func TestMediaWrappersThreadFields(t *testing.T) {
	const chat = "120363021212121212@g.us"
	ctx := context.Background()

	t.Run("audio ptt voice note", func(t *testing.T) {
		m := &mediaCapture{}
		w := &waAdapter{sendMedia: m.fn}
		if err := w.SendAudio(ctx, chat, "CMD1", []byte("OggS"), true); err != nil {
			t.Fatal(err)
		}
		if m.spec.Kind != wapkg.MediaKindAudio || !m.spec.PTT || m.spec.MimeType != "audio/ogg; codecs=opus" {
			t.Fatalf("spec = %+v, want PTT ogg opus", m.spec)
		}
		if m.spec.Quote == nil || m.spec.Quote.ID != "CMD1" {
			t.Fatalf("quote = %+v, want the command quote", m.spec.Quote)
		}
	})

	t.Run("audio ptt decode failure still sends", func(t *testing.T) {
		t.Setenv("FFMPEG_BINARY", filepath.Join(t.TempDir(), "missing-ffmpeg"))
		m := &mediaCapture{}
		w := &waAdapter{sendMedia: m.fn}
		corrupt := append([]byte("OggS\x00"), make([]byte, 32)...)
		corrupt = append(corrupt, []byte("OpusHead")...)
		corrupt = append(corrupt, bytes.Repeat([]byte{0xFF}, 64)...)
		if err := w.SendAudio(ctx, chat, "CMD1", corrupt, true); err != nil {
			t.Fatal(err)
		}
		if !m.spec.PTT || m.spec.Waveform != nil {
			t.Fatalf("spec = %+v, want PTT without waveform", m.spec)
		}
	})

	t.Run("audio mime ordinary no ptt", func(t *testing.T) {
		m := &mediaCapture{}
		w := &waAdapter{sendMedia: m.fn}
		if err := w.SendAudioMime(ctx, chat, "CMD1", "audio/mpeg", []byte("ID3")); err != nil {
			t.Fatal(err)
		}
		if m.spec.PTT || m.spec.MimeType != "audio/mpeg" {
			t.Fatalf("spec = %+v, want ordinary audio/mpeg, PTT off", m.spec)
		}
	})

	t.Run("video gif mp4", func(t *testing.T) {
		m := &mediaCapture{}
		w := &waAdapter{sendMedia: m.fn}
		mp4 := append([]byte{0, 0, 0, 0x20}, []byte("ftypisom")...)
		mp4 = append(mp4, make([]byte, 8)...)
		if err := w.SendVideoGif(ctx, chat, "CMD1", mp4); err != nil {
			t.Fatal(err)
		}
		if m.spec.Kind != wapkg.MediaKindVideo || !m.spec.GifPlayback || m.spec.MimeType != "video/mp4" {
			t.Fatalf("spec = %+v, want gif-playback mp4", m.spec)
		}
	})

	t.Run("document", func(t *testing.T) {
		m := &mediaCapture{}
		w := &waAdapter{sendMedia: m.fn}
		if err := w.SendDocument(ctx, chat, "CMD1", "a.mp3", "audio/mpeg", []byte("ID3\x04\x00\x00\x00\x00")); err != nil {
			t.Fatal(err)
		}
		if m.spec.Kind != wapkg.MediaKindDocument || m.spec.FileName != "a.mp3" {
			t.Fatalf("spec = %+v, want document", m.spec)
		}
	})
}

// TestSendMenuMediaBoundAndSniff proves the menu-only 32 MiB bound (above the
// generic 16 MiB cap), the MP4 sniff and that invalid input never reaches the
// send seam.
func TestSendMenuMediaBoundAndSniff(t *testing.T) {
	ctx := context.Background()
	chat := "120363021212121212@g.us"
	var calls int
	w := &waAdapter{sendMedia: func(_ context.Context, _ types.JID, s wapkg.MediaSpec) (wapkg.SendResult, error) {
		calls++
		if s.Kind != wapkg.MediaKindVideo || s.MimeType != "video/mp4" {
			t.Fatalf("spec = %+v, want mp4 video", s)
		}
		return wapkg.SendResult{}, nil
	}}

	// 20 MiB is over the generic cap but inside the menu bound.
	big := make([]byte, 20<<20)
	copy(big[4:8], "ftyp")
	if err := w.SendMenuMedia(ctx, chat, "menu", "video", big); err != nil {
		t.Fatalf("20 MiB menu video refused: %v", err)
	}
	if calls != 1 {
		t.Fatalf("send calls = %d, want 1", calls)
	}

	if err := w.SendMenuMedia(ctx, chat, "menu", "video", []byte("not-mp4")); err == nil {
		t.Fatal("non-MP4 menu video accepted")
	}
	if err := w.SendMenuMedia(ctx, chat, "menu", "video", make([]byte, (menuMediaCap)+1)); err == nil {
		t.Fatal("oversize menu video accepted")
	}
	if err := w.SendMenuMedia(ctx, chat, "menu", "image", nil); err == nil {
		t.Fatal("empty menu media accepted")
	}
	if calls != 1 {
		t.Fatalf("invalid input reached the send seam (calls=%d)", calls)
	}
}

// TestSendVideoGifRejectsNonMP4 proves a non-MP4 payload cannot claim the GIF
// playback flag. The oversize boundary is pinned by TestInlineMediaPlanBoundaries
// (a >100 MB payload would need that allocation just to reach the guard).
func TestSendVideoGifRejectsNonMP4(t *testing.T) {
	w := &waAdapter{sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
		t.Fatal("sendMedia called for invalid gif input")
		return wapkg.SendResult{}, nil
	}}
	if err := w.SendVideoGif(context.Background(), "120363021212121212@g.us", "", []byte("GIF89a-not-mp4")); err == nil || !strings.Contains(err.Error(), "not an MP4") {
		t.Fatalf("err = %v, want non-MP4 rejection", err)
	}
	if err := w.SendVideoGif(context.Background(), "120363021212121212@g.us", "", nil); err == nil || !strings.Contains(err.Error(), "empty payload") {
		t.Fatalf("err = %v, want empty payload rejection", err)
	}
}

// TestSendRichHTMLSeam proves the rich-HTML surface funnels a pre-built proto
// through the shared send seam (game_cmds.go RichHTMLSender).
func TestSendRichHTMLSeam(t *testing.T) {
	var _ richHTMLSender = (*waAdapter)(nil)
	var got *waE2E.Message
	w := &waAdapter{sendProto: func(_ context.Context, _ types.JID, m *waE2E.Message, _ *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
		got = m
		return wapkg.SendResult{}, nil
	}}
	msg := &waE2E.Message{Conversation: proto.String("rich")}
	if err := w.SendRichHTML(context.Background(), "120363021212121212@g.us", msg); err != nil {
		t.Fatal(err)
	}
	if got != msg {
		t.Fatal("rich-HTML proto not funneled through the send seam")
	}
	if err := w.SendRichHTML(context.Background(), "120363021212121212@g.us", nil); err == nil {
		t.Fatal("nil rich-HTML proto must error, not send")
	}
}

// richHTMLSender mirrors commands.RichHTMLSender's signature (that interface is
// defined in the game lane this lane does not own), so the seam is asserted
// structurally here.
type richHTMLSender interface {
	SendRichHTML(ctx context.Context, chatJID string, msg *waE2E.Message) error
}

// TestMediaMimeTruthful proves the outbound image/video MIME helpers are
// family-constrained: magic bytes win inside their family, a foreign family's
// sniff is ignored, and the fallback stays the type WhatsApp actually renders.
func TestMediaMimeTruthful(t *testing.T) {
	cases := []struct {
		name string
		got  string
		want string
	}{
		// imageMime: magic bytes win; a video sniff is ignored; fallback jpeg.
		{"image png magic", imageMime(pngPayload), "image/png"},
		{"image ignores video sniff", imageMime(webmPayload), "image/jpeg"},
		{"image fallback", imageMime([]byte("not-an-image")), "image/jpeg"},
		// videoMime: ftyp box wins; webm sniff wins; image sniff ignored.
		{"video mp4 ftyp", videoMime(append([]byte{0, 0, 0, 0x20}, []byte("ftypisom")...)), "video/mp4"},
		{"video webm sniff", videoMime(webmPayload), "video/webm"},
		{"video ignores image sniff", videoMime(pngPayload), "video/mp4"},
		{"video fallback", videoMime([]byte("junk")), "video/mp4"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Fatalf("got %q, want %q", tc.got, tc.want)
			}
		})
	}
}

// TestReactResolvesTargetIdentity proves React mirrors the reacted-to message's
// real identity through the ctx seam: reacting to a foreign group message keys
// its sender, and reacting to our own command keys fromMe=true with no sender.
func TestReactResolvesTargetIdentity(t *testing.T) {
	const chat = "120363021212121212@g.us"

	t.Run("foreign quoted target", func(t *testing.T) {
		env := ingest.Envelope{
			MessageID: "CMD1", ChatJID: chat, SenderJID: "628111@s.whatsapp.net",
			Quoted: &ingest.QuotedMessage{StanzaID: "OLD1", Participant: "628999@s.whatsapp.net"},
		}
		var got *waE2E.Message
		w := &waAdapter{sendProto: func(_ context.Context, _ types.JID, m *waE2E.Message, _ *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
			got = m
			return wapkg.SendResult{}, nil
		}}
		if err := w.React(ctxWithEnv(t, env), chat, "OLD1", "👍"); err != nil {
			t.Fatal(err)
		}
		k := got.GetReactionMessage().GetKey()
		if k.GetFromMe() || k.GetParticipant() != "628999@s.whatsapp.net" || k.GetID() != "OLD1" {
			t.Fatalf("foreign target key = %+v, want fromMe=false sender=628999 OLD1", k)
		}
	})

	t.Run("own command target", func(t *testing.T) {
		env := ingest.Envelope{MessageID: "CMD2", ChatJID: chat, SenderJID: "628111@s.whatsapp.net", IsFromMe: true}
		var got *waE2E.Message
		w := &waAdapter{sendProto: func(_ context.Context, _ types.JID, m *waE2E.Message, _ *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
			got = m
			return wapkg.SendResult{}, nil
		}}
		if err := w.React(ctxWithEnv(t, env), chat, "CMD2", "❌"); err != nil {
			t.Fatal(err)
		}
		k := got.GetReactionMessage().GetKey()
		if !k.GetFromMe() || k.GetParticipant() != "" {
			t.Fatalf("own target key = %+v, want fromMe=true no participant", k)
		}
	})

	t.Run("unresolvable target falls back to id-only", func(t *testing.T) {
		var got *waE2E.Message
		w := &waAdapter{sendProto: func(_ context.Context, _ types.JID, m *waE2E.Message, _ *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
			got = m
			return wapkg.SendResult{}, nil
		}}
		if err := w.React(context.Background(), chat, "TGT", "👍"); err != nil {
			t.Fatal(err)
		}
		k := got.GetReactionMessage().GetKey()
		if k.GetFromMe() || k.GetParticipant() != "" || k.GetID() != "TGT" {
			t.Fatalf("fallback key = %+v, want fromMe=false id-only", k)
		}
	})
}

// ctxWithEnv returns a context carrying env exactly as the dispatcher installs
// it (dispatch.withReplyEnvelope is unexported), by capturing the handler ctx
// from one real zero-cost dispatch of a no-op route.
func ctxWithEnv(t *testing.T, env ingest.Envelope) context.Context {
	t.Helper()
	db := openTestAppDB(t)
	var captured context.Context
	reg := dispatch.NewRegistry()
	if err := reg.Register(dispatch.RouteSpec{
		Name: "menu", Handler: func(hctx context.Context, cc *dispatch.CommandContext) error {
			captured = hctx
			cc.MarkEffect() // This fixture simulates completed work solely to capture the context.
			return nil
		},
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	d := &dispatch.Dispatcher{
		Router:  reg.Freeze(),
		Credits: credits.NewService(db),
		DB:      db,
		Deduper: ingest.NewDeduper(0, 0, 0),
		Reply:   noopReply{},
		Config:  func() bool { return true },
		Logger:  slog.New(slog.DiscardHandler),
	}
	env.Command = "menu"
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	if captured == nil {
		t.Fatal("handler ctx not captured")
	}
	return captured
}

// noopReply satisfies dispatch.ReplyMessenger for the capture dispatch; menu is
// zero-cost and always passes, so no reply fires.
type noopReply struct{}

func (noopReply) ReplyText(context.Context, string, string, string, string) error { return nil }
func (noopReply) React(context.Context, string, string, string) error             { return nil }
func (noopReply) RevokeMessage(context.Context, string, string, string) error     { return nil }
func (noopReply) Send(context.Context, string, *waE2E.Message) error              { return nil }

// TestQuoteSeamEndToEnd drives the REAL dispatcher so the ctx quote seam
// (dispatch.withReplyEnvelope is unexported) is proven installed and consumed:
// a zero-cost route whose handler calls the adapter's ReplyText must bubble the
// reply under the inbound command's own leaf + sender.
func TestQuoteSeamEndToEnd(t *testing.T) {
	db := openTestAppDB(t)
	const chat = "120363021212121212@g.us"
	leaf := &waE2E.Message{Conversation: proto.String("the command leaf")}

	var got *waE2E.Message
	w := &waAdapter{sendProto: func(_ context.Context, _ types.JID, m *waE2E.Message, _ *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
		got = m
		return wapkg.SendResult{}, nil
	}}

	reg := dispatch.NewRegistry()
	if err := reg.Register(dispatch.RouteSpec{
		Name: "menu", Handler: func(hctx context.Context, cc *dispatch.CommandContext) error {
			return w.ReplyText(hctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "menu balasan")
		},
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	d := &dispatch.Dispatcher{
		Router:  reg.Freeze(),
		Credits: credits.NewService(db),
		DB:      db,
		Deduper: ingest.NewDeduper(0, 0, 0),
		Reply:   w,
		Config:  func() bool { return true },
		Logger:  slog.New(slog.DiscardHandler),
	}

	env := ingest.Envelope{
		MessageID: "CMD-Z", ChatJID: chat, SenderJID: "628111@s.whatsapp.net",
		Kind: ingest.KindMessage, Command: "menu", Raw: leaf,
	}
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	ci := got.GetExtendedTextMessage().GetContextInfo()
	if ci.GetStanzaID() != "CMD-Z" || ci.GetQuotedMessage().GetConversation() != "the command leaf" || ci.GetParticipant() != "628111@s.whatsapp.net" {
		t.Fatalf("end-to-end quote = %+v, want the command leaf + sender", ci)
	}
}

// TestSendAlbumRecordsOnlyDeliveredEffect proves SendAlbum supplies the
// post-send effect evidence the dispatcher requires: only an acknowledged
// parent makes a later nil return valid. An attempted-but-unacked parent is
// no-retry evidence, not completion: it must still fail (refund) without
// inventing bot action IDs.
func TestSendAlbumRecordsOnlyDeliveredEffect(t *testing.T) {
	to := types.NewJID("120363021212121212", types.GroupServer)
	sources := []wapkg.AlbumSource{
		func(context.Context) (wapkg.MediaSpec, error) { return wapkg.MediaSpec{}, nil },
		func(context.Context) (wapkg.MediaSpec, error) { return wapkg.MediaSpec{}, nil },
	}

	cases := []struct {
		name          string
		send          func(context.Context, types.JID, []wapkg.AlbumSource) (wapkg.AlbumResult, error)
		want          dispatch.Result
		wantNoRetry   bool
		wantNoActions bool
	}{
		{
			name: "delivered",
			send: func(context.Context, types.JID, []wapkg.AlbumSource) (wapkg.AlbumResult, error) {
				return wapkg.AlbumResult{ParentID: "PARENT-1", Sent: 2}, nil
			},
			want: dispatch.ResultOK,
		},
		{
			name: "attempted-no-ack",
			send: func(context.Context, types.JID, []wapkg.AlbumSource) (wapkg.AlbumResult, error) {
				return wapkg.AlbumResult{SendAttempted: true}, errors.New("parent ack timeout")
			},
			want:          dispatch.ResultFailed,
			wantNoRetry:   true,
			wantNoActions: true,
		},
		{
			name: "pre-send",
			send: func(context.Context, types.JID, []wapkg.AlbumSource) (wapkg.AlbumResult, error) {
				return wapkg.AlbumResult{}, errors.New("prepare failed")
			},
			want: dispatch.ResultFailed,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestAppDB(t)
			w := &waAdapter{sendAlbum: tc.send, db: db}
			reg := dispatch.NewRegistry()
			var noRetry bool
			if err := reg.Register(dispatch.RouteSpec{
				Name: "menu", Handler: func(hctx context.Context, _ *dispatch.CommandContext) error {
					_, _ = w.SendAlbum(hctx, to, sources)
					noRetry = dispatch.NoRetryRequested(hctx)
					return nil // Only acknowledged delivery is effect evidence here.
				},
			}); err != nil {
				t.Fatalf("register: %v", err)
			}
			d := &dispatch.Dispatcher{
				Router:  reg.Freeze(),
				Credits: credits.NewService(db),
				DB:      db,
				Deduper: ingest.NewDeduper(0, 0, 0),
				Reply:   noopReply{},
				Config:  func() bool { return true },
				Logger:  slog.New(slog.DiscardHandler),
			}
			env := ingest.Envelope{MessageID: "ALBUM-1", ChatJID: to.String(), SenderJID: "628111111111@s.whatsapp.net", Command: "menu"}
			if got := d.Dispatch(context.Background(), env, time.Now()); got != tc.want {
				t.Fatalf("dispatch = %v, want %v", got, tc.want)
			}
			if noRetry != tc.wantNoRetry {
				t.Fatalf("no-retry = %v, want %v", noRetry, tc.wantNoRetry)
			}
			if tc.wantNoActions {
				rows, err := db.ListBotActions(context.Background(), to.String(), env.SenderJID)
				if err != nil {
					t.Fatalf("ListBotActions: %v", err)
				}
				if len(rows) != 0 {
					t.Fatalf("ambiguous attempt recorded bot actions: %+v", rows)
				}
			}
		})
	}
}
