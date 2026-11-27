// Package ffmpeg wraps the ffmpeg binary for sticker conversion and provides
// a pure-Go fallback for static images.
package ffmpeg

// Tier is one rung of the WebP quality ladder. Rungs trade side/fps/quality;
// libwebp's -preset icon silently overrides -compression_level.
type Tier struct {
	MaxSide int
	FPS     int
	Quality int
}

var staticLadder = []Tier{
	{MaxSide: 512, Quality: 80},
	{MaxSide: 512, Quality: 60},
	{MaxSide: 512, Quality: 40},
	{MaxSide: 384, Quality: 30},
	{MaxSide: 320, Quality: 20},
	{MaxSide: 256, Quality: 10},
}

var animatedLadder = []Tier{
	{MaxSide: 512, FPS: 15, Quality: 80},
	{MaxSide: 512, FPS: 12, Quality: 70},
	{MaxSide: 448, FPS: 12, Quality: 60},
	{MaxSide: 384, FPS: 12, Quality: 55},
	{MaxSide: 352, FPS: 10, Quality: 50},
	{MaxSide: 320, FPS: 10, Quality: 40},
	{MaxSide: 288, FPS: 8, Quality: 30},
	{MaxSide: 256, FPS: 8, Quality: 20},
	{MaxSide: 224, FPS: 6, Quality: 10},
	{MaxSide: 192, FPS: 4, Quality: 5},
}

// v1 calibration constants (toolkit/media/exif.js).
const (
	calibrationQuality = 60
	calibrationFPS     = 15
	estimateMargin     = 1.12
	maxPredictorTries  = 3
	// maxDurationSeconds is the normal animated-sticker length; shorter steps
	// (6s, 4s) are only used after the whole size ladder overshoots.
	maxDurationSeconds = 10
)

// qualityScale maps a rung quality to its measured output multiplier relative
// to quality 60 (v1 WEBP_QUALITY_SCALE, average over the calibration corpus).
var qualityScale = []struct {
	quality int
	factor  float64
}{
	{80, 1.30}, {70, 1.11}, {60, 1.0}, {50, 0.96}, {40, 0.87},
	{30, 0.81}, {20, 0.76}, {10, 0.66}, {5, 0.62}, {1, 0.52},
}

func qualityFactor(quality int) float64 {
	for _, s := range qualityScale {
		if quality >= s.quality {
			return s.factor
		}
	}
	return qualityScale[len(qualityScale)-1].factor
}

// estimateBytes predicts a rung's WebP size from calibrated bits per pixel per
// frame (v1 estimateLadderBytes).
func estimateBytes(bitsPerPixelFrame float64, tier Tier, durationSeconds float64) float64 {
	return bitsPerPixelFrame * qualityFactor(tier.Quality) * estimateMargin *
		float64(tier.MaxSide*tier.MaxSide*tier.FPS) * durationSeconds / 8
}
