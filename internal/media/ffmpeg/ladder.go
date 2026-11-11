// Package ffmpeg wraps the ffmpeg binary for sticker conversion and provides
// a pure-Go fallback for static images. The quality ladder mirrors v1's
// toolkit/media/exif.js (calibrated on 17 source videos).
package ffmpeg

// Tier is one rung of the animated WebP quality ladder. Rungs only trade
// side/fps/quality: libwebp's -preset icon silently overrides
// -compression_level, and duration stays at WhatsApp's 10s max for every rung.
type Tier struct {
	MaxSide int
	FPS     int
	Quality int
}

var staticLadder = []Tier{
	{MaxSide: 512, Quality: 80},
	{MaxSide: 512, Quality: 60},
	{MaxSide: 512, Quality: 40},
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

// Measured output-size multipliers relative to quality 60 (average across the
// calibration corpus; flat past q30 because -preset icon pins the method).
var webpQualityScale = map[int]float64{
	100: 1.76, 95: 1.60, 90: 1.44, 85: 1.36, 80: 1.30,
	75: 1.20, 70: 1.11, 65: 1.05, 60: 1.00, 55: 0.98,
	50: 0.96, 45: 0.92, 40: 0.87, 35: 0.84, 30: 0.81,
	25: 0.78, 20: 0.76, 15: 0.71, 10: 0.66, 5: 0.62, 1: 0.52,
}

// bppf * scale * maxSide^2 * fps * duration / 8 estimates the encoded size.
func estimateBytes(bppf float64, t Tier, duration float64) float64 {
	scale, ok := webpQualityScale[t.Quality]
	if !ok {
		// Take the highest threshold <= quality, else the lowest entry.
		for q := t.Quality; q >= 1; q-- {
			if s, ok := webpQualityScale[q]; ok {
				scale = s
				break
			}
		}
	}
	fps := t.FPS
	if fps == 0 { // static tiers
		fps = 1
	}
	return bppf * scale * videoEstimateMargin * float64(t.MaxSide) * float64(t.MaxSide) * float64(fps) * duration / 8
}

// Padding for intra-video complexity drift between the 1s probe and the full
// 10s encode (worst measured drift: 12%).
const videoEstimateMargin = 1.12
