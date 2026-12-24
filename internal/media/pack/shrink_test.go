package pack

import (
	"bytes"
	"context"
	"image"
	"math/rand/v2"
	"testing"

	"github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/media"
)

// oversizeSticker is a valid 512px still far over the 100 KiB send limit.
func oversizeSticker(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 512, 512))
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // deterministic test pixels
	for i := range img.Pix {
		img.Pix[i] = uint8(rng.UintN(256))
		if i%4 == 3 {
			img.Pix[i] = 255
		}
	}
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	if buf.Len() <= media.MaxStickerStaticBytes {
		t.Fatalf("fixture is only %d bytes", buf.Len())
	}
	return buf.Bytes()
}

func TestOversizeStillIsShrunkNotRefused(t *testing.T) {
	s, ctx := openStoreAt(t, t.TempDir()), context.Background()
	big, small, normal := oversizeSticker(t), variantSticker(t, 1), variantSticker(t, 2)
	for _, w := range [][]byte{big, normal} {
		if err := s.Capture(ctx, chatA, w); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.BuildBundle(ctx, chatA, 1); err == nil {
		t.Fatal("an oversize sticker must not be sent as is")
	}

	calls := 0
	s.Shrink = func(context.Context, []byte) ([]byte, error) { calls++; return small, nil }
	packs, skipped, err := s.Sendable(ctx, chatA)
	if err != nil || len(packs) != 1 || packs[0].Total != 2 || skipped != 0 || calls != 0 {
		t.Fatalf("listing = %+v, skipped %d, shrinks %d, %v", packs, skipped, calls, err)
	}
	b, err := s.BuildBundle(ctx, chatA, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Remove()
	names := map[string]bool{}
	for _, ref := range b.Stickers {
		names[ref.FileName] = true
	}
	if len(names) != 2 || !names[sha256Hex(small)+blobSuffix] || !names[sha256Hex(normal)+blobSuffix] || calls != 1 {
		t.Fatalf("entries = %v, shrinks %d", names, calls)
	}
	if got, err := s.Sticker(ctx, chatA, sha256Hex(big)); err != nil || !bytes.Equal(got, small) {
		t.Fatalf("random reply sticker = %d bytes, %v", len(got), err)
	}
	if raw, err := s.readBlob(scopeKey(chatA), sha256Hex(big)); err != nil || !bytes.Equal(raw, big) {
		t.Fatalf("stored original changed: %d bytes, %v", len(raw), err)
	}
}
