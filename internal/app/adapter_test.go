package app

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/commands"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// pngPayload is a minimal valid PNG header (http.DetectContentType → image/png).
var pngPayload = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0}

// webmPayload is a minimal WebM header (http.DetectContentType → video/webm).
var webmPayload = []byte{0x1a, 0x45, 0xdf, 0xa3, 0, 0, 0, 0}

// okDownload is the injected typed-Download seam: records the leaf it got and
// returns payload.
func okDownload(payload []byte, got *whatsmeow.DownloadableMessage) func(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
	return func(_ context.Context, m whatsmeow.DownloadableMessage) ([]byte, error) {
		*got = m
		return payload, nil
	}
}

// TestDownloadMediaSelection proves the adapter downloads the quoted raw when
// the quote carries media, resolves the MIME from magic bytes (declared MIME is
// a fallback only), and errors (never empty+nil, so the command layer refunds)
// when no media is present.
func TestDownloadMediaSelection(t *testing.T) {
	quoted := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{DirectPath: proto.String("/v1/media/fake-quoted")}}
	attached := &waE2E.Message{VideoMessage: &waE2E.VideoMessage{DirectPath: proto.String("/v1/media/fake-attached")}}
	env := ingest.Envelope{
		MessageID: "m1",
		Media:     ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/webm"},
		Raw:       attached,
		Quoted: &ingest.QuotedMessage{
			Media:     ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
			RawQuoted: quoted,
		},
	}
	w := &waAdapter{}

	// 1) Quoted media wins over attached; the sniffed PNG type overrides the
	// declared image/jpeg (magic bytes are authoritative — safe contract).
	var got whatsmeow.DownloadableMessage
	w.download = okDownload(pngPayload, &got)
	data, mime, err := w.downloadMedia(context.Background(), env)
	if err != nil {
		t.Fatalf("quoted download: %v", err)
	}
	if got != quoted.GetImageMessage() {
		t.Fatalf("downloaded %v, want the quoted image leaf", got)
	}
	if len(data) == 0 {
		t.Fatal("expected non-empty payload")
	}
	if mime != "image/png" {
		t.Fatalf("mime = %q, want sniffed image/png over the declared image/jpeg", mime)
	}

	// 2) Quote without media falls back to the attached message; its declared
	// MIME is kept when it agrees with the sniffed bytes.
	env.Quoted = &ingest.QuotedMessage{Text: "just text"}
	got = nil
	w.download = okDownload(webmPayload, &got)
	_, mime, err = w.downloadMedia(context.Background(), env)
	if err != nil {
		t.Fatalf("attached download: %v", err)
	}
	if got != attached.GetVideoMessage() {
		t.Fatalf("downloaded %v, want the attached video leaf", got)
	}
	if mime != "video/webm" {
		t.Fatalf("mime = %q, want video/webm", mime)
	}

	// 3) No declared MIME anywhere: sniff from the bytes.
	env.Quoted = nil
	env.Media.MimeType = ""
	w.download = okDownload(pngPayload, &got)
	_, mime, err = w.downloadMedia(context.Background(), env)
	if err != nil {
		t.Fatalf("sniff download: %v", err)
	}
	if mime != "image/png" {
		t.Fatalf("mime = %q, want sniffed image/png", mime)
	}

	// 4) No media at all: error, nil data — the refund invariant.
	env.Raw = nil
	env.Media = ingest.MediaInfo{}
	data, mime, err = w.downloadMedia(context.Background(), env)
	if err == nil || data != nil || mime != "" {
		t.Fatalf("no-media = (%v, %q, %v), want nil data + error for the credit refund", data, mime, err)
	}
	if !strings.Contains(err.Error(), "no media") {
		t.Fatalf("error = %v, want a clear no-media message", err)
	}

	// 5) Download failure: error propagates — refund again.
	env.Raw = attached
	env.Media = ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/webm"}
	w.download = func(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
		return nil, context.DeadlineExceeded
	}
	data, _, err = w.downloadMedia(context.Background(), env)
	if err == nil || data != nil {
		t.Fatalf("failed download = (%v, %v), want nil data + error", data, err)
	}

	// 6) A view-once PTV quote wins over the current leaf and downloads its
	// typed VideoMessage (PTV is a view-once video, so the same kind/cap apply).
	ptv := &waE2E.VideoMessage{DirectPath: proto.String("/v1/media/fake-ptv"), MediaKey: []byte{1}, FileEncSHA256: []byte{2}}
	quotedPtv := &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{PtvMessage: ptv},
	}}
	env = ingest.Envelope{
		MessageID: "m2",
		Media:     ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/webm"},
		Raw:       &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: attached}},
		Quoted: &ingest.QuotedMessage{
			Media:     ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4"},
			RawQuoted: quotedPtv,
		},
	}
	got = nil
	w.download = okDownload(webmPayload, &got)
	if _, mime, err = w.downloadMedia(context.Background(), env); err != nil {
		t.Fatalf("quoted PTV download: %v", err)
	}
	if got != whatsmeow.DownloadableMessage(ptv) {
		t.Fatalf("downloaded %T, want the quoted view-once PTV leaf", got)
	}
	if mime != "video/webm" {
		t.Fatalf("mime = %q, want sniffed video/webm", mime)
	}
}

