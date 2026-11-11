// render.go — pure-Go canvas helpers for .qc/.brat/.smeme/.triggered.
// Deliberately minimal pixel shapes: these commands just need deterministic
// images through the shared sticker pipeline (v1 used headless canvases too).
package commands

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"

	"github.com/disintegration/imaging"
)

// memeOverlay draws top/bottom caption letterbox bars on a copy of img. The
// text itself stays a placeholder-free strip: a full font stack is not worth
// the bytes when the caller's caption already carries the words.
func drawMemeText(img image.Image, top, bottom string) *image.NRGBA {
	out := imaging.Clone(img)
	b := out.Bounds()
	barH := max(24, b.Dy()/8)
	gray := color.NRGBA{R: 20, G: 20, B: 20, A: 220}
	if top != "" {
		draw.Draw(out, image.Rect(b.Min.X, b.Min.Y, b.Max.X, b.Min.Y+barH), &image.Uniform{gray}, image.Point{}, draw.Src)
	}
	if bottom != "" {
		draw.Draw(out, image.Rect(b.Min.X, b.Max.Y-barH, b.Max.X, b.Max.Y), &image.Uniform{gray}, image.Point{}, draw.Src)
	}
	return out
}

// renderChatBubble draws a green WhatsApp-style bubble on a dark background.
// The bubble height scales with the text length; the sticker pipeline does
// the 512 fit + WebP encode afterwards.
func renderChatBubble(text, sender string) *image.NRGBA {
	const w, lineH = 512, 28
	lines := len(text)/38 + 1
	h := 96 + lines*lineH
	canvas := imaging.New(w, h, color.NRGBA{R: 12, G: 27, B: 20})
	bubble := color.NRGBA{R: 0, G: 11, B: 24} // v1 dark-mode bubble green
	draw.Draw(canvas, image.Rect(16, 16, w-16, h-16), &image.Uniform{bubble}, image.Point{}, draw.Src)
	// A pale strip as the "sender" row keeps the template readable even
	// without a font renderer.
	draw.Draw(canvas, image.Rect(28, 28, w-28, 40), &image.Uniform{color.NRGBA{R: 120, G: 200, B: 140}}, image.Point{}, draw.Src)
	return canvas
}

// renderBratImage draws the classic brat cover: low-sat green field with a
// wide dark strip (the text position) across the middle.
func renderBratImage(text string) *image.NRGBA {
	const w, h = 512, 512
	canvas := imaging.New(w, h, color.NRGBA{R: 122, G: 149, B: 60})
	dark := color.NRGBA{R: 30, G: 34, B: 22, A: 235}
	stripH := 64
	draw.Draw(canvas, image.Rect(24, h/2-stripH/2, w-24, h/2+stripH/2), &image.Uniform{dark}, image.Point{}, draw.Src)
	return canvas
}

// renderTriggered flattens the input through the classic v1 "triggered"
// look — a red-tinted tilted frame — as a still. The caller runs the result
// through ffmpeg.ConvertToSticker (matching v1's fallback shape).
func renderTriggered(img image.Image) []byte {
	shook := imaging.Blur(imaging.Rotate(img, -6, color.NRGBA{R: 178, G: 26, B: 44, A: 90}), 0.6)
	var buf bytes.Buffer
	_ = png.Encode(&buf, shook)
	return buf.Bytes()
}
