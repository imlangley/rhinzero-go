package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"

	"github.com/HugoSmits86/nativewebp"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/media/sticker"
	"golang.org/x/image/webp"
)

// TierUsed reports which ladder rung produced the final output.
type TierUsed struct {
	Index   int
	Tier    Tier
	Encoder string // "ffmpeg" or "purego"
}

// MaxStickerBytes is the WhatsApp hard limit for a single sticker WebP.
const MaxStickerBytes = 500 * 1024

// MaxVideoStickerSeconds is WhatsApp's own animated-sticker spec ceiling.
const MaxVideoStickerSeconds = 10

// EXIFSizeReserveBytes is headroom kept for the EXIF chunk when sizing ladder
// targets (v1: EXIF_SIZE_RESERVE_BYTES).
const EXIFSizeReserveBytes = 2048

// ConvertToSticker steps down the quality ladder until the resulting WebP +
// injected EXIF fits within the WhatsApp byte budget.
//
// For video/gif input (isVideo) it uses the animated ladder via ffmpeg.
// For static images it first tries the pure-Go fast path (sub-50ms, no
// external process) and falls back to ffmpeg's static ladder only when the
// pure-Go result does not fit.
func ConvertToSticker(ctx context.Context, inputBytes []byte, isVideo bool, meta sticker.Metadata) ([]byte, TierUsed, error) {
	if len(inputBytes) == 0 {
		return nil, TierUsed{}, errors.New("ffmpeg: empty input")
	}

	if !isVideo {
		if out, tier, ok := pureGoStaticSticker(inputBytes, meta); ok {
			return out, tier, nil
		}
		r := NewRunner()
		if !r.Available() {
			return nil, TierUsed{}, errors.New("ffmpeg: static image exceeded pure-Go budget and ffmpeg is unavailable")
		}
		out, tier, err := ladderStatic(ctx, func(c context.Context, tier Tier) ([]byte, error) {
			return r.EncodeImageToWebP(c, inputBytes, tier.Quality)
		}, inputBytes, meta)
		if err != nil {
			return nil, TierUsed{}, err
		}
		return out, tier, nil
	}

	r := NewRunner()
	if !r.Available() {
		return nil, TierUsed{}, errors.New("ffmpeg: binary unavailable for animated sticker")
	}
	out, tier, err := ladderAnimated(ctx, func(c context.Context, tier Tier) ([]byte, error) {
		return r.EncodeVideoToWebP(c, inputBytes, tier, MaxVideoStickerSeconds)
	}, inputBytes, meta)
	if err != nil {
		return nil, TierUsed{}, err
	}
	return out, tier, nil
}

// pureGoStaticSticker encodes a static image without ffmpeg. Returns ok=false
// when the image is animated or the encoded output exceeds the budget.
func pureGoStaticSticker(src []byte, meta sticker.Metadata) ([]byte, TierUsed, bool) {
	decoded, err := decodeStaticImage(src)
	if err != nil {
		return nil, TierUsed{}, false
	}
	fit := mediaimage.ResizeFit512(decoded)
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, fit, &nativewebp.Options{
		UseExtendedFormat: true,
		CompressionLevel:  nativewebp.BestCompression,
	}); err != nil {
		return nil, TierUsed{}, false
	}
	out, err := sticker.InjectEXIF(buf.Bytes(), meta)
	if err != nil {
		return nil, TierUsed{}, false
	}
	if len(out) > MaxStickerBytes {
		return nil, TierUsed{}, false
	}
	return out, TierUsed{Index: 0, Tier: Tier{MaxSide: 512, Quality: 80}, Encoder: "purego"}, true
}

// decodeStaticImage decodes a still PNG/JPEG/WebP; animated sources (GIF,
// animated WebP) error out so the caller falls through to ffmpeg, which owns
// all animation. src is an in-memory buffer so each decoder attempt sees the
// full input.
func decodeStaticImage(src []byte) (image.Image, error) {
	if len(src) >= 3 && bytes.Equal(src[:3], []byte("GIF")) {
		return nil, errors.New("animated input not supported by the pure-Go path")
	}
	if len(src) >= 12 && bytes.Equal(src[:4], []byte("RIFF")) && bytes.Equal(src[8:12], []byte("WEBP")) {
		// stdlib image/webp only decodes still (VP8/VP8L-lossless) WebP;
		// animated containers make it error, which is exactly the gate we want.
		return webp.Decode(bytes.NewReader(src))
	}
	if img, err := png.Decode(bytes.NewReader(src)); err == nil {
		return img, nil
	}
	if img, err := jpeg.Decode(bytes.NewReader(src)); err == nil {
		return img, nil
	}
	return nil, errors.New("unsupported static image format")
}

// ladderStatic walks the static rungs via encode (ffmpeg or a fake in tests).
func ladderStatic(
	ctx context.Context,
	encode func(ctx context.Context, tier Tier) ([]byte, error),
	src []byte, // unused by the ladder itself; kept for symmetry/logging
	meta sticker.Metadata,
) ([]byte, TierUsed, error) {
	_ = src
	for i, tier := range staticLadder {
		webp, err := encode(ctx, tier)
		if err != nil {
			return nil, TierUsed{}, err
		}
		out, err := sticker.InjectEXIF(webp, meta)
		if err != nil {
			return nil, TierUsed{}, err
		}
		if len(out) <= MaxStickerBytes {
			return out, TierUsed{Index: i, Tier: tier, Encoder: "ffmpeg"}, nil
		}
	}
	return nil, TierUsed{}, errors.New("ffmpeg: static image does not fit the WhatsApp sticker budget")
}

// ladderAnimated walks the animated rungs via encode (v1 videoToWebp).
func ladderAnimated(
	ctx context.Context,
	encode func(ctx context.Context, tier Tier) ([]byte, error),
	src []byte,
	meta sticker.Metadata,
) ([]byte, TierUsed, error) {
	_ = src
	var smallestOver []byte
	var smallestTier TierUsed

	for i, tier := range animatedLadder {
		webp, err := encode(ctx, tier)
		if err != nil {
			if smallestOver != nil {
				break // a later rung failed; keep the best previous result
			}
			return nil, TierUsed{}, err
		}
		out, err := sticker.InjectEXIF(webp, meta)
		if err != nil {
			return nil, TierUsed{}, err
		}
		if len(out) <= MaxStickerBytes {
			return out, TierUsed{Index: i, Tier: tier, Encoder: "ffmpeg"}, nil
		}
		if smallestOver == nil || len(out) < len(smallestOver) {
			smallestOver = out
			smallestTier = TierUsed{Index: i, Tier: tier, Encoder: "ffmpeg"}
		}
	}
	if smallestOver != nil {
		return nil, smallestTier, fmt.Errorf(
			"ffmpeg: video too complex for a sticker under %d bytes (best attempt %d bytes at side=%d fps=%d q=%d)",
			MaxStickerBytes, len(smallestOver), smallestTier.Tier.MaxSide, smallestTier.Tier.FPS, smallestTier.Tier.Quality,
		)
	}
	return nil, TierUsed{}, errors.New("ffmpeg: all ladder rungs failed")
}
