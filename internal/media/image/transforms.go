package image

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"

	"github.com/disintegration/imaging"
	"github.com/imlangley/rhinzero-go/internal/media"
	_ "golang.org/x/image/webp"
)

// StickerSide is the shared 512px sticker canvas; the alias keeps this package
// from drifting from the media policy.
const StickerSide = media.StickerSide

// ResizeFit512 stretches the image to exactly 512x512. The operator asked for a
// distorted 1:1 fill, matching v1's `scale=512:512` sticker behaviour.
func ResizeFit512(img image.Image) *image.NRGBA {
	if img.Bounds().Empty() {
		return imaging.New(StickerSide, StickerSide, color.NRGBA{})
	}
	return imaging.Resize(img, StickerSide, StickerSide, imaging.Lanczos)
}

// checkBounds rejects a declared size whose side exceeds maxDimension or whose
// area exceeds the shared pixel budget. maxDimension <= 0 checks the area only,
// for callers that accept any side as long as the pixel count stays bounded.
func checkBounds(width, height, maxDimension int) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("media image: invalid dimensions %dx%d", width, height)
	}
	if maxDimension > 0 && (width > maxDimension || height > maxDimension) {
		return fmt.Errorf("media image: dimensions exceed limit (%dx%d over the %dpx side cap)", width, height, maxDimension)
	}
	if px := int64(width) * int64(height); px > int64(media.MaxInlineImagePixels) {
		return fmt.Errorf("media image: %dx%d (%d px) exceeds the %d px cap", width, height, px, media.MaxInlineImagePixels)
	}
	return nil
}

// DecodeBounded decodes a single image only after validating its dimensions.
// The input read is capped at maxBytes. DecodeConfig checks width and height
// and the pixel budget BEFORE image.Decode allocates the pixel buffer, so a
// crafted 50,000x50,000 header is rejected without ever allocating pixels.
func DecodeBounded(r io.Reader, maxBytes int64, maxDimension int) (image.Image, string, error) {
	if maxBytes <= 0 || maxDimension <= 0 {
		return nil, "", errors.New("media image: limits must be positive")
	}
	limited := &boundedReader{r: r, remaining: maxBytes}
	cfg, _, err := image.DecodeConfig(limited)
	if err != nil {
		return nil, "", err
	}
	if err := checkBounds(cfg.Width, cfg.Height, maxDimension); err != nil {
		return nil, "", err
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

// ConfigBounded reads only the image header and applies the same byte,
// dimension and pixel guards as DecodeBounded, without allocating the pixel
// buffer. maxDimension <= 0 keeps the shared pixel cap alone, for callers that
// accept any side as long as the area stays bounded (image compression
// downscales, so it must reject a pixel bomb before ffmpeg decodes it).
func ConfigBounded(r io.Reader, maxBytes int64, maxDimension int) (width, height int, err error) {
	if maxBytes <= 0 || maxDimension < 0 {
		return 0, 0, errors.New("media image: limits must be positive")
	}
	limited := &boundedReader{r: r, remaining: maxBytes}
	cfg, _, err := image.DecodeConfig(limited)
	if err != nil {
		return 0, 0, err
	}
	if err := checkBounds(cfg.Width, cfg.Height, maxDimension); err != nil {
		return 0, 0, err
	}
	if limited.exceeded {
		return 0, 0, errors.New("media image: input exceeds byte limit")
	}
	return cfg.Width, cfg.Height, nil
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
