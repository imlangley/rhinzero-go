package image

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"io"

	"github.com/disintegration/imaging"
	_ "golang.org/x/image/webp"
)

const StickerSide = 512

// ResizeFit512 resizes to fit in a 512x512 box without changing aspect ratio,
// and centers the result on a transparent 512x512 canvas.
func ResizeFit512(img image.Image) *image.NRGBA {
	bounds := img.Bounds()
	if bounds.Empty() {
		return imaging.New(StickerSide, StickerSide, color.NRGBA{})
	}
	fit := imaging.Fit(img, StickerSide, StickerSide, imaging.Lanczos)
	canvas := imaging.New(StickerSide, StickerSide, color.NRGBA{})
	return imaging.PasteCenter(canvas, fit)
}

// ApplyBurik emulates the low-resolution, noisy look used by v1's .burik
// command. Level is clamped to 1..10 and controls downscale strength.
func ApplyBurik(img image.Image, level int) *image.NRGBA {
	if level < 1 {
		level = 1
	}
	if level > 10 {
		level = 10
	}
	b := img.Bounds()
	if b.Empty() {
		return imaging.New(1, 1, color.NRGBA{})
	}
	factor := 11 - level // level=1 -> 10%, level=10 -> full resolution
	w := max(1, b.Dx()*factor/100)
	h := max(1, b.Dy()*factor/100)
	small := imaging.Resize(img, w, h, imaging.Linear)
	pixelated := imaging.Resize(small, b.Dx(), b.Dy(), imaging.NearestNeighbor)
	// A subtle blur takes off the hardest nearest-neighbor edges.
	return imaging.Blur(pixelated, float64(max(0, 5-level))*0.35)
}

// FlipHorizontal mirrors img from left to right.
func FlipHorizontal(img image.Image) *image.NRGBA { return imaging.FlipH(img) }

// Grayscale converts img to grayscale.
func Grayscale(img image.Image) *image.NRGBA { return imaging.Grayscale(img) }

// Invert inverts the RGB channels while preserving alpha.
func Invert(img image.Image) *image.NRGBA {
	out := image.NewNRGBA(img.Bounds())
	draw.Draw(out, out.Bounds(), img, img.Bounds().Min, draw.Src)
	for y := out.Bounds().Min.Y; y < out.Bounds().Max.Y; y++ {
		for x := out.Bounds().Min.X; x < out.Bounds().Max.X; x++ {
			i := out.PixOffset(x, y)
			out.Pix[i], out.Pix[i+1], out.Pix[i+2] = 255-out.Pix[i], 255-out.Pix[i+1], 255-out.Pix[i+2]
		}
	}
	return out
}

// DecodeBounded decodes a single image only after validating its dimensions.
// The input read is capped at maxBytes. DecodeConfig checks width and height
// BEFORE image.Decode allocates the pixel buffer, so a crafted 50,000x50,000
// header is rejected without ever allocating pixels.
func DecodeBounded(r io.Reader, maxBytes int64, maxDimension int) (image.Image, string, error) {
	if maxBytes <= 0 || maxDimension <= 0 {
		return nil, "", errors.New("media image: limits must be positive")
	}
	limited := &boundedReader{r: r, remaining: maxBytes}
	cfg, format, err := image.DecodeConfig(limited)
	if err != nil {
		return nil, "", err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxDimension || cfg.Height > maxDimension {
		return nil, "", errors.New("media image: dimensions exceed limit")
	}
	if limited.exceeded {
		return nil, "", errors.New("media image: input exceeds byte limit")
	}
	// DecodeConfig may have consumed bytes. Replay its prefix so the full
	// decode sees the original stream, still capped to maxBytes.
	img, format, err := image.Decode(io.MultiReader(
		bytes.NewReader(limited.prefix),
		io.LimitReader(limited.r, maxBytes-int64(len(limited.prefix))),
	))
	if err != nil {
		return nil, "", err
	}
	return img, format, nil
}

// boundedReader caps a stream at maxBytes and records the consumed prefix
// (needed to replay a header consumed by DecodeConfig).
type boundedReader struct {
	r         io.Reader
	remaining int64
	prefix    []byte
	exceeded  bool
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if b.remaining <= 0 {
		b.exceeded = true
		return 0, errors.New("media image: input exceeds byte limit")
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.r.Read(p)
	if n > 0 {
		b.remaining -= int64(n)
		b.prefix = append(b.prefix, p[:n]...)
	}
	if err != nil && n == 0 && b.remaining <= 0 {
		b.exceeded = true
		return 0, errors.New("media image: input exceeds byte limit")
	}
	return n, err
}