// fakeDownloader records which concrete DownloadableMessage downloadLeaf
// selected, proving the typed Download wiring (not DownloadAny) picks the leaf.
type fakeDownloader struct {
	got whatsmeow.DownloadableMessage
}

func (f *fakeDownloader) Download(_ context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error) {
	f.got = msg
	return []byte("typed"), nil
}

func TestDownloadLeafSelectsTypedMessage(t *testing.T) {
	img := &waE2E.ImageMessage{}
	vid := &waE2E.VideoMessage{}
	ptv := &waE2E.VideoMessage{}
	aud := &waE2E.AudioMessage{}
	doc := &waE2E.DocumentMessage{}
	stk := &waE2E.StickerMessage{}
	cases := []struct {
		name string
		msg  *waE2E.Message
		want whatsmeow.DownloadableMessage
	}{
		{"image", &waE2E.Message{ImageMessage: img}, img},
		{"video", &waE2E.Message{VideoMessage: vid}, vid},
		{"ptv", &waE2E.Message{PtvMessage: ptv}, ptv},
		{"audio", &waE2E.Message{AudioMessage: aud}, aud},
		{"document", &waE2E.Message{DocumentMessage: doc}, doc},
		{"sticker", &waE2E.Message{StickerMessage: stk}, stk},
	}
	for _, tc := range cases {
		f := &fakeDownloader{}
		got, err := downloadLeaf(context.Background(), f, tc.msg)
		if err != nil || string(got) != "typed" {
			t.Fatalf("%s: downloadLeaf = (%q, %v)", tc.name, got, err)
		}
		if f.got != tc.want {
			t.Fatalf("%s: selected %T, want %T", tc.name, f.got, tc.want)
		}
	}

	// Every view-once wrapper variant resolves to its inner leaf (never the
	// wrapper frame), including a view-once PTV.
	wrappers := []struct {
		name string
		make func(*waE2E.Message) *waE2E.Message
	}{
		{"view_once", func(m *waE2E.Message) *waE2E.Message {
			return &waE2E.Message{ViewOnceMessage: &waE2E.FutureProofMessage{Message: m}}
		}},
		{"view_once_v2", func(m *waE2E.Message) *waE2E.Message {
			return &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: m}}
		}},
		{"view_once_v2_extension", func(m *waE2E.Message) *waE2E.Message {
			return &waE2E.Message{ViewOnceMessageV2Extension: &waE2E.FutureProofMessage{Message: m}}
		}},
	}
	for _, wc := range wrappers {
		for _, leaf := range []struct {
			name string
			msg  *waE2E.Message
			want whatsmeow.DownloadableMessage
		}{
			{"image", &waE2E.Message{ImageMessage: img}, img},
			{"video", &waE2E.Message{VideoMessage: vid}, vid},
			{"ptv", &waE2E.Message{PtvMessage: ptv}, ptv},
		} {
			f := &fakeDownloader{}
			if _, err := downloadLeaf(context.Background(), f, wc.make(leaf.msg)); err != nil {
				t.Fatalf("%s/%s download: %v", wc.name, leaf.name, err)
			}
			if f.got != leaf.want {
				t.Fatalf("%s/%s selected %T, want %T", wc.name, leaf.name, f.got, leaf.want)
			}
		}
	}

	// No downloadable leaf keeps DownloadAny's "nothing downloadable" error.
	if _, err := downloadLeaf(context.Background(), &fakeDownloader{}, &waE2E.Message{}); !errors.Is(err, whatsmeow.ErrNothingDownloadableFound) {
		t.Fatalf("empty message err = %v, want ErrNothingDownloadableFound", err)
	}
	if _, err := downloadLeaf(context.Background(), &fakeDownloader{}, nil); !errors.Is(err, whatsmeow.ErrNothingDownloadableFound) {
		t.Fatalf("nil message err = %v, want ErrNothingDownloadableFound", err)
	}
}

