package app

import (
	"bytes"
	"context"
	"image"
	"math/rand/v2"
	"os/exec"
	"testing"

	"github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/media"
)

// The boot-wired encoder must bring a real oversize still under the limit.
func TestPackCacheShrinksARealOversizeSticker(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	img := image.NewNRGBA(image.Rect(0, 0, 512, 512))
	rng := rand.New(rand.NewPCG(3, 4)) //nolint:gosec // deterministic test pixels
	for y := range 512 {
		for x := range 512 {
			i := img.PixOffset(x, y)
			n := uint8(rng.UintN(40)) // photo-like: gradient plus light noise
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = uint8(x/3)+n, uint8(y/3)+n, 90+n, 255
		}
	}
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	if buf.Len() <= media.MaxStickerStaticBytes {
		t.Fatalf("fixture is only %d bytes", buf.Len())
	}
	store, err := OpenPackCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	out, err := store.Shrink(context.Background(), buf.Bytes())
	if err != nil || len(out) == 0 || len(out) > media.MaxStickerStaticBytes {
		t.Fatalf("shrunk %d to %d bytes, %v", buf.Len(), len(out), err)
	}
	t.Logf("shrunk %d to %d bytes", buf.Len(), len(out))
}
