package ffmpeg

// Focused output-identity checks for the two native reductions in this batch:
// the opaque flatten fast path (convert-jpeg) and one staging write shared by
// the probe and the transcode (convert video/audio, burik, normalize). Every
// case compares against the pre-change behaviour instead of trusting the shape.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// referenceFlattenOnWhite is the pre-optimization composite: fill white, then
// blend Over. flattenOnWhite must return these exact pixels.
func referenceFlattenOnWhite(img image.Image) *image.RGBA {
	b := img.Bounds()
	canvas := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	draw.Draw(canvas, canvas.Bounds(), img, b.Min, draw.Over)
	return canvas
}

func assertSamePixels(t *testing.T, got image.Image, want *image.RGBA) {
	t.Helper()
	if got.Bounds() != want.Bounds() {
		t.Fatalf("bounds = %v, want %v", got.Bounds(), want.Bounds())
	}
	for y := want.Bounds().Min.Y; y < want.Bounds().Max.Y; y++ {
		for x := want.Bounds().Min.X; x < want.Bounds().Max.X; x++ {
			gr, gg, gb, ga := got.At(x, y).RGBA()
			wr, wg, wb, wa := want.At(x, y).RGBA()
			if gr != wr || gg != wg || gb != wb || ga != wa {
				t.Fatalf("pixel (%d,%d) = (%d,%d,%d,%d), want (%d,%d,%d,%d)",
					x, y, gr, gg, gb, ga, wr, wg, wb, wa)
			}
		}
	}
}

func TestFlattenOnWhiteMatchesReference(t *testing.T) {
	opaque := image.NewNRGBA(image.Rect(0, 0, 37, 23))
	translucent := image.NewNRGBA(image.Rect(0, 0, 37, 23))
	for y := 0; y < 23; y++ {
		for x := 0; x < 37; x++ {
			opaque.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 7), G: uint8(y * 11), B: uint8(x + y), A: 255})
			translucent.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 7), G: uint8(y * 11), B: uint8(x + y), A: uint8(x*5 + y*3)})
		}
	}
	// The JPEG decoder's concrete type: YCbCr.Opaque is a constant true, so the
	// fast path must still produce the same bytes as the Over-on-white blend.
	ycbcr := image.NewYCbCr(image.Rect(0, 0, 37, 23), image.YCbCrSubsampleRatio420)
	for i := range ycbcr.Y {
		ycbcr.Y[i] = uint8(i * 13)
	}
	for i := range ycbcr.Cb {
		ycbcr.Cb[i] = uint8(128 + i%64)
		ycbcr.Cr[i] = uint8(128 - i%64)
	}

	for _, tc := range []struct {
		name string
		img  image.Image
	}{
		{"opaque-nrgba", opaque},
		{"translucent-nrgba", translucent},
		{"opaque-ycbcr", ycbcr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertSamePixels(t, flattenOnWhite(tc.img), referenceFlattenOnWhite(tc.img))
		})
	}
}

// TestConvertJPEGBytesMatchReference pins the final JPEG bytes for both flatten
// branches: the opaque fast path must encode exactly what the old white+Over
// canvas produced.
func TestConvertJPEGBytesMatchReference(t *testing.T) {
	opaque := image.NewNRGBA(image.Rect(0, 0, 64, 48))
	translucent := image.NewNRGBA(image.Rect(0, 0, 64, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 64; x++ {
			opaque.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 4), G: uint8(y * 5), B: uint8(x ^ y), A: 255})
			translucent.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 4), G: uint8(y * 5), B: uint8(x ^ y), A: uint8(x*4 + y*2)})
		}
	}
	encode := func(img image.Image) []byte {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	var jpegSrc bytes.Buffer
	if err := jpeg.Encode(&jpegSrc, opaque, &jpeg.Options{Quality: 92}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		src  []byte
	}{
		{"opaque-png", encode(opaque)},
		{"translucent-png", encode(translucent)},
		{"opaque-jpeg-ycbcr", jpegSrc.Bytes()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoded, err := jpegOrPNGDecode(tc.src)
			if err != nil {
				t.Fatal(err)
			}
			w := &limitWriter{limit: MaxConvertOutputBytes}
			if err := jpeg.Encode(w, referenceFlattenOnWhite(decoded), &jpeg.Options{Quality: 90}); err != nil {
				t.Fatal(err)
			}
			got, err := Convert(context.Background(), tc.src, FormatJPEG)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, w.buf.Bytes()) {
				t.Fatalf("Convert(JPEG) = %d bytes, reference = %d bytes; output bytes changed", len(got), w.buf.Len())
			}
		})
	}
}

