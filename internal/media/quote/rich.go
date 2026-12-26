package quote

import (
	"image"
	"image/color"
	"math"
	"strings"

	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
)

// richLine is a sequence of graphemes; emoji graphemes are drawn from the
// embedded Apple PNGs, the rest with the loaded SF-Pro face.
type richLine []string

func isEmojiRune(r rune) bool {
	return (r >= 0x1F000 && r <= 0x1FAFF) ||
		(r >= 0x2600 && r <= 0x27BF) ||
		(r >= 0x2190 && r <= 0x21FF) ||
		r == 0x203C || r == 0x2049 || r == 0x2122 || r == 0x2139 ||
		r == 0x3030 || r == 0x303D || r == 0x3297 || r == 0x3299 ||
		r == 0x20E3
}

func isEmojiGrapheme(g string) bool {
	for _, r := range g {
		if isEmojiRune(r) {
			return true
		}
	}
	return false
}

func isCombining(r rune) bool {
	return r == 0xFE0F || r == 0xFE0E || r == 0x200D || r == 0x20E3 ||
		(r >= 0x0300 && r <= 0x036F) ||
		(r >= 0x1F3FB && r <= 0x1F3FF) // skin tones
}

func isRegional(r rune) bool { return r >= 0x1F1E6 && r <= 0x1F1FF }

// splitGraphemes is a bounded stand-in for Intl.Segmenter: it keeps variation
// selectors, ZWJ sequences, keycaps and regional-indicator pairs attached to
// their base rune.
func splitGraphemes(s string) []string {
	var out []string
	var cur strings.Builder
	var prev rune
	for _, r := range s {
		if cur.Len() > 0 {
			if isCombining(r) || prev == 0x200D || (isRegional(prev) && isRegional(r)) {
				cur.WriteRune(r)
				prev = r
				continue
			}
			out = append(out, cur.String())
			cur.Reset()
		}
		cur.WriteRune(r)
		prev = r
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// supported drops runes the face cannot draw (notably color emoji) so text
// never shows tofu boxes. Missing glyphs become spaces.
func supported(f font.Face, s string) string {
	var b strings.Builder
	for _, r := range s {
		if _, ok := f.GlyphAdvance(r); ok {
			b.WriteRune(r)
		} else {
			b.WriteRune(' ')
		}
	}
	return b.String()
}

// textWidth is font.MeasureString over supported(f, s) without building the
// substituted string: a rune the face cannot draw advances as a space, exactly
// as measureText did. It keeps kerning and the 26.6 rounding identical.
func textWidth(f font.Face, s string) float64 {
	var adv fixed.Int26_6
	prev := rune(-1)
	for _, r := range s {
		a, ok := f.GlyphAdvance(r)
		if !ok {
			r = ' '
			a, _ = f.GlyphAdvance(r)
		}
		if prev >= 0 {
			adv += f.Kern(prev, r)
		}
		adv += a
		prev = r
	}
	return float64(adv) / 64
}

func measureRich(gs []string, f font.Face, emojiSize float64) float64 {
	w := 0.0
	for _, g := range gs {
		if isEmojiGrapheme(g) {
			w += emojiSize + 1*S // reference adds 1pt per emoji
		} else {
			w += textWidth(f, g)
		}
	}
	return w
}

// wrapRichText ports wrapRichText from html:3402-3458: grapheme-based,
// breaking at the last space when one exists, with a hard line cap.
func wrapRich(text string, maxW float64, f font.Face, emojiSize float64, maxLines int) []richLine {
	paragraphs := strings.Split(text, "\n")
	lines := make([]richLine, 0, 4)
	for _, p := range paragraphs {
		gs := splitGraphemes(p)
		if len(gs) == 0 {
			lines = append(lines, richLine{})
			if len(lines) >= maxLines {
				return lines
			}
			continue
		}
		cur := richLine{}
		curW := 0.0
		for _, g := range gs {
			gw := emojiSize + 1*S
			if !isEmojiGrapheme(g) {
				gw = textWidth(f, g)
			}
			if curW+gw > maxW && len(cur) > 0 {
				spaceIdx := -1
				for k := len(cur) - 1; k >= 0; k-- {
					if cur[k] == " " {
						spaceIdx = k
						break
					}
				}
				if spaceIdx > 0 {
					kept := append(richLine(nil), cur[:spaceIdx]...)
					overflow := append(richLine(nil), cur[spaceIdx+1:]...)
					lines = append(lines, kept)
					if len(lines) >= maxLines {
						return lines
					}
					overflow = append(overflow, g)
					cur = overflow
					curW = measureRich(cur, f, emojiSize)
				} else {
					lines = append(lines, cur)
					if len(lines) >= maxLines {
						return lines
					}
					cur = richLine{g}
					curW = gw
				}
			} else {
				cur = append(cur, g)
				curW += gw
			}
		}
		if len(cur) > 0 {
			lines = append(lines, cur)
			if len(lines) >= maxLines {
				return lines
			}
		}
	}
	if len(lines) == 0 {
		return []richLine{{}}
	}
	return lines
}

// drawRichLine ports drawRichLine from html:3460-3479. The emoji is anchored
// 0.82 of its height above the text baseline and advances by size + 1pt.
func drawRichLine(dst *image.NRGBA, gs richLine, x, baseline float64, f font.Face, c color.NRGBA, emojiSize float64) {
	cursor := x
	for _, g := range gs {
		if isEmojiGrapheme(g) {
			sz := int(math.Round(emojiSize))
			if img, ok := emojiImage(g, sz); ok {
				ix := int(math.Round(cursor))
				iy := int(math.Round(baseline - emojiSize*0.82))
				blitOver(dst, image.Rect(ix, iy, ix+sz, iy+sz), img, image.Point{})
			}
			cursor += emojiSize + 1*S
			continue
		}
		s := supported(f, g)
		drawTextBold(dst, f, s, cursor, baseline, 1, c)
		cursor += textWidth(f, g)
	}
}
