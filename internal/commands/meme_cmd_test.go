// meme_cmd_test.go — `.s` / `.smeme` routing: `.s` alone is a plain sticker,
// `.s atas|bawah` renders a meme, and `.smeme` still requires text.
package commands

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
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
