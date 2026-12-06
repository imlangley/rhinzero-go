// sticker_input_test.go — content classification for the sticker families.
// The matrix proves a real image/video is accepted from its bytes (not its
// filename or declared MIME) and spoofed/non-media payloads are refused, so
// "sent as document" support cannot be faked by an .mp4 extension.
package commands

import (
	"context"
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestSniffStickerInputByContent(t *testing.T) {
	png, _, err := fakeDownloader(context.Background(), ingest.Envelope{})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		data []byte
		want stickerInputKind
	}{
		{"png", png, stickerInputStill},
		{"jpeg", []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0, 0, 0}, stickerInputStill},
		{"webp", []byte("RIFF\x00\x00\x00\x00WEBPVP8 "), stickerInputStill},
		{"gif", []byte("GIF89a"), stickerInputGIF},
		{"mp4-ftyp", tinyMP4(), stickerInputVideo},
		{"webm-ebml", append([]byte{0x1A, 0x45, 0xDF, 0xA3}, make([]byte, 8)...), stickerInputVideo},
		{"avi", []byte("RIFF\x00\x00\x00\x00AVI "), stickerInputVideo},
		{"mpeg-ts", append([]byte{0x47}, make([]byte, 11)...), stickerInputVideo},
		{"text", []byte("just some text"), stickerInputNone},
		{"pdf", []byte("%PDF-1.7 not an image"), stickerInputNone},
		{"empty", nil, stickerInputNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sniffStickerInput(tc.data); got != tc.want {
				t.Fatalf("sniffStickerInput(%s) = %d, want %d", tc.name, got, tc.want)
			}
		})
	}
	// A real payload over the converter input cap is refused before any decode.
	oversized := make([]byte, ffmpeg.MaxConvertInputBytes+1)
	copy(oversized, png)
	if got := sniffStickerInput(oversized); got != stickerInputNone {
		t.Fatalf("oversized = %d, want none", got)
	}
}

// TestStickerDocumentInputMatrix drives the maker routes with MediaDocument, the
// shape WhatsApp uses for "send as file". Accepted rows must send exactly one
// sticker; rejected rows must be a single UsageError with no send and no media
// failure (so the dispatcher refunds fully).
func TestStickerDocumentInputMatrix(t *testing.T) {
	png, _, err := fakeDownloader(context.Background(), ingest.Envelope{})
	if err != nil {
		t.Fatal(err)
	}
	text := []byte("not media at all")
	cases := []struct {
		name      string
		cmd       string
		args      string
		data      []byte
		run       func(*Deps) dispatch.HandlerFunc
		wantUsage bool
	}{
		{"s-image", "s", "", png, func(d *Deps) dispatch.HandlerFunc { return d.stickerCmd("") }, false},
		{"swm-image", "swm", "pack", png, func(d *Deps) dispatch.HandlerFunc { return d.stickerCmd("wm") }, false},
		{"smeme-image", "smeme", "atas", png, func(d *Deps) dispatch.HandlerFunc { return d.smemeCmd() }, false},
		{"s-text-spoof", "s", "", text, func(d *Deps) dispatch.HandlerFunc { return d.stickerCmd("") }, true},
		{"smeme-text-spoof", "smeme", "atas", text, func(d *Deps) dispatch.HandlerFunc { return d.smemeCmd() }, true},
		{"triggered-text-spoof", "triggered", "", text, func(d *Deps) dispatch.HandlerFunc { return d.triggeredCmd() }, true},
		{"smeme-video-rejected", "smeme", "atas", tinyMP4(), func(d *Deps) dispatch.HandlerFunc { return d.smemeCmd() }, true},
		{"triggered-video-rejected", "triggered", "", tinyMP4(), func(d *Deps) dispatch.HandlerFunc { return d.triggeredCmd() }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			media := &fakeMedia{}
			d := &Deps{Media: media, DownloadMedia: mediaDownload(tc.data, "application/octet-stream")}
			cc := &dispatch.CommandContext{Envelope: converterEnvelope(tc.cmd, ingest.MediaDocument, nil, tc.args)}
			err := tc.run(d)(context.Background(), cc)
			if tc.wantUsage {
				var usage *dispatch.UsageError
				if !errors.As(err, &usage) || usage.Message == "" || len(media.stickers) != 0 || cc.MediaFailed() {
					t.Fatalf("err=%v stickers=%d failed=%v, want one usage error and no send", err, len(media.stickers), cc.MediaFailed())
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if len(media.stickers) != 1 {
				t.Fatalf("stickers = %d, want 1", len(media.stickers))
			}
		})
	}
}

// TestStickerDocumentVideoAccepted proves a real video sent as a document feeds
// the animated ladder. Silent video keeps the meme renderer out of the picture,
// so `.s teks` must still produce the plain sticker (no image decode).
func TestStickerDocumentVideoAccepted(t *testing.T) {
	video := soundVideoFixture(t, 1, false)
	media := &fakeMedia{}
	d := &Deps{Media: media, DownloadMedia: mediaDownload(video, "application/octet-stream")}
	cc := &dispatch.CommandContext{Envelope: converterEnvelope("s", ingest.MediaDocument, nil, "atas")}
	if err := d.stickerCmd("")(context.Background(), cc); err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(media.stickers) != 1 {
		t.Fatalf("stickers = %d, want 1", len(media.stickers))
	}
}

// TestSoundStickerDocumentInput covers the sound sticker's document handling: an
// image document is a no-work usage (not a video), and a real video+audio
// document is accepted and sent.
func TestSoundStickerDocumentInput(t *testing.T) {
	png, _, err := fakeDownloader(context.Background(), ingest.Envelope{})
	if err != nil {
		t.Fatal(err)
	}
	media := &soundMediaFake{}
	d := &Deps{Media: media, DownloadMedia: mediaDownload(png, "application/octet-stream")}
	cc := &dispatch.CommandContext{Envelope: converterEnvelope("ss", ingest.MediaDocument, nil, "")}
	var usage *dispatch.UsageError
	if err := d.soundStickerCmd()(context.Background(), cc); !errors.As(err, &usage) || media.calls != 0 || cc.MediaFailed() {
		t.Fatalf("image document = %v calls=%d failed=%v", err, media.calls, cc.MediaFailed())
	}

	video := soundVideoFixture(t, 1, true)
	media = &soundMediaFake{}
	d = &Deps{Media: media, DownloadMedia: mediaDownload(video, "application/octet-stream")}
	cc = &dispatch.CommandContext{Envelope: converterEnvelope("ss", ingest.MediaDocument, nil, "")}
	if err := d.soundStickerCmd()(context.Background(), cc); err != nil {
		t.Fatalf("video document = %v", err)
	}
	if media.calls != 1 {
		t.Fatalf("send calls = %d, want 1", media.calls)
	}
}