// TestSendStickerCapturesSuccessfulSend proves the live capture hook records a
// freshly generated sticker after a successful send, scoped to the same chat.
func TestSendStickerCapturesSuccessfulSend(t *testing.T) {
	st := newPackStore(t)
	w := &waAdapter{
		logger:    slog.New(slog.DiscardHandler),
		packCache: st.Store,
		sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
			return wapkg.SendResult{}, nil
		},
	}
	if err := w.SendSticker(context.Background(), packChat, "quote-1", mustWebP(t, 1)); err != nil {
		t.Fatalf("send sticker: %v", err)
	}
	stats, err := st.Stats(context.Background(), packChat)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Total != 1 {
		t.Fatalf("same-chat capture total = %d, want 1", stats.Total)
	}
	other, err := st.Stats(context.Background(), "628999999999@s.whatsapp.net")
	if err != nil {
		t.Fatal(err)
	}
	if other.Total != 1 {
		t.Fatalf("other chat saw %d stickers, want the shared 1", other.Total)
	}
	// A sticker made only from text (.qc, .brat) is sent and forgotten.
	if err := w.SendSticker(commands.WithoutPack(context.Background()), packChat, "quote-2", mustWebP(t, 2)); err != nil {
		t.Fatal(err)
	}
	if after, err := st.Stats(context.Background(), packChat); err != nil || after.Total != 1 {
		t.Fatalf("pool = %d after a text sticker, want 1 (err %v)", after.Total, err)
	}
}

// TestSendStickerFailedSendNotCaptured proves a send error suppresses capture:
// a sticker that never went out must not enter the pack.
func TestSendStickerFailedSendNotCaptured(t *testing.T) {
	st := newPackStore(t)
	w := &waAdapter{
		logger:    slog.New(slog.DiscardHandler),
		packCache: st.Store,
		sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
			return wapkg.SendResult{}, errors.New("socket down")
		},
	}
	if err := w.SendSticker(context.Background(), packChat, "quote-1", mustWebP(t, 2)); err == nil {
		t.Fatal("failed send returned nil")
	}
	stats, err := st.Stats(context.Background(), packChat)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Total != 0 {
		t.Fatalf("failed send captured %d stickers, want 0", stats.Total)
	}
}

// TestSendStickerReplayNotRecaptured proves a replay (empty quote id) skips the
// capture hook even for distinct bytes, so `.pack send` replays never grow the
// pack. A different sticker is used so this tests the empty-id guard, not the
// content-address dedupe.
func TestSendStickerReplayNotRecaptured(t *testing.T) {
	st := newPackStore(t)
	w := &waAdapter{
		logger:    slog.New(slog.DiscardHandler),
		packCache: st.Store,
		sendMedia: func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error) {
			return wapkg.SendResult{}, nil
		},
	}
	if err := w.SendSticker(context.Background(), packChat, "quote-1", mustWebP(t, 3)); err != nil {
		t.Fatalf("first send: %v", err)
	}
	if err := w.SendSticker(context.Background(), packChat, "", mustWebP(t, 4)); err != nil {
		t.Fatalf("replay send: %v", err)
	}
	stats, err := st.Stats(context.Background(), packChat)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Total != 1 {
		t.Fatalf("replay recaptured: total = %d, want 1", stats.Total)
	}
}

