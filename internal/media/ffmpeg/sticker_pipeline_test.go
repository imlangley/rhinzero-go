package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media/sticker"
	"golang.org/x/image/webp"
)

func realRunner(t *testing.T) *Runner {
	t.Helper()
	r := NewRunner()
	if !r.Available() {
		t.Skip("ffmpeg not installed on this host")
	}
	r.TempRoot = t.TempDir()
	return r
}

// TestNoiseLadderConvergesUnderBudget proves the predictor/ladder converges on
// genuinely high-detail motion (mandelbrot), not on flat testsrc bars.
func TestNoiseLadderConvergesUnderBudget(t *testing.T) {
	r := realRunner(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "noise.mp4")
	cmd := exec.Command(r.Bin, "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "mandelbrot=size=640x480:rate=15", "-t", "4",
		"-pix_fmt", "yuv420p", "-c:v", "libx264", "-preset", "veryfast", "-f", "mp4", src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture ffmpeg failed: %v: %s", err, out)
	}
	video, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	out, tier, err := ConvertToSticker(ctx, video, true, sticker.Metadata{PackName: "p", Publisher: "a"})
	if err != nil {
		t.Fatalf("ladder did not converge: %v", err)
	}
	if len(out) > MaxStickerBytes {
		t.Fatalf("output %d bytes exceeds %d", len(out), MaxStickerBytes)
	}
	if tier.DurationSeconds <= 0 {
		t.Fatalf("animated tier must report its duration: %+v", tier)
	}
}

// TestEncoderErrorOnRungSurfacesWrapped makes the rung the search actually
// reaches fail while a best-oversize attempt already exists; the deadline must
// surface honestly instead of the old "video too complex" lie.
func TestEncoderErrorOnRungSurfacesWrapped(t *testing.T) {
	base := tinyWebp(t)
	oversized := paddedWebp(t, base, 600*1024)
	lastRung := animatedLadder[len(animatedLadder)-1]
	encode := func(ctx context.Context, tier Tier, seconds float64) ([]byte, error) {
		if seconds == 1 {
			return append([]byte(nil), oversized...), nil // probe succeeds
		}
		if tier == lastRung {
			return nil, context.DeadlineExceeded
		}
		return append([]byte(nil), oversized...), nil
	}
	_, _, err := ladderAnimated(context.Background(), encode, nil, sticker.Metadata{PackName: "p", Publisher: "a"})
	if err == nil {
		t.Fatal("expected an error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline not wrapped: %v", err)
	}
	if strings.Contains(err.Error(), "too complex") {
		t.Fatalf("encoder error was masked as too complex: %v", err)
	}
}

// TestStretchFillsSquareCorners: a 16:9 source is stretched to a 512 square
// canvas, so the corners are fully opaque (operator asked for a distorted fill).
func TestStretchFillsSquareCorners(t *testing.T) {
	cwebpAbsent(t)
	r := realRunner(t)
	img := image.NewNRGBA(image.Rect(0, 0, 640, 360))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	var src bytes.Buffer
	if err := png.Encode(&src, img); err != nil {
		t.Fatal(err)
	}
	out, err := r.EncodeImageToWebP(context.Background(), src.Bytes(), Tier{MaxSide: 512, Quality: 80})
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := webp.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if b := decoded.Bounds(); b.Dx() != 512 || b.Dy() != 512 {
		t.Fatalf("output %dx%d, want 512x512", b.Dx(), b.Dy())
	}
	if _, _, _, a := color.NRGBAModel.Convert(decoded.At(0, 0)).RGBA(); a != 0xffff {
		t.Fatalf("corner alpha = %d, want opaque (stretched fill)", a)
	}
}

// TestLargeStaticPhotoFits: a 3000x2000 photo must converge to a 512 square
// under the byte budget instead of erroring permanently.
func TestLargeStaticPhotoFits(t *testing.T) {
	cwebpAbsent(t)
	realRunner(t) // skip when ffmpeg is absent
	img := image.NewNRGBA(image.Rect(0, 0, 3000, 2000))
	for y := 0; y < 2000; y++ {
		for x := 0; x < 3000; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x % 256), G: uint8(y % 256), B: uint8((x * y) % 256), A: 255})
		}
	}
	var src bytes.Buffer
	if err := jpeg.Encode(&src, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	out, _, err := ConvertToSticker(ctx, src.Bytes(), false, sticker.Metadata{PackName: "p", Publisher: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > MaxStickerBytes {
		t.Fatalf("output %d bytes exceeds %d", len(out), MaxStickerBytes)
	}
	decoded, err := webp.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if b := decoded.Bounds(); b.Dx() != 512 || b.Dy() != 512 {
		t.Fatalf("output %dx%d, want 512x512", b.Dx(), b.Dy())
	}
}
