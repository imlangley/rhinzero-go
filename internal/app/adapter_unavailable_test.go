package app

import (
	"context"
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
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

// TestDownloadMediaViewOnceMissingCryptoUnavailable proves a metadata-only
// view-once frame (path present, crypto keys absent) is refused before the
// downloader and tagged as the shared no-work sentinel. A quoted target is
// classified by its own wrapper, not the command frame's.
func TestDownloadMediaViewOnceMissingCryptoUnavailable(t *testing.T) {
	viewOnce := func(leaf *waE2E.Message) *waE2E.Message {
		return &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: leaf}}
	}
	image := func(key, enc []byte) *waE2E.Message {
		return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			DirectPath: proto.String("/v1/media/viewonce"), MediaKey: key, FileEncSHA256: enc,
		}}
	}
	cases := []struct {
		name string
		env  ingest.Envelope
	}{
		{
			name: "attached no keys",
			env: ingest.Envelope{
				MessageID: "vo-none", IsViewOnce: true,
				Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
				Raw:   viewOnce(image(nil, nil)),
			},
		},
		{
			name: "attached media key only",
			env: ingest.Envelope{
				MessageID: "vo-key", IsViewOnce: true,
				Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
				Raw:   viewOnce(image([]byte{1}, nil)),
			},
		},
		{
			name: "attached enc hash only",
			env: ingest.Envelope{
				MessageID: "vo-enc", IsViewOnce: true,
				Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
				Raw:   viewOnce(image(nil, []byte{2})),
			},
		},
		{
			name: "quoted view-once no keys",
			env: ingest.Envelope{
				MessageID: "vo-quoted",
				Raw:       &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{}},
				Quoted: &ingest.QuotedMessage{
					Media:     ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
					RawQuoted: viewOnce(image(nil, nil)),
				},
			},
		},
		{
			name: "direct quoted view-once no keys",
			env: ingest.Envelope{
				MessageID: "vo-direct-quoted",
				Quoted: &ingest.QuotedMessage{
					Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
					RawQuoted: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
						DirectPath: proto.String("/v1/media/viewonce"), ViewOnce: proto.Bool(true),
					}},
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
				t.Fatal("downloader ran for a view-once frame without crypto keys")
			}
			if !errors.Is(err, commands.ErrMediaUnavailable) {
				t.Fatalf("err = %v, want errors.Is(commands.ErrMediaUnavailable)", err)
			}
		})
	}
}

// TestDownloadMediaViewOnceValidCryptoDownloads proves a complete view-once
// leaf still downloads normally.
func TestDownloadMediaViewOnceValidCryptoDownloads(t *testing.T) {
	leaf := &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{
			DirectPath: proto.String("/v1/media/viewonce"), MediaKey: []byte{1}, FileEncSHA256: []byte{2},
		},
	}}}
	called := false
	w := &waAdapter{download: func(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
		called = true
		return pngPayload, nil
	}}
	env := ingest.Envelope{
		MessageID: "vo-valid", IsViewOnce: true,
		Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
		Raw:   leaf,
	}
	data, _, err := w.downloadMedia(context.Background(), env)
	if err != nil {
		t.Fatalf("downloadMedia: %v", err)
	}
	if !called || len(data) == 0 {
		t.Fatalf("downloader called=%v data=%d, want a real payload", called, len(data))
	}
}

// TestDownloadMediaOrdinaryMissingCryptoStillDownloads keeps the guard scoped
// to view-once: ordinary media without keys keeps the existing behavior.
func TestDownloadMediaOrdinaryMissingCryptoStillDownloads(t *testing.T) {
	leaf := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{DirectPath: proto.String("/v1/media/ordinary")}}
	called := false
	w := &waAdapter{download: func(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
		called = true
		return pngPayload, nil
	}}
	env := ingest.Envelope{
		MessageID: "ordinary",
		Media:     ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/jpeg"},
		Raw:       leaf,
	}
	if _, _, err := w.downloadMedia(context.Background(), env); err != nil {
		t.Fatalf("downloadMedia: %v", err)
	}
	if !called {
		t.Fatal("ordinary media was refused by the view-once guard")
	}
}

// TestDownloadMediaErrorClassification pins exactly which download errors are
// unavailable (no-work) and which stay genuine failures: a dead URL maps, but
// auth, cancellation, timeouts and crypto mismatch must keep their real cause
// and never be swallowed into a "media unavailable" hint.
func TestDownloadMediaErrorClassification(t *testing.T) {
	leaf := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{DirectPath: proto.String("/v1/media/leaf")}}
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