// TestSelectDownloadable pins the typed-leaf selection to the deprecated
// DownloadAny precedence (image, video, audio, document, sticker), plus PTV:
// it is the same *waE2E.VideoMessage leaf, selected by identity.
func TestSelectDownloadable(t *testing.T) {
	ptv := &waE2E.VideoMessage{}
	cases := []struct {
		name string
		raw  *waE2E.Message
		want string
	}{
		{"image", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}, "image"},
		{"video", &waE2E.Message{VideoMessage: &waE2E.VideoMessage{}}, "video"},
		{"audio", &waE2E.Message{AudioMessage: &waE2E.AudioMessage{}}, "audio"},
		{"document", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{}}, "document"},
		{"sticker", &waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}, "sticker"},
		{
			"wrapped image",
			&waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{
				Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}},
			}},
			"image",
		},
		{"ptv", &waE2E.Message{PtvMessage: ptv}, "ptv"},
		{"text only", &waE2E.Message{Conversation: proto.String("hi")}, ""},
		{"nil", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			leaf := selectDownloadable(tc.raw)
			switch tc.want {
			case "":
				if leaf != nil {
					t.Fatalf("selectDownloadable = %T, want nil", leaf)
				}
			case "image":
				if _, ok := leaf.(*waE2E.ImageMessage); !ok {
					t.Fatalf("selectDownloadable = %T, want *waE2E.ImageMessage", leaf)
				}
			case "video":
				if _, ok := leaf.(*waE2E.VideoMessage); !ok {
					t.Fatalf("selectDownloadable = %T, want *waE2E.VideoMessage", leaf)
				}
			case "audio":
				if _, ok := leaf.(*waE2E.AudioMessage); !ok {
					t.Fatalf("selectDownloadable = %T, want *waE2E.AudioMessage", leaf)
				}
			case "document":
				if _, ok := leaf.(*waE2E.DocumentMessage); !ok {
					t.Fatalf("selectDownloadable = %T, want *waE2E.DocumentMessage", leaf)
				}
			case "sticker":
				if _, ok := leaf.(*waE2E.StickerMessage); !ok {
					t.Fatalf("selectDownloadable = %T, want *waE2E.StickerMessage", leaf)
				}
			case "ptv":
				if got, ok := leaf.(*waE2E.VideoMessage); !ok || got != ptv {
					t.Fatalf("selectDownloadable = %T, want the PTV *waE2E.VideoMessage", leaf)
				}
			}
		})
	}
}

// TestRevokeMessageRequiresOwnSender pins the merged revoke contract: our own
// phone/LID resolve to FromMe, a verified foreign sender is allowed (group
// moderation delete of another member's message), and any sender we cannot
// verify fails closed before a stanza is sent.
func TestRevokeMessageRequiresOwnSender(t *testing.T) {
	const chat = "120363000000001@g.us"
	const ownPN = "6281000000001@s.whatsapp.net"
	const ownLID = "700000000000001@lid"
	for _, tc := range []struct {
		name, sender string
		wantSend     bool
	}{
		{"empty sender (own)", "", true},
		{"own phone", ownPN, true},
		{"own device", "6281000000001:3@s.whatsapp.net", true},
		{"own LID", ownLID, true},
		{"foreign phone", "6281000000002@s.whatsapp.net", true},
		{"foreign LID", "20998877665544@lid", true},
		{"phone digits in LID namespace", "6281000000001@lid", false},
		{"LID digits in phone namespace", "700000000000001@s.whatsapp.net", false},
		{"group sender", chat, false},
		{"malformed sender", "not-a-jid", false},
		{"extra namespace", ownPN + "@other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got *waE2E.Message
			w := &waAdapter{client: fakeClientWithOwnIDs(ownPN, ownLID), sendProto: revokeCapture(&got)}
			err := w.RevokeMessage(context.Background(), chat, tc.sender, "REVOKE-1")
			if tc.wantSend {
				if err != nil {
					t.Fatalf("RevokeMessage(%q): %v", tc.sender, err)
				}
				if got == nil {
					t.Fatalf("RevokeMessage(%q) sent no stanza", tc.sender)
				}
				return
			}
			if err == nil {
				t.Fatalf("RevokeMessage(%q) succeeded; want fail-closed", tc.sender)
			}
			if got != nil {
				t.Fatalf("RevokeMessage(%q) sent a stanza before rejecting", tc.sender)
			}
		})
	}
}