// jpegOrPNGDecode mirrors the decoder Convert reaches for these fixtures.
func jpegOrPNGDecode(src []byte) (image.Image, error) {
	if len(src) >= 2 && src[0] == 0xFF && src[1] == 0xD8 {
		return jpeg.Decode(bytes.NewReader(src))
	}
	return png.Decode(bytes.NewReader(src))
}

// TestStageSourceRoundTrip proves one staging write holds the exact payload and
// that its dir is removed afterwards.
func TestStageSourceRoundTrip(t *testing.T) {
	payload := []byte("native payload \x00\x01\x02")
	dir, path, err := stageSource(context.Background(), "rhinzero-test-", payload)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if filepath.Dir(path) != dir {
		t.Fatalf("path %q is not inside dir %q", path, dir)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("staged bytes = %q, want %q", got, payload)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("staged dir still present after cleanup: %v", err)
	}
}

func TestStageSourceCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dir, path, err := stageSource(ctx, "rhinzero-test-", []byte("x"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if dir != "" || path != "" {
		t.Fatalf("canceled staging returned dir=%q path=%q", dir, path)
	}
}

// TestBurikStagingFailureClassification pins the outcome class of a staging IO
// failure. Burik used to wrap every staging/probe error as ErrBurikInput except
// context causes; the shared one-write stageSource error must keep that class
// instead of surfacing as a generic media failure (dispatch/billing reads it).
func TestBurikStagingFailureClassification(t *testing.T) {
	t.Run("stage-io-failure-is-input", func(t *testing.T) {
		// t.TempDir needs the real temp dir, so build the blocker before TMP*.
		blocker := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TMPDIR", blocker)
		t.Setenv("TMP", blocker)
		t.Setenv("TEMP", blocker)
		if d, err := os.MkdirTemp(os.TempDir(), "rhinzero-stage-probe-"); err == nil {
			_ = os.RemoveAll(d)
			t.Fatalf("test setup: temp dir %q still allows MkdirTemp", os.TempDir())
		}
		_, err := Burik(context.Background(), []byte("not-media"), FormatJPEG, false)
		if !errors.Is(err, ErrBurikInput) {
			t.Fatalf("staging failure = %v, want ErrBurikInput", err)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("staging failure leaked a context cause: %v", err)
		}
	})
	t.Run("canceled-keeps-context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := Burik(ctx, []byte("not-media"), FormatJPEG, false)
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrBurikInput) {
			t.Fatalf("canceled = %v, want context.Canceled without ErrBurikInput", err)
		}
	})
	t.Run("deadline-keeps-context", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		_, err := Burik(ctx, []byte("not-media"), FormatJPEG, false)
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrBurikInput) {
			t.Fatalf("deadline = %v, want DeadlineExceeded without ErrBurikInput", err)
		}
	})
	t.Run("wrapper-keeps-context", func(t *testing.T) {
		for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
			err := burikProbeError(fmt.Errorf("stage: %w", cause))
			if !errors.Is(err, cause) || errors.Is(err, ErrBurikInput) {
				t.Fatalf("burikProbeError(%v) = %v, want %v without ErrBurikInput", cause, err, cause)
			}
		}
		if err := burikProbeError(errors.New("disk full")); !errors.Is(err, ErrBurikInput) {
			t.Fatalf("burikProbeError(io) = %v, want ErrBurikInput", err)
		}
	})
}
