package image

import (
	"bytes"
	"errors"
	"image"
	"image/color"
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

// ApplyBurik is the v1 full-res deepfry look (helpers/Events/maker.js .burik
// image path): pixelate via a temporary downscale, then resharpen to the
// ORIGINAL dimensions — the output is never smaller than the input. Level
// (clamped 1..10) controls pixelation strength only, not output size.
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
	// Pixelate: down to (11-level)% then back up at the source size.
	factor := 11 - level // level=1 -> 10%, level=10 -> full resolution
	w := max(1, b.Dx()*factor/100)
	h := max(1, b.Dy()*factor/100)
	small := imaging.Resize(img, w, h, imaging.Linear)
	out := imaging.Resize(small, b.Dx(), b.Dy(), imaging.NearestNeighbor)
	// Deepfry finish: saturate, sharpen, extra contrast — no dimension loss.
	out = imaging.AdjustSaturation(out, 140)
	out = imaging.Sharpen(out, 1.5)
	out = imaging.AdjustContrast(out, 20)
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
