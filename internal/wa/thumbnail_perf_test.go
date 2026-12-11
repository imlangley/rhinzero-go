package wa

// thumbnail_perf_test.go - focused evidence for the preview-path changes.
// No runtime code, no fixtures on disk, no network. The reference encoder is
// the pre-change flatten-always path; benchmarks compare it with production on
// the same host so before/after numbers are directly comparable.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/disintegration/imaging"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/proctree"
)

// thumbnailFlattenWhite is the pre-change flatten: always a fresh white RGBA
// canvas, independent of the production shortcut being measured.
func thumbnailFlattenWhite(img image.Image) image.Image {
	b := img.Bounds()
	canvas := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	draw.Draw(canvas, canvas.Bounds(), img, b.Min, draw.Over)
	return canvas
}

// thumbnailEncodeReference is the pre-change encodeThumbnailJPEG: fit, always
// flatten on white, then the unchanged 70/60/40 ladder and byte cap.
func thumbnailEncodeReference(img image.Image) ([]byte, error) {
	if img == nil {
		return nil, fmt.Errorf("empty image")
	}
	b := img.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return nil, fmt.Errorf("empty image")
	}
	work := img
	if b.Dx() > thumbnailEdge || b.Dy() > thumbnailEdge {
		work = imaging.Fit(img, thumbnailEdge, thumbnailEdge, imaging.Lanczos)
	}
	work = thumbnailFlattenWhite(work)
	for _, quality := range thumbnailJPEGQualities {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, work, &jpeg.Options{Quality: quality}); err != nil {
			return nil, fmt.Errorf("encode jpeg: %w", err)
		}
		if buf.Len() <= maxThumbnailBytes {
			return buf.Bytes(), nil
		}
	}
	return nil, fmt.Errorf("jpeg preview cannot fit %d bytes", maxThumbnailBytes)
}

func thumbnailFill(img image.Image, alpha uint8) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r := uint8((x*17 + y*31) & 0xff)
			g := uint8((x*7 + y*13) & 0xff)
			bl := uint8((x*3 + y*29) & 0xff)
			switch m := img.(type) {
			case *image.RGBA:
				m.SetRGBA(x, y, color.RGBA{R: r, G: g, B: bl, A: alpha})
			case *image.NRGBA:
				m.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: bl, A: alpha})
			case *image.YCbCr:
				yy, cb, cr := color.RGBToYCbCr(r, g, bl)
				m.Y[m.YOffset(x, y)] = yy
				ci := m.COffset(x, y)
				m.Cb[ci] = cb
				m.Cr[ci] = cr
			case *image.Gray:
				m.SetGray(x, y, color.Gray{Y: r})
			}
		}
	}
}

func thumbnailIdentityCases() []struct {
	name string
	img  image.Image
} {
	rgba := image.NewRGBA(image.Rect(0, 0, 8, 6))
	nrgba := image.NewNRGBA(image.Rect(0, 0, 8, 6))
	translucent := image.NewNRGBA(image.Rect(0, 0, 8, 6))
	ycbcr := image.NewYCbCr(image.Rect(0, 0, 8, 6), image.YCbCrSubsampleRatio444)
	gray := image.NewGray(image.Rect(0, 0, 8, 6))
	offset := image.NewNRGBA(image.Rect(3, 5, 11, 13))
	large := image.NewNRGBA(image.Rect(0, 0, 200, 150))
	for _, img := range []image.Image{rgba, nrgba, ycbcr, gray, offset, large} {
		thumbnailFill(img, 0xff)
	}
	thumbnailFill(translucent, 0x80)
	return []struct {
		name string
		img  image.Image
	}{
		{"small-rgba", rgba},
		{"small-nrgba-opaque", nrgba},
		{"small-nrgba-translucent", translucent},
		{"small-ycbcr", ycbcr},
		{"small-gray", gray},
		{"offset-bounds", offset},
		{"large-fit", large},
	}
}

func thumbnailPixels(img image.Image) []byte {
	b := img.Bounds()
	out := make([]byte, 0, b.Dx()*b.Dy()*4)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, a := img.At(x, y).RGBA()
			out = append(out, byte(r>>8), byte(g>>8), byte(bl>>8), byte(a>>8))
		}
	}
	return out
}

// The opaque RGBA fast path must be payload-identical: the JPEG bytes actually
// put on the wire stay exactly those of the old always-flatten encoder, and the
// borrowed NRGBA Pix slice stays untouched by the read-only encoder.
func TestThumbnailOpaqueAliasSameJPEG(t *testing.T) {
	for _, tc := range thumbnailIdentityCases() {
		t.Run(tc.name, func(t *testing.T) {
			before := thumbnailPixels(tc.img)
			want, err := thumbnailEncodeReference(tc.img)
			if err != nil {
				t.Fatalf("reference: %v", err)
			}
			got, err := encodeThumbnailJPEG(tc.img)
			if err != nil {
				t.Fatalf("production: %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("JPEG bytes changed: want %d bytes %x, got %d bytes %x",
					len(want), sha256.Sum256(want), len(got), sha256.Sum256(got))
			}
			if after := thumbnailPixels(tc.img); !bytes.Equal(before, after) {
				t.Error("source image was mutated")
			}
			cfg, err := jpeg.DecodeConfig(bytes.NewReader(got))
			if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > thumbnailEdge || cfg.Height > thumbnailEdge {
				t.Fatalf("thumbnail config = %dx%d, err=%v", cfg.Width, cfg.Height, err)
			}
			if err := validateJPEGThumbnail(MediaKindImage, got); err != nil {
				t.Fatalf("invalid thumbnail: %v", err)
			}
		})
	}
}

