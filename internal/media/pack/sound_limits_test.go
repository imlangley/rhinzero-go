package pack

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media"
)

// TestSoundCaptureBounds pins the pack import ceilings to the shared policy and
// proves the over-cap rejections name the actual size and the limit.
func TestSoundCaptureBounds(t *testing.T) {
	if MaxStoredStickerBytes != media.MaxPackStickerBytes || MaxStoredSoundBytes != media.MaxPackSoundBytes {
		t.Fatalf("pack caps = %d/%d, want shared %d/%d",
			MaxStoredStickerBytes, MaxStoredSoundBytes, media.MaxPackStickerBytes, media.MaxPackSoundBytes)
	}
	s := newStore(t)
	defer s.Close()
	ctx := context.Background()
	webp := variantSticker(t, 1)
	waveform := bytes.Repeat([]byte{1}, 64)

	over := make([]byte, MaxStoredSoundBytes+1)
	err := s.CaptureSound(ctx, chatA, webp, over, 1200, waveform)
	if err == nil {
		t.Fatal("over-cap sound audio accepted")
	}
	for _, want := range []string{strconv.Itoa(MaxStoredSoundBytes + 1), strconv.Itoa(MaxStoredSoundBytes)} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("sound audio error %q missing %q", err, want)
		}
	}

	tooLong := uint32(media.MaxStickerSeconds*1000 + 1)
	err = s.CaptureSound(ctx, chatA, webp, over[:10], tooLong, waveform)
	if err == nil || !strings.Contains(err.Error(), strconv.Itoa(int(tooLong))) {
		t.Fatalf("over-length sound duration error = %v, want %d ms named", err, tooLong)
	}
}
