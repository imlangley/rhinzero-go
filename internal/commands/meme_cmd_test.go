// meme_cmd_test.go — `.s` / `.smeme` routing: `.s` alone is a plain sticker,
// `.s atas|bawah` renders a meme, and `.smeme` still requires text.
package commands

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// runMemeHandler dispatches one maker command against a fresh fake media
// adapter and returns the sent stickers and the handler error.
func runMemeHandler(t *testing.T, cmd, args string) (*fakeMedia, error) {
	t.Helper()
	media := &fakeMedia{}
	d := &Deps{Media: media, DownloadMedia: fakeDownloader}
	handler := d.stickerCmd("")
	if cmd == "smeme" {
		handler = d.smemeCmd()
	}
	cc := &dispatch.CommandContext{Envelope: converterEnvelope(cmd, ingest.MediaImage, nil, args)}
	return media, handler(context.Background(), cc)
}

func TestStickerPlainWithoutPipe(t *testing.T) {
	for _, args := range []string{"", "atas"} {
		t.Run("args="+args, func(t *testing.T) {
			media, err := runMemeHandler(t, "s", args)
			if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if len(media.stickers) != 1 {
				t.Fatalf("stickers = %d, want 1", len(media.stickers))
			}
		})
	}
}

func TestStickerSingleTextIsNotMeme(t *testing.T) {
	plain, err := runMemeHandler(t, "s", "")
	if err != nil {
		t.Fatal(err)
	}
	single, err := runMemeHandler(t, "s", "atas")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain.stickers[0], single.stickers[0]) {
		t.Fatal("`.s atas` rendered a meme; want the plain sticker path")
	}
}

func TestStickerPipeRendersMeme(t *testing.T) {
	plain, err := runMemeHandler(t, "s", "")
	if err != nil {
		t.Fatal(err)
	}
	meme, err := runMemeHandler(t, "s", "atas|bawah")
	if err != nil {
		t.Fatalf("err = %v, want nil (usage must not fire)", err)
	}
	var usage *dispatch.UsageError
	if errors.As(err, &usage) {
		t.Fatalf("unexpected usage error: %q", usage.Message)
	}
	if len(meme.stickers) != 1 {
		t.Fatalf("stickers = %d, want 1", len(meme.stickers))
	}
	if bytes.Equal(plain.stickers[0], meme.stickers[0]) {
		t.Fatal("`.s atas|bawah` matches the plain sticker; meme text was not drawn")
	}
}

func TestSmemeRequiresText(t *testing.T) {
	downloads := 0
	media := &fakeMedia{}
	d := &Deps{Media: media, DownloadMedia: func(context.Context, ingest.Envelope) ([]byte, string, error) {
		downloads++
		return fakeDownloader(context.Background(), ingest.Envelope{})
	}}
	cc := &dispatch.CommandContext{Envelope: converterEnvelope("smeme", ingest.MediaImage, nil, "")}
	err := d.smemeCmd()(context.Background(), cc)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || usage.Message == "" {
		t.Fatalf("err = %v, want a usage error", err)
	}
	if len(media.stickers) != 0 || downloads != 0 {
		t.Fatalf("stickers = %d, downloads = %d, want 0/0", len(media.stickers), downloads)
	}
}

func TestSmemePipeStillWorks(t *testing.T) {
	smeme, err := runMemeHandler(t, "smeme", "atas|bawah")
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if len(smeme.stickers) != 1 {
		t.Fatalf("stickers = %d, want 1", len(smeme.stickers))
	}
	sticker, err := runMemeHandler(t, "s", "atas|bawah")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(smeme.stickers[0], sticker.stickers[0]) {
		t.Fatal(".smeme and .s atas|bawah differ; they must share the meme renderer")
	}
}

// TestStickerViewOnceCurrentAndQuoted starts from the real inbound wrapper
// shapes and runs ingest.Normalize before the handler: a current view-once image
// carrying the `.s` caption, and an ordinary `.s` reply whose ContextInfo quotes
// a view-once image. The handler must convert through the existing download ->
// ffmpeg -> send path exactly once, and a quoted leaf must not fabricate the
// current frame's IsViewOnce privacy flag.
func TestStickerViewOnceCurrentAndQuoted(t *testing.T) {
	if !ffmpeg.NewRunner().Available() {
		t.Skip("FFmpeg unavailable: real sticker conversion not exercised")
	}
	self := types.NewJID("628111111111", types.DefaultUserServer)
	command := ".s"
	viewOnceImage := func() *waE2E.Message {
		return &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: &command}},
		}}
	}
	cases := []struct {
		name         string
		raw          *waE2E.Message
		wantViewOnce bool
		wantQuoted   bool
	}{
		{"current", viewOnceImage(), true, false},
		{"quoted", &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: &command,
			ContextInfo: &waE2E.ContextInfo{
				StanzaID:      strPtr("QUOTED1"),
				QuotedMessage: viewOnceImage(),
			},
		}}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			evt := &events.Message{
				Info: types.MessageInfo{
					MessageSource: types.MessageSource{Chat: self, Sender: self},
					ID:            "VO-" + tc.name,
				},
				Message: tc.raw,
			}
			env, decision, reason := ingest.Normalize(evt, ingest.NormalizeOptions{Prefixes: []string{"."}})
			if decision != ingest.DecisionNext || env.Command != "s" {
				t.Fatalf("Normalize = %d (%s) command %q, want next .s", decision, reason, env.Command)
			}
			if env.IsViewOnce != tc.wantViewOnce {
				t.Errorf("IsViewOnce = %v, want %v", env.IsViewOnce, tc.wantViewOnce)
			}
			if tc.wantQuoted {
				q := env.Quoted
				if q == nil || q.Media.Kind != ingest.MediaImage ||
					q.RawQuoted.GetViewOnceMessageV2() == nil {
					t.Fatalf("Quoted = %+v, want image with the view-once wrapper preserved", q)
				}
				if env.Media.Kind != ingest.MediaNone {
					t.Errorf("Media = %v, want none for a quoted-only .s", env.Media.Kind)
				}
			} else if env.Media.Kind != ingest.MediaImage || env.Raw.GetImageMessage() == nil {
				t.Fatalf("Media = %v, want the unwrapped image leaf", env.Media.Kind)
			}

			downloads := 0
			media := &fakeMedia{}
			d := &Deps{Media: media, DownloadMedia: func(ctx context.Context, got ingest.Envelope) ([]byte, string, error) {
				downloads++
				if got.IsViewOnce != tc.wantViewOnce {
					t.Errorf("download IsViewOnce = %v, want %v", got.IsViewOnce, tc.wantViewOnce)
				}
				if tc.wantQuoted {
					if got.Quoted == nil || got.Quoted.RawQuoted.GetViewOnceMessageV2() == nil {
						t.Errorf("download lost the quoted view-once wrapper: %+v", got.Quoted)
					}
				} else if got.Raw.GetImageMessage() == nil {
					t.Errorf("download lost the current image leaf")
				}
				return fakeDownloader(ctx, got)
			}}
			cc := &dispatch.CommandContext{Envelope: env}
			if err := d.stickerCmd("")(context.Background(), cc); err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if downloads != 1 || len(media.stickers) != 1 {
				t.Fatalf("downloads = %d, stickers = %d, want 1/1", downloads, len(media.stickers))
			}
			if sticker := media.stickers[0]; !bytes.HasPrefix(sticker, []byte("RIFF")) || !bytes.Contains(sticker, []byte("WEBP")) {
				t.Fatalf("sent %d bytes, want a WebP sticker", len(sticker))
			}
		})
	}
}
