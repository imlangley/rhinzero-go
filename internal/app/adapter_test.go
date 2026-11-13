package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
)

// pngPayload is a minimal valid PNG header (http.DetectContentType → image/png).
var pngPayload = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0}

// okDownload is the injected typed-Download seam: records the leaf it got and
// returns pngPayload.
func okDownload(got *whatsmeow.DownloadableMessage) func(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
	return func(_ context.Context, m whatsmeow.DownloadableMessage) ([]byte, error) {
		*got = m
		return pngPayload, nil
	}
}

// TestDownloadMediaSelection proves the adapter downloads the quoted raw when
// the quote carries media, prefers the declared MIME, and errors (never
// empty+nil, so the command layer refunds) when no media is present.
func TestDownloadMediaSelection(t *testing.T) {
	quoted := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}
	attached := &waE2E.Message{VideoMessage: &waE2E.VideoMessage{}}
	env := ingest.Envelope{
		MessageID: "m1",
		Media:     ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4"},
		Raw:       attached,
		Quoted: &ingest.QuotedMessage{
			Media:     ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
			RawQuoted: quoted,
		},
	}
	w := &waAdapter{}

	// 1) Quoted media wins over attached; declared quoted MIME returned.
	var got whatsmeow.DownloadableMessage
	w.download = okDownload(&got)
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
	if mime != "image/jpeg" {
		t.Fatalf("mime = %q, want declared image/jpeg", mime)
	}

	// 2) Quote without media falls back to the attached message + its MIME.
	env.Quoted = &ingest.QuotedMessage{Text: "just text"}
	got = nil
	_, mime, err = w.downloadMedia(context.Background(), env)
	if err != nil {
		t.Fatalf("attached download: %v", err)
	}
	if got != attached.GetVideoMessage() {
		t.Fatalf("downloaded %v, want the attached video leaf", got)
	}
	if mime != "video/mp4" {
		t.Fatalf("mime = %q, want declared video/mp4", mime)
	}

	// 3) No declared MIME anywhere: sniff from the bytes.
	env.Quoted = nil
	env.Media.MimeType = ""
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
	env.Media = ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4"}
	w.download = func(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
		return nil, context.DeadlineExceeded
	}
	data, _, err = w.downloadMedia(context.Background(), env)
	if err == nil || data != nil {
		t.Fatalf("failed download = (%v, %v), want nil data + error", data, err)
	}
}

// TestSelectDownloadable pins the typed-leaf selection to the deprecated
// DownloadAny precedence (image, video, audio, document, sticker). PTV stays
// unsupported because DownloadAny never handled it.
func TestSelectDownloadable(t *testing.T) {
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
		{"ptv unsupported", &waE2E.Message{PtvMessage: &waE2E.VideoMessage{}}, ""},
		{"text only", &waE2E.Message{Conversation: ptrString("hi")}, ""},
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
			}
		})
	}
}

func ptrString(s string) *string { return &s }

func TestRevokeMessageRequiresOwnSender(t *testing.T) {
	own := types.NewJID("6281000000001", types.DefaultUserServer)
	ownLID := types.NewJID("700000000000001", types.HiddenUserServer)
	chat := "120363000000001@g.us"
	for _, tc := range []struct {
		name, sender string
		wantSend     bool
	}{
		{"own phone", own.String(), true},
		{"own device", "6281000000001:3@s.whatsapp.net", true},
		{"own LID", ownLID.String(), true},
		{"foreign phone", "6281000000002@s.whatsapp.net", false},
		{"phone digits in LID namespace", "6281000000001@lid", false},
		{"LID digits in phone namespace", "700000000000001@s.whatsapp.net", false},
		{"unknown sender", "", false},
		{"group sender", chat, false},
		{"malformed sender", "not-a-jid", false},
		{"extra namespace", own.String() + "@other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sender := &wapkg.Sender{}
			w := &waAdapter{sender: sender, client: &whatsmeow.Client{Store: &wastore.Device{ID: &own, LID: ownLID}}}
			err := w.RevokeMessage(context.Background(), chat, tc.sender, "REVOKE-1")
			if tc.wantSend {
				if !errors.Is(err, whatsmeow.ErrNotConnected) {
					t.Fatal("valid own revoke did not reach the shared sender")
				}
			} else if err == nil || errors.Is(err, whatsmeow.ErrNotConnected) {
				t.Fatal("untrusted or foreign sender reached the shared sender")
			}
		})
	}
}

// TestRevokeSender requires explicit personal provenance; unknown input fails closed.
func TestRevokeSender(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"628111111111@s.whatsapp.net", "628111111111@s.whatsapp.net"},
		{"628111111111:3@s.whatsapp.net", "628111111111:3@s.whatsapp.net"},
		{"111111111111111@lid", "111111111111111@lid"},
		{"120363000000000000@g.us", ""},
		{"status@broadcast", ""},
		{"not-a-jid", ""},
		{"", ""},
	}
	for _, tc := range cases {
		jid, err := revokeSender(tc.in)
		got := jid.String()
		if tc.want == "" {
			if err == nil || got != "" {
				t.Errorf("revokeSender(%q) must refuse invalid provenance", tc.in)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("revokeSender(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestGroupSetOpenAnnouncePolarity pins the v1 semantic (group.js: open ->
// announcement=false, close -> announcement=true) so the argument can never
// silently invert again.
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
