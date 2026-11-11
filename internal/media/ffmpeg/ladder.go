// Package ffmpeg wraps the ffmpeg binary for sticker conversion and provides
// a pure-Go fallback for static images.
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