// TestRevokeSender recreates the GitHub classifier table for the merged
// classifyRevokeSender: own identities collapse to EmptyJID (FromMe) and a
// typed foreign JID passes through unchanged.
func TestRevokeSender(t *testing.T) {
	const ownPN = "6281000000001@s.whatsapp.net"
	const ownLID = "700000000000001@lid"
	w := &waAdapter{client: fakeClientWithOwnIDs(ownPN, ownLID)}
	for _, tc := range []struct {
		name, in, want string
		wantErr        bool
	}{
		{"own phone", ownPN, "", false},
		{"own device", "6281000000001:3@s.whatsapp.net", "", false},
		{"own LID", ownLID, "", false},
		{"foreign phone", "6281000000002@s.whatsapp.net", "6281000000002@s.whatsapp.net", false},
		{"foreign LID", "20998877665544@lid", "20998877665544@lid", false},
		{"phone digits in LID namespace", "6281000000001@lid", "", true},
		{"LID digits in phone namespace", "700000000000001@s.whatsapp.net", "", true},
		{"group namespace", "120363000000001@g.us", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jid, _ := types.ParseJID(tc.in)
			got, err := w.classifyRevokeSender(jid)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("classifyRevokeSender(%q) = %v, nil; want error", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("classifyRevokeSender(%q): %v", tc.in, err)
			}
			if got.String() != tc.want {
				t.Fatalf("classifyRevokeSender(%q) = %q, want %q", tc.in, got.String(), tc.want)
			}
		})
	}
}

func TestGroupSetOpenAnnouncePolarity(t *testing.T) {
	var gotAnnounce bool
	var called bool
	w := &waAdapter{setAnnounce: func(_ context.Context, _ types.JID, announce bool) error {
		called, gotAnnounce = true, announce
		return nil
	}}

	if err := w.GroupSetOpen(context.Background(), "120363000000000000@g.us", false); err != nil {
		t.Fatalf("GroupSetOpen(open): %v", err)
	}
	if !called || gotAnnounce {
		t.Fatalf("open -> announce=%v, want false (group is open)", gotAnnounce)
	}
	if err := w.GroupSetOpen(context.Background(), "120363000000000000@g.us", true); err != nil {
		t.Fatalf("GroupSetOpen(close): %v", err)
	}
	if gotAnnounce != true {
		t.Fatalf("close -> announce=%v, want true (admins-only)", gotAnnounce)
	}
}

// downloadLeaf resolves msg's unwrapped leaf to its concrete downloadable type
// and calls the typed Download. Kept as a small seam for tests that prove the
// selected concrete type without a live socket.
func downloadLeaf(ctx context.Context, cli mediaDownloader, msg *waE2E.Message) ([]byte, error) {
	leaf := selectDownloadable(msg)
	if leaf == nil {
		return nil, whatsmeow.ErrNothingDownloadableFound
	}
	return cli.Download(ctx, leaf)
}

// mediaDownloader is the typed-download seam onto *whatsmeow.Client; the
// interface lets a test prove which concrete message type is selected without
// a live socket (client.Download fits it directly).
type mediaDownloader interface {
	Download(context.Context, whatsmeow.DownloadableMessage) ([]byte, error)
}
