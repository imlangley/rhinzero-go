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
	// DurationSeconds is the animation length actually encoded (0 for stills).
	// The sound-sticker path trims its Opus track to this same length.
	DurationSeconds float64
}

// MaxStaticStickerBytes is WhatsApp's published static-sticker ceiling
// (100 KiB); the animated ceiling is MaxStickerBytes.
const MaxStaticStickerBytes = sticker.MaxStaticBytes

// MaxStickerBytes is the WhatsApp hard limit for one animated sticker WebP.
const MaxStickerBytes = sticker.MaxAnimatedBytes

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
		if out, tier, ok := staticWebPFastPath(inputBytes, meta); ok {
			return out, tier, nil
		}
		if shouldTryPureGo(inputBytes) {
			if out, tier, ok := pureGoStaticSticker(inputBytes, meta); ok {
				return out, tier, nil
			}
		}
		r := NewRunner()
		if !r.Available() {
			return nil, TierUsed{}, errors.New("ffmpeg: static image exceeded pure-Go budget and ffmpeg is unavailable")
		}
		out, tier, err := ladderStatic(ctx, func(c context.Context, tier Tier) ([]byte, error) {
			return r.EncodeImageToWebP(c, inputBytes, tier)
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
	out, tier, err := ladderAnimated(ctx, func(c context.Context, tier Tier, seconds float64) ([]byte, error) {
		return r.EncodeVideoToWebP(c, inputBytes, tier, seconds)
	}, inputBytes, meta)
	if err != nil {
		return nil, TierUsed{}, err
	}
	return out, tier, nil
}

// ConvertImageToSticker encodes an in-memory still image through the same
// pure-Go resize/WebP/EXIF path as ConvertToSticker, skipping the PNG
// round-trip. An image that misses the byte budget falls back to the shared
// static ladder via its PNG encoding, so the rare overflow keeps the existing
// ffmpeg escape.
func ConvertImageToSticker(ctx context.Context, img image.Image, meta sticker.Metadata) ([]byte, TierUsed, error) {
	if img == nil {
		return nil, TierUsed{}, errors.New("ffmpeg: nil image")
	}
	if out, tier, ok := pureGoStaticImage(img, meta); ok {
		return out, tier, nil
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, TierUsed{}, fmt.Errorf("ffmpeg: encode fallback PNG: %w", err)
	}
	return ConvertToSticker(ctx, buf.Bytes(), false, meta)
}

// pureGoStaticSticker encodes a static image without ffmpeg. Returns ok=false
// when the image is animated or the encoded output exceeds the budget.
func pureGoStaticSticker(src []byte, meta sticker.Metadata) ([]byte, TierUsed, bool) {
	decoded, err := decodeStaticImage(src)
	if err != nil {
		return nil, TierUsed{}, false
	}
	return pureGoStaticImage(decoded, meta)
}

// staticWebPFastPath reuses an already-512x512 static WebP, replacing only the
// EXIF. v1 sharp has the same fast path; without it a sticker-to-sticker
// conversion pays a full decode+encode for identical pixels.
func staticWebPFastPath(src []byte, meta sticker.Metadata) ([]byte, TierUsed, bool) {
	if len(src) < 12 || string(src[0:4]) != "RIFF" || string(src[8:12]) != "WEBP" {
		return nil, TierUsed{}, false
	}
	if isAnimatedWebP(src) {
		return nil, TierUsed{}, false
	}
	cfg, err := webp.DecodeConfig(bytes.NewReader(src))
	if err != nil || cfg.Width != sticker.MaxSide || cfg.Height != sticker.MaxSide {
		return nil, TierUsed{}, false
	}
	if len(src) > MaxStaticStickerBytes-EXIFSizeReserveBytes {
		return nil, TierUsed{}, false
	}
	out, err := sticker.InjectEXIF(src, meta)
	if err != nil || len(out) > MaxStaticStickerBytes {
		return nil, TierUsed{}, false
	}
	return out, TierUsed{Index: 0, Tier: Tier{MaxSide: sticker.MaxSide, Quality: 80}, Encoder: "webp-fastpath"}, true
}

// shouldTryPureGo skips the lossless VP8L attempt when it is almost certain to
// miss the 100 KiB static budget: a 512px lossless photo/detailed PNG is
// hundreds of KiB, so the attempt only adds a full decode+encode before the
// ffmpeg ladder runs. JPEG and large PNG inputs go straight to the ladder;
// flat/text/alpha PNGs keep the lossless quality win.
func shouldTryPureGo(src []byte) bool {
	if len(src) >= 2 && src[0] == 0xFF && src[1] == 0xD8 && len(src) > 128*1024 {
		return false // large JPEG: photo-like, lossless will not fit 100 KiB
	}
	if len(src) > 256*1024 {
		return false // large PNG (or other still container)
	}
	return true
}

// pureGoStaticImage is pureGoStaticSticker's core: resize, WebP, EXIF and the
// byte budget, with no container decode.
func pureGoStaticImage(img image.Image, meta sticker.Metadata) ([]byte, TierUsed, bool) {
	fit := mediaimage.ResizeFit512(img)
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
	if len(out) > MaxStaticStickerBytes {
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
		if len(out) <= MaxStaticStickerBytes {
			return out, TierUsed{Index: i, Tier: tier, Encoder: "ffmpeg"}, nil
		}
	}
	return nil, TierUsed{}, errors.New("ffmpeg: static image does not fit the WhatsApp sticker budget")
}

// ladderAnimated picks animated rungs via encode (v1 videoToWebp).
//
// One 1s probe at 512/15/q60 derives the content's bits-per-pixel-per-frame.
// The first full-length encode is then the best-quality rung that probe predicts
// to fit, so a rung is skipped or taken directly instead of walked. After a real
// overshoot the measured bytes re-anchor the model with extra headroom, and the
// next pick is again the best predicted-to-fit rung — several rungs below the
// overshoot when the estimate says so. Duration shrinks (10s -> 6s -> 4s) only
// once the smallest rung overshoots at full length; those steps are predicted
// from the measured model too, so a doomed 6s encode is skipped.
func ladderAnimated(
	ctx context.Context,
	encode func(ctx context.Context, tier Tier, durationSeconds float64) ([]byte, error),
	src []byte,
	meta sticker.Metadata,
) ([]byte, TierUsed, error) {
	_ = src
	target := float64(MaxStickerBytes - EXIFSizeReserveBytes)

	probe, err := encode(ctx, Tier{MaxSide: 512, FPS: calibrationFPS, Quality: calibrationQuality}, 1)
	if err != nil {
		return nil, TierUsed{}, fmt.Errorf("ffmpeg: sticker complexity probe: %w", err)
	}
	bppf := float64(len(probe)*8) / (512 * 512 * calibrationFPS)

	var (
		firstErr       error
		best           []byte
		bestTier       TierUsed
		measured       bool // bppf re-anchored from a real oversize output
		lastOver       = -1 // worst-quality rung measured oversize at full length
		smallestOver10 bool
		attempted      = make(map[string]bool, len(animatedLadder)+2)
	)
	tierKey := func(tier Tier, seconds float64) string {
		return fmt.Sprintf("%d/%d/%d/%g", tier.MaxSide, tier.FPS, tier.Quality, seconds)
	}
	// tryRung encodes one rung. A failed encode is remembered, not swallowed,
	// so a deadline or encoder fault can still surface after the search.
	tryRung := func(index int, tier Tier, seconds float64) ([]byte, bool, error) {
		attempted[tierKey(tier, seconds)] = true
		webp, encErr := encode(ctx, tier, seconds)
		if encErr != nil {
			if firstErr == nil {
				firstErr = encErr
			}
			return nil, false, nil
		}
		out, xErr := sticker.InjectEXIF(webp, meta)
		if xErr != nil {
			return nil, false, xErr
		}
		if len(out) <= MaxStickerBytes {
			return out, true, nil
		}
		if best == nil || len(out) < len(best) {
			best = out
			bestTier = TierUsed{Index: index, Tier: tier, Encoder: "ffmpeg", DurationSeconds: seconds}
		}
		// The real output measures this content better than the 1s probe. The
		// extra margin keeps the next pick from grazing the limit again, which
		// is what turns a second overshoot into another full encode.
		bppf = float64(len(webp)*8) /
			(float64(tier.MaxSide*tier.MaxSide*tier.FPS) * seconds) /
			qualityFactor(tier.Quality) * measuredOvershootMargin
		measured = true
		if index > lastOver {
			lastOver = index
		}
		if index == len(animatedLadder)-1 && seconds == maxDurationSeconds {
			smallestOver10 = true
		}
		return nil, false, nil
	}

	for {
		// Rungs above lastOver are larger than a real oversize output, so they
		// are never retried. Among the rest, take the best predicted to fit;
		// that is the jump: a big overshoot pushes the pick several rungs down.
		pick := -1
		for i := lastOver + 1; i < len(animatedLadder); i++ {
			if attempted[tierKey(animatedLadder[i], maxDurationSeconds)] {
				continue
			}
			if estimateBytes(bppf, animatedLadder[i], maxDurationSeconds) <= target {
				pick = i
				break
			}
		}
		if pick < 0 {
			// Nothing is predicted to fit. With a measured anchor, probe the next
			// rung below it (one step); otherwise the probe says even the smallest
			// rung is too big, and that rung is the only candidate left.
			if measured {
				for i := lastOver + 1; i < len(animatedLadder); i++ {
					if !attempted[tierKey(animatedLadder[i], maxDurationSeconds)] {
						pick = i
						break
					}
				}
			} else {
				for i := len(animatedLadder) - 1; i >= 0; i-- {
					if !attempted[tierKey(animatedLadder[i], maxDurationSeconds)] {
						pick = i
						break
					}
				}
			}
		}
		if pick < 0 {
			break
		}
		out, ok, err := tryRung(pick, animatedLadder[pick], maxDurationSeconds)
		if err != nil {
			return nil, TierUsed{}, err
		}
		if ok {
			return out, TierUsed{Index: pick, Tier: animatedLadder[pick], Encoder: "ffmpeg", DurationSeconds: maxDurationSeconds}, nil
		}
	}

	// Duration is the true last resort: the smallest rung, shorter animation.
	// Skip a step the measured model says cannot fit, so 10s oversize on heavy
	// content goes straight to 4s instead of paying for a doomed 6s encode.
	smallest := animatedLadder[len(animatedLadder)-1]
	for _, seconds := range []float64{6, 4} {
		if smallestOver10 && estimateBytes(bppf, smallest, seconds) > target {
			continue
		}
		out, ok, err := tryRung(len(animatedLadder)-1, smallest, seconds)
		if err != nil {
			return nil, TierUsed{}, err
		}
		if ok {
			return out, TierUsed{Index: len(animatedLadder) - 1, Tier: smallest, Encoder: "ffmpeg", DurationSeconds: seconds}, nil
		}
	}

	// "Too complex" is only honest when every rung actually produced output.
	if firstErr != nil {
		return nil, bestTier, fmt.Errorf("ffmpeg: animated sticker encode failed: %w", firstErr)
	}
	if best != nil {
		return nil, bestTier, fmt.Errorf(
			"ffmpeg: video too complex for a sticker under %d bytes (best attempt %d bytes at side=%d fps=%d q=%d)",
			MaxStickerBytes, len(best), bestTier.Tier.MaxSide, bestTier.Tier.FPS, bestTier.Tier.Quality,
		)
	}
	return nil, TierUsed{}, errors.New("ffmpeg: all ladder rungs failed")
}
