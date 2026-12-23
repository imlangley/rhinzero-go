package pack

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"os"
	"strings"
	"testing"

	"github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/media"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/media/sticker"
)

// paddedSticker appends a JUNK chunk so the container stays structurally valid
// and still decodes, but its byte size grows past the WhatsApp send cap. The
// store accepts it up to the legacy-import ceiling; the bundle must not.
func paddedSticker(t *testing.T, base []byte, pad int) []byte {
	t.Helper()
	if len(base) < 12 {
		t.Fatalf("base sticker is %d bytes, want a RIFF container", len(base))
	}
	body := append([]byte(nil), base[12:]...)
	body = append(body, "JUNK"...)
	body = binary.LittleEndian.AppendUint32(body, uint32(pad))
	body = append(body, make([]byte, pad)...)
	if pad&1 == 1 {
		body = append(body, 0)
	}
	out := append([]byte("RIFF"), 0, 0, 0, 0)
	binary.LittleEndian.PutUint32(out[4:8], uint32(4+len(body)))
	out = append(out, "WEBP"...)
	return append(out, body...)
}

// squareSticker encodes one solid still at side pixels.
func squareSticker(t *testing.T, side int, shade uint8) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, side, side))
	for y := 0; y < side; y++ {
		for x := 0; x < side; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: shade, G: shade, B: shade, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode %dpx sticker: %v", side, err)
	}
	return buf.Bytes()
}

// TestBuildBundleRejectsOversizeStill proves a stored still that is valid WebP
// but over the 100 KiB send cap is refused at bundle build with the typed
// media size error, while storage keeps accepting it.
func TestBuildBundleRejectsOversizeStill(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	raw := paddedSticker(t, variantSticker(t, 3), media.MaxStickerStaticBytes)
	if err := s.Capture(ctx, chatA, raw); err != nil {
		t.Fatalf("capture padded still: %v", err)
	}
	_, err := s.BuildBundle(ctx, chatA, 1)
	var size *media.SizeError
	if !errors.As(err, &size) {
		t.Fatalf("bundle err = %v, want a typed media size error", err)
	}
	if size.Size != uint64(len(raw)) || size.Cap != int64(media.MaxStickerStaticBytes) {
		t.Fatalf("size error = %+v, want %d over %d", size, len(raw), media.MaxStickerStaticBytes)
	}
	eligible, skipped, err := s.Sendable(ctx, chatA)
	if err != nil || len(eligible) != 0 || skipped != 1 {
		t.Fatalf("oversize pack offered: %v, skipped %d, %v", eligible, skipped, err)
	}
	stored, err := s.List(ctx, chatA)
	if err != nil || len(stored) != 1 || stored[0].Total != 1 {
		t.Fatalf("preflight mutated stored pack: %v, %v", stored, err)
	}
}

// TestBuildBundleRejectsOversizeSide proves a still wider than the 512px send
// cap is refused, even though it is small in bytes and the store accepted it.
func TestBuildBundleRejectsOversizeSide(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if err := s.Capture(ctx, chatA, squareSticker(t, media.StickerSide+1, 40)); err != nil {
		t.Fatalf("capture wide still: %v", err)
	}
	_, err := s.BuildBundle(ctx, chatA, 1)
	if err == nil || !strings.Contains(err.Error(), "side cap") {
		t.Fatalf("bundle err = %v, want the side cap rejection", err)
	}
}

// longAnimation rewrites every ANMF duration of an animated WebP.
func longAnimation(t *testing.T, base []byte, frameMS int) []byte {
	t.Helper()
	out := append([]byte(nil), base...)
	end, ok := mediaimage.WebPDeclaredEnd(out)
	if !ok {
		t.Fatal("fixture is not a RIFF/WEBP container")
	}
	frames := 0
	if !mediaimage.WebPChunks(out, end, func(c mediaimage.WebPChunk) bool {
		if c.FourCC == "ANMF" && len(c.Data) >= 16 {
			c.Data[12], c.Data[13], c.Data[14] = byte(frameMS), byte(frameMS>>8), byte(frameMS>>16)
			frames++
		}
		return true
	}) || frames == 0 {
		t.Fatalf("fixture has no rewritable ANMF frames (frames=%d)", frames)
	}
	return out
}

