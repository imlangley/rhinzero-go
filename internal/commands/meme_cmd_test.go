// meme_cmd_test.go — `.s` / `.smeme` routing: `.s` alone is a plain sticker,
// `.s teks` and `.s atas|bawah` render a meme (single text at the bottom), and
// `.smeme` still requires text.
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
	"google.golang.org/protobuf/proto"
)

// runMemeHandler dispatches one maker command against a fresh fake media
// adapter and returns the sent stickers and the handler error.
func runMemeHandler(t *testing.T, cmd, args string) (*fakeMedia, error) {
	return runMemeHandlerMime(t, cmd, args, "image/png")
}

// runMemeHandlerMime is runMemeHandler with a chosen download MIME so a test can
// exercise the image-only single-text guard.
func runMemeHandlerMime(t *testing.T, cmd, args, mime string) (*fakeMedia, error) {
	t.Helper()
	media := &fakeMedia{}
	d := &Deps{Media: media, DownloadMedia: func(ctx context.Context, env ingest.Envelope) ([]byte, string, error) {
		data, _, err := fakeDownloader(ctx, env)
		return data, mime, err
	}}
	handler := d.stickerCmd("")
	if cmd == "smeme" {
		handler = d.smemeCmd()
	}
	cc := &dispatch.CommandContext{Envelope: converterEnvelope(cmd, ingest.MediaImage, nil, args)}
	return media, handler(context.Background(), cc)
}

func TestSplitMemeText(t *testing.T) {
	cases := []struct {
		raw, top, bottom string
	}{
		{"", "", ""},
		{"   ", "", ""},
		{"atas", "", "atas"},
		{"  atas  ", "", "atas"},
		{"atas|bawah", "atas", "bawah"},
		{" atas | bawah ", "atas", "bawah"},
		{"atas|", "atas", ""},
		{"|atas", "atas", ""},
		{" | atas ", "atas", ""},
		{"|", "", ""},
		{"a|b|c", "a", "b|c"},
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			top, bottom := splitMemeText(tc.raw)
			if top != tc.top || bottom != tc.bottom {
				t.Fatalf("splitMemeText(%q) = (%q, %q), want (%q, %q)", tc.raw, top, bottom, tc.top, tc.bottom)
			}
		})
	}
}

func TestStickerPlainWithoutPipe(t *testing.T) {
	for _, args := range []string{"", "   "} {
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

// TestStickerSingleTextRendersBottomMeme pins the operator choice: one text
// without `|` is drawn at the bottom, on both `.s` and `.smeme`.
func TestStickerSingleTextRendersBottomMeme(t *testing.T) {
	plain, err := runMemeHandler(t, "s", "")
	if err != nil {
		t.Fatal(err)
	}
	single, err := runMemeHandler(t, "s", "atas")
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if len(single.stickers) != 1 {
		t.Fatalf("stickers = %d, want 1", len(single.stickers))
	}
	if bytes.Equal(plain.stickers[0], single.stickers[0]) {
		t.Fatal("`.s atas` matches the plain sticker; single text was not drawn")
	}
	// The leading-pipe shorthand places text at the top, unlike plain text.
	top, err := runMemeHandler(t, "s", "|atas")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(top.stickers[0], single.stickers[0]) {
		t.Fatal("`.s atas` matches `.s |atas`; top and bottom text must differ")
	}
	explicitTop, err := runMemeHandler(t, "s", "atas|")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(top.stickers[0], explicitTop.stickers[0]) {
		t.Fatal("`.s |atas` differs from `.s atas|`; leading pipe did not place text at the top")
	}
	smeme, err := runMemeHandler(t, "smeme", "atas")
	if err != nil {
		t.Fatalf("err = %v, want nil (usage must not fire)", err)
	}
	if !bytes.Equal(smeme.stickers[0], single.stickers[0]) {
		t.Fatal(".smeme and .s single text differ; they must share the meme renderer")
	}
}

// TestStickerSingleTextUsesContentNotDeclaredMime pins the document policy: a
// real PNG declared application/octet-stream (the WhatsApp "document" shape) is
// still an image, so single text draws the meme. The declared MIME no longer
// decides.
func TestStickerSingleTextUsesContentNotDeclaredMime(t *testing.T) {
	plain, err := runMemeHandler(t, "s", "")
	if err != nil {
		t.Fatal(err)
	}
	text, err := runMemeHandlerMime(t, "s", "atas", "application/octet-stream")
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if len(text.stickers) != 1 {
		t.Fatalf("stickers = %d, want 1", len(text.stickers))
	}
	if bytes.Equal(plain.stickers[0], text.stickers[0]) {
		t.Fatal("document PNG with single text was not drawn as a meme")
	}
}

// TestMemePipeFormsStillRender keeps every explicit pipe form working on both
// routes: both sides, top only, bottom only and extra pipes.
func TestMemePipeFormsStillRender(t *testing.T) {
	for _, cmd := range []string{"s", "smeme"} {
		for _, args := range []string{"atas|bawah", "atas|", "|bawah", "a|b|c"} {
			t.Run(cmd+"/"+args, func(t *testing.T) {
				media, err := runMemeHandler(t, cmd, args)
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				if len(media.stickers) != 1 {
					t.Fatalf("stickers = %d, want 1", len(media.stickers))
				}
			})
		}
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
				StanzaID:      proto.String("QUOTED1"),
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