// thumbnailVideoFileReference is the pre-change ffmpeg invocation: same flags
// and bounded read, but the JPEG goes to a temp file instead of stdout.
func thumbnailVideoFileReference(ctx context.Context, data []byte, runner *ffmpeg.Runner) ([]byte, error) {
	dir, err := os.MkdirTemp(runner.TempRoot, "rhinzero-thumb-ref-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "input.bin")
	out := filepath.Join(dir, "thumb.jpg")
	if err := os.WriteFile(in, data, 0o600); err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithTimeout(ctx, thumbnailFFmpegTimeout)
	defer cancel()
	scale := fmt.Sprintf("scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease,setsar=1", thumbnailEdge, thumbnailEdge)
	argv := []string{
		"-hide_banner", "-nostdin", "-y", "-loglevel", "error",
		"-protocol_whitelist", "file,pipe",
		"-format_whitelist", thumbnailFormatWhitelist,
		"-filter_threads", "1", "-threads", "2",
		"-i", in, "-map", "0:v:0", "-frames:v", "1", "-an", "-sn",
		"-vf", scale,
		"-c:v", "mjpeg", "-q:v", "4", "-threads", "1",
		"-f", "mjpeg", "-fs", strconv.Itoa(maxThumbnailBytes + 1), out,
	}
	cmd := exec.CommandContext(runCtx, runner.Bin, argv...)
	proctree.Configure(cmd, proctree.DefaultGrace)
	stderr := &cappedBuffer{max: 4 << 10}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("reference ffmpeg: %w: %s", err, strings.TrimSpace(stderr.buf.String()))
	}
	f, err := os.Open(out)
	if err != nil {
		return nil, fmt.Errorf("reference open: %w", err)
	}
	defer f.Close()
	got, err := io.ReadAll(io.LimitReader(f, int64(maxThumbnailBytes)+1))
	if err != nil {
		return nil, err
	}
	if len(got) == 0 || len(got) > maxThumbnailBytes {
		return nil, fmt.Errorf("reference output %d bytes", len(got))
	}
	return got, nil
}

func thumbnailClip(tb testing.TB) []byte {
	tb.Helper()
	runner := ffmpeg.NewRunner()
	if !runner.Available() {
		tb.Skip("ffmpeg not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out := filepath.Join(tb.TempDir(), "clip.mp4")
	cmd := exec.CommandContext(ctx, runner.Bin, "-hide_banner", "-nostdin", "-y", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=red:s=160x120:d=0.5:r=10",
		"-c:v", "mpeg4", "-q:v", "2", "-pix_fmt", "yuv420p", "-threads", "1",
		"-movflags", "+faststart", out)
	if err := cmd.Run(); err != nil {
		tb.Fatalf("build MP4 fixture: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		tb.Fatal(err)
	}
	return data
}

// Native opt-in: the stdout capture must be byte-for-byte the same JPEG the
// old temp-file path produced. A muxer byte change is reported, not claimed as
// quality-neutral; the pixel/dimension invariants still have to hold.
func TestThumbnailVideoPipeMatchesFile(t *testing.T) {
	if os.Getenv("THUMBNAIL_PERF_NATIVE") == "" {
		t.Skip("THUMBNAIL_PERF_NATIVE not set")
	}
	data := thumbnailClip(t)
	ctx, cancel := context.WithTimeout(context.Background(), thumbnailFFmpegTimeout)
	defer cancel()
	want, err := thumbnailVideoFileReference(ctx, data, ffmpeg.NewRunner())
	if err != nil {
		t.Fatalf("file reference: %v", err)
	}
	got, err := videoThumbnailJPEG(ctx, data)
	if err != nil {
		t.Fatalf("pipe production: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("pipe JPEG differs from file reference: file=%d bytes sha=%x pipe=%d bytes sha=%x (muxer byte change; no payload-identical claim)",
			len(want), sha256.Sum256(want), len(got), sha256.Sum256(got))
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(got))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > thumbnailEdge || cfg.Height > thumbnailEdge {
		t.Fatalf("pipe thumbnail config = %dx%d, err=%v", cfg.Width, cfg.Height, err)
	}
	img, err := jpeg.Decode(bytes.NewReader(got))
	if err != nil {
		t.Fatal(err)
	}
	b := img.Bounds()
	r, g, bl, _ := img.At(b.Dx()/2, b.Dy()/2).RGBA()
	if r < 0x8000 || g > 0x4000 || bl > 0x4000 {
		t.Fatalf("pipe thumbnail centre = r=%d g=%d b=%d, want red", r, g, bl)
	}
}

func BenchmarkThumbnailEncodeIdentity(b *testing.B) {
	for _, tc := range thumbnailIdentityCases() {
		b.Run(tc.name+"/reference-flatten", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := thumbnailEncodeReference(tc.img); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(tc.name+"/production-alias", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := encodeThumbnailJPEG(tc.img); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkThumbnailVideoFileVsPipe(b *testing.B) {
	if os.Getenv("THUMBNAIL_PERF_NATIVE") == "" {
		b.Skip("THUMBNAIL_PERF_NATIVE not set")
	}
	data := thumbnailClip(b)
	ctx := context.Background()
	runner := ffmpeg.NewRunner()
	b.Run("reference-file", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := thumbnailVideoFileReference(ctx, data, runner); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("production-pipe", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := videoThumbnailJPEG(ctx, data); err != nil {
				b.Fatal(err)
			}
		}
	})
}