// TestBuildBundleRejectsLongAnimation proves an animation above the 10 s send
// cap is refused with the real duration in the error, while the same fixture at
// its authored length is accepted.
func TestBuildBundleRejectsLongAnimation(t *testing.T) {
	base := fixtureSticker(t, "fixtures-animated.webp")
	if err := validateOutboundSticker(base, true); err != nil {
		t.Fatalf("valid animated fixture rejected: %v", err)
	}
	long := longAnimation(t, base, 2000) // 10 frames x 2 s = 20 s
	ms, ok := mediaimage.WebPDurationMS(long)
	if !ok || ms <= media.MaxStickerSeconds*1000 {
		t.Fatalf("rewritten fixture duration = %d,%v; want over %d ms", ms, ok, media.MaxStickerSeconds*1000)
	}
	s := newStore(t)
	ctx := context.Background()
	if err := s.Capture(ctx, chatA, long); err != nil {
		t.Fatalf("capture long animation: %v", err)
	}
	_, err := s.BuildBundle(ctx, chatA, 1)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d ms", ms)) {
		t.Fatalf("bundle err = %v, want the %d ms duration rejection", err, ms)
	}
}

// TestBuildBundleAcceptsRoundingDrift proves per-frame ms rounding just over
// 10 s (the ladder's 4/6 fps rungs) is not treated as an over-length animation.
func TestBuildBundleAcceptsRoundingDrift(t *testing.T) {
	drift := longAnimation(t, fixtureSticker(t, "fixtures-animated.webp"), 1004) // 10040 ms
	ms, ok := mediaimage.WebPDurationMS(drift)
	if !ok || ms <= media.MaxStickerSeconds*1000 {
		t.Fatalf("drift fixture duration = %d,%v; want just over %d ms", ms, ok, media.MaxStickerSeconds*1000)
	}
	if err := validateOutboundSticker(drift, true); err != nil {
		t.Fatalf("rounding drift rejected: %v", err)
	}
}

// TestBuildBundleAcceptsSendableStickers proves the guards do not reject real
// still and animated fixtures, including the EXIF-standardized 512px shape.
func TestBuildBundleAcceptsSendableStickers(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	for _, raw := range [][]byte{
		variantSticker(t, 7),
		fixtureSticker(t, "fixtures-animated.webp"),
		squareSticker(t, media.StickerSide, 60),
	} {
		if err := s.Capture(ctx, chatA, raw); err != nil {
			t.Fatalf("capture sendable sticker: %v", err)
		}
	}
	bundle, err := s.BuildBundle(ctx, chatA, 1)
	if err != nil {
		t.Fatalf("build bundle: %v", err)
	}
	defer bundle.Remove()
	if len(bundle.Stickers) != 3 || bundle.AnimatedCount != 1 {
		t.Fatalf("bundle = %d stickers, %d animated; want 3 and 1", len(bundle.Stickers), bundle.AnimatedCount)
	}
}

// TestBuildBundleAcceptsEXIFSticker proves the send guard reads the real
// dimensions of the EXIF-standardized container the maker pipeline produces
// (VP8X + EXIF + VP8/VP8L) instead of rejecting it.
func TestBuildBundleAcceptsEXIFSticker(t *testing.T) {
	raw, err := sticker.InjectEXIF(variantSticker(t, 9), sticker.Metadata{PackName: "test", Publisher: "test"})
	if err != nil {
		t.Fatalf("inject EXIF: %v", err)
	}
	if err := validateOutboundSticker(raw, false); err != nil {
		t.Fatalf("EXIF-standardized sticker rejected: %v", err)
	}
	s := newStore(t)
	ctx := context.Background()
	if err := s.Capture(ctx, chatA, raw); err != nil {
		t.Fatalf("capture EXIF sticker: %v", err)
	}
	bundle, err := s.BuildBundle(ctx, chatA, 1)
	if err != nil {
		t.Fatalf("build bundle: %v", err)
	}
	bundle.Remove()
}

// One pack with a damaged sticker file must not hide the packs that still work.
func TestSendableSkipsOnlyThePackWithADamagedFile(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	for i := 0; i < StickersPerPack+1; i++ {
		if err := s.Capture(ctx, chatA, variantSticker(t, i)); err != nil {
			t.Fatalf("capture %d: %v", i, err)
		}
	}
	refs, err := s.packRefs(ctx, chatA, 2)
	if err != nil || len(refs) != 1 {
		t.Fatalf("pack 2 refs = %v, %v", refs, err)
	}
	f, err := s.root.OpenFile(blobName(scopeKey(chatA), refs[0].Hash), os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("rusak"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	// Writing may reorder the scope by time, so either pack may hold the bad file.
	got, skipped, err := s.Sendable(ctx, chatA)
	if err != nil || len(got) != 1 || skipped != 1 {
		t.Fatalf("sendable = %+v, skipped %d, err %v; want one working pack", got, skipped, err)
	}
}
