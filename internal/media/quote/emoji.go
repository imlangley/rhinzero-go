package quote

import (
	"bytes"
	"embed"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"strconv"
	"strings"
	"sync"

	"github.com/disintegration/imaging"
)

//go:embed assets/emoji/*.png
var emojiFS embed.FS

var (
	emojiRaw    sync.Map // key -> *image.NRGBA (64x64 Apple PNG)
	emojiScaled sync.Map // key|size -> *image.NRGBA
)

// emojiAssetKey mirrors emojiToAppleHex in the reference: lowercase hex
// codepoints joined with "-", including FE0F (e.g. 2764-fe0f.png).
func emojiAssetKey(g string) string {
	parts := make([]string, 0, 4)
	for _, r := range g {
		parts = append(parts, strconv.FormatInt(int64(r), 16))
	}
	return strings.Join(parts, "-")
}

func loadEmojiRaw(key string) (image.Image, string, bool) {
	if v, ok := emojiRaw.Load(key); ok {
		return v.(image.Image), key, true
	}
	if key == "1f90d" { // the white heart is the red one without its color
		red, _, ok := loadEmojiRaw("2764-fe0f")
		if !ok {
			return nil, "", false
		}
		white := imaging.AdjustFunc(red, func(c color.NRGBA) color.NRGBA {
			v := clampByte(150 + float64(c.R)*0.36)
			return color.NRGBA{R: v, G: v, B: v, A: c.A}
		})
		emojiRaw.Store(key, white)
		return white, key, true
	}
	data, err := emojiFS.ReadFile("assets/emoji/" + key + ".png")
	if err != nil {
		// The reference also probes the FE0F-stripped candidate.
		stripped := strings.ReplaceAll(key, "-fe0f", "")
		if stripped != key {
			data, err = emojiFS.ReadFile("assets/emoji/" + stripped + ".png")
			if err == nil {
				key = stripped
			}
		}
	}
	if err != nil {
		return nil, "", false
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", false
	}
	nrgba := image.NewNRGBA(img.Bounds())
	draw.Draw(nrgba, nrgba.Bounds(), img, img.Bounds().Min, draw.Src)
	emojiRaw.Store(key, nrgba)
	return nrgba, key, true
}

// emojiImage returns the embedded Apple emoji resized to size x size. Unknown
// emoji return false so callers leave a gap instead of drawing tofu.
func emojiImage(g string, size int) (image.Image, bool) {
	// Quantize so the scaled cache stays bounded across the fit range.
	size = (size / 4) * 4
	if size <= 0 {
		return nil, false
	}
	key := emojiAssetKey(g)
	raw, resolved, ok := loadEmojiRaw(key)
	if !ok {
		return nil, false
	}
	cacheKey := resolved + "|" + strconv.Itoa(size)
	if v, ok := emojiScaled.Load(cacheKey); ok {
		return v.(image.Image), true
	}
	resized := imaging.Resize(raw, size, size, imaging.Lanczos)
	emojiScaled.Store(cacheKey, resized)
	return resized, true
}
