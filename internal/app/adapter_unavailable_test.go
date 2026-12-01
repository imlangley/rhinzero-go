package app

import (
	"context"
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
)

// TestDownloadMediaUnavailablePreflight proves a leaf with no DirectPath is
// refused BEFORE the downloader runs, tagged with both the shared no-work
// sentinel and the underlying whatsmeow cause. Both the attached leaf and a
// text-only frame quoting a dead stub must take this path.
func TestDownloadMediaUnavailablePreflight(t *testing.T) {
	cases := []struct {
		name string
		env  ingest.Envelope
	}{
		{
			name: "attached no direct path",
			env: ingest.Envelope{
				MessageID: "m-attached",
				Media:     ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
				Raw:       &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}},
			},
		},
		{
			name: "quoted dead stub",
			env: ingest.Envelope{
				MessageID: "m-quoted",
				Raw:       &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{}},
				Quoted: &ingest.QuotedMessage{
					Media:     ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
					RawQuoted: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}},
				},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			w := &waAdapter{download: func(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
				called = true
				return pngPayload, nil
			}}
			_, _, err := w.downloadMedia(context.Background(), tc.env)
			if called {
				t.Fatal("downloader ran for a payload with no direct path")
			}
			if !errors.Is(err, commands.ErrMediaUnavailable) {
				t.Fatalf("err = %v, want errors.Is(commands.ErrMediaUnavailable)", err)
			}
			if !errors.Is(err, whatsmeow.ErrNoURLPresent) {
				t.Fatalf("err = %v, want the underlying ErrNoURLPresent cause preserved", err)
			}
		})
	}
}

// TestDownloadMediaErrorClassification pins exactly which download errors are
// unavailable (no-work) and which stay genuine failures: a dead URL maps, but
// auth, cancellation, timeouts and crypto mismatch must keep their real cause
// and never be swallowed into a "media unavailable" hint.
func TestDownloadMediaErrorClassification(t *testing.T) {
	leaf := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{DirectPath: ptrString("/v1/media/leaf")}}
	cases := []struct {
		name        string
		downloadErr error
		unavailable bool
	}{
		{"404", whatsmeow.ErrMediaDownloadFailedWith404, true},
		{"410", whatsmeow.ErrMediaDownloadFailedWith410, true},
		{"no url", whatsmeow.ErrNoURLPresent, true},
		{"403 stays auth failure", whatsmeow.ErrMediaDownloadFailedWith403, false},
		{"timeout stays transient", context.DeadlineExceeded, false},
		{"cancel stays cancellation", context.Canceled, false},
		{"hmac stays corruption", whatsmeow.ErrInvalidMediaHMAC, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := &waAdapter{download: func(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
				return nil, tc.downloadErr
			}}
			env := ingest.Envelope{
				MessageID: "m1",
				Media:     ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
				Raw:       leaf,
			}
			_, _, err := w.downloadMedia(context.Background(), env)
			if got := errors.Is(err, commands.ErrMediaUnavailable); got != tc.unavailable {
				t.Fatalf("ErrMediaUnavailable = %v, want %v (err=%v)", got, tc.unavailable, err)
			}
			if !errors.Is(err, tc.downloadErr) {
				t.Fatalf("err = %v, want original cause %v preserved", err, tc.downloadErr)
			}
		})
	}
}
