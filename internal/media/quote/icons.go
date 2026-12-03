package quote

import (
	"image"
	"image/color"
	"math"
)

// fpoint is a point in the reference's 24x24 icon unit space.
type fpoint struct{ x, y float64 }

// drawIcon ports drawContextMenuVectorIcon (html:3984-4129). Only the six
// rows present in the incoming Indonesian menu are implemented: reply,
// forward, copy, star, delete and more.
func drawIcon(dst *image.NRGBA, typ string, x, y, size int, c color.NRGBA) {
	if size <= 0 {
		return
	}
	u := float64(size) / 24
	w := 1.65 * u
	switch typ {
	case "reply":
		strokeArrow(dst, x, y, u, false, w, c)
	case "forward":
		strokeArrow(dst, x, y, u, true, w, c)
	case "copy":
		drawCopyIcon(dst, x, y, u, w, c)
	case "star":
		pts := []fpoint{
			{12, 2.5}, {14.95, 8.48}, {21.55, 9.44}, {16.77, 14.1},
			{17.9, 20.68}, {12, 17.57}, {6.1, 20.68}, {7.23, 14.1},
			{2.45, 9.44}, {9.05, 8.48},
		}
		strokePath(dst, pts, u, x, y, false, w, c, true)
	case "delete":
		drawDeleteIcon(dst, x, y, u, w, c)
	case "more":
		strokePath(dst, circlePts(12, 12, 9, 32), u, x, y, false, w, c, true)
		for _, cx := range []float64{8.5, 12, 15.5} {
			fillDisc(dst, float64(x)+cx*u, float64(y)+12*u, 1.05*u, c)
		}
	}
}

func trPoint(p fpoint, u float64, ox, oy int, mirror bool) fpoint {
	if mirror {
		return fpoint{float64(ox) + (24-p.x)*u, float64(oy) + p.y*u}
	}
	return fpoint{float64(ox) + p.x*u, float64(oy) + p.y*u}
}

func strokePath(dst *image.NRGBA, pts []fpoint, u float64, ox, oy int, mirror bool, w float64, c color.NRGBA, closed bool) {
	for i := 1; i < len(pts); i++ {
		a, b := trPoint(pts[i-1], u, ox, oy, mirror), trPoint(pts[i], u, ox, oy, mirror)
		strokeLine(dst, a.x, a.y, b.x, b.y, w, c)
	}
	if closed && len(pts) > 1 {
		a, b := trPoint(pts[len(pts)-1], u, ox, oy, mirror), trPoint(pts[0], u, ox, oy, mirror)
		strokeLine(dst, a.x, a.y, b.x, b.y, w, c)
	}
}

func cubicPts(p0, p1, p2, p3 fpoint, n int) []fpoint {
	out := make([]fpoint, 0, n+1)
	for i := 0; i <= n; i++ {
		t := float64(i) / float64(n)
		s := 1 - t
		out = append(out, fpoint{
			x: s*s*s*p0.x + 3*s*s*t*p1.x + 3*s*t*t*p2.x + t*t*t*p3.x,
			y: s*s*s*p0.y + 3*s*s*t*p1.y + 3*s*t*t*p2.y + t*t*t*p3.y,
		})
	}
	return out
}

func circlePts(cx, cy, r float64, n int) []fpoint {
	out := make([]fpoint, 0, n)
	for i := 0; i < n; i++ {
		a := 2 * math.Pi * float64(i) / float64(n)
		out = append(out, fpoint{x: cx + r*math.Cos(a), y: cy + r*math.Sin(a)})
	}
	return out
}

// strokeArrow approximates the Path2D reply arrow from html:3997 (the forward
// variant is the mirrored transform from html:3994-3996).
func strokeArrow(dst *image.NRGBA, x, y int, u float64, mirror bool, w float64, c color.NRGBA) {
	pts := []fpoint{}
	pts = append(pts, fpoint{9.6, 4.8}, fpoint{3.9, 10.4}, fpoint{3.9, 11.6}, fpoint{9.6, 17.2})
	pts = append(pts, cubicPts(fpoint{9.6, 17.2}, fpoint{10.15, 17.75}, fpoint{11.1, 17.35}, fpoint{11.1, 16.55}, 8)...)
	pts = append(pts, fpoint{11.1, 13.45})
	pts = append(pts, cubicPts(fpoint{11.1, 13.45}, fpoint{15.4, 13.5}, fpoint{18.3, 15.0}, fpoint{20.0, 18.55}, 12)...)
	pts = append(pts, cubicPts(fpoint{20.0, 18.55}, fpoint{20.2, 19.0}, fpoint{20.85, 18.85}, fpoint{20.8, 18.35}, 4)...)
	pts = append(pts, cubicPts(fpoint{20.8, 18.35}, fpoint{20.3, 12.35}, fpoint{16.8, 8.75}, fpoint{11.1, 8.65}, 14)...)
	pts = append(pts, fpoint{11.1, 5.45})
	pts = append(pts, cubicPts(fpoint{11.1, 5.45}, fpoint{11.1, 4.65}, fpoint{10.15, 4.15}, fpoint{9.6, 4.8}, 4)...)
	strokePath(dst, pts, u, x, y, mirror, w, c, true)
}

func drawCopyIcon(dst *image.NRGBA, x, y int, u, w float64, c color.NRGBA) {
	back := []fpoint{{6, 16}, {5, 16}}
	back = append(back, cubicPts(fpoint{5, 16}, fpoint{4.17, 16}, fpoint{3.5, 15.33}, fpoint{3.5, 14.5}, 5)...)
	back = append(back, fpoint{3.5, 4.5})
	back = append(back, cubicPts(fpoint{3.5, 4.5}, fpoint{3.5, 3.67}, fpoint{4.17, 3}, fpoint{5, 3}, 5)...)
	back = append(back, fpoint{13, 3})
	back = append(back, cubicPts(fpoint{13, 3}, fpoint{13.83, 3}, fpoint{14.5, 3.67}, fpoint{14.5, 4.5}, 5)...)
	back = append(back, fpoint{14.5, 5})
	strokePath(dst, back, u, x, y, false, w, c, false)

	front := []fpoint{{10, 7}, {15.2, 7}, {19.5, 11.3}, {19.5, 19.5}}
	front = append(front, cubicPts(fpoint{19.5, 19.5}, fpoint{19.5, 20.33}, fpoint{18.83, 21}, fpoint{18, 21}, 5)...)
	front = append(front, fpoint{10, 21})
	front = append(front, cubicPts(fpoint{10, 21}, fpoint{9.17, 21}, fpoint{8.5, 20.33}, fpoint{8.5, 19.5}, 5)...)
	front = append(front, fpoint{8.5, 8.5})
	front = append(front, cubicPts(fpoint{8.5, 8.5}, fpoint{8.5, 7.67}, fpoint{9.17, 7}, fpoint{10, 7}, 5)...)
	strokePath(dst, front, u, x, y, false, w, c, true)
	strokePath(dst, []fpoint{{15, 7}, {15, 11.5}, {19.5, 11.5}}, u, x, y, false, w, c, false)
}

func drawDeleteIcon(dst *image.NRGBA, x, y int, u, w float64, c color.NRGBA) {
	strokePath(dst, []fpoint{{4, 6.5}, {20, 6.5}}, u, x, y, false, w, c, false)
	lid := []fpoint{{9.5, 6.5}, {9.5, 4.5}}
	lid = append(lid, cubicPts(fpoint{9.5, 4.5}, fpoint{9.5, 3.94}, fpoint{9.94, 3.5}, fpoint{10.5, 3.5}, 4)...)
	lid = append(lid, fpoint{13.5, 3.5})
	lid = append(lid, cubicPts(fpoint{13.5, 3.5}, fpoint{14.06, 3.5}, fpoint{14.5, 3.94}, fpoint{14.5, 4.5}, 4)...)
	lid = append(lid, fpoint{14.5, 6.5})
	strokePath(dst, lid, u, x, y, false, w, c, false)

	bin := []fpoint{{6, 6.5}, {7, 19.5}}
	bin = append(bin, cubicPts(fpoint{7, 19.5}, fpoint{7.1, 20.33}, fpoint{7.67, 21}, fpoint{8.5, 21}, 4)...)
	bin = append(bin, fpoint{15.5, 21})
	bin = append(bin, cubicPts(fpoint{15.5, 21}, fpoint{16.33, 21}, fpoint{16.9, 20.33}, fpoint{17, 19.5}, 4)...)
	bin = append(bin, fpoint{18, 6.5})
	strokePath(dst, bin, u, x, y, false, w, c, false)
	strokePath(dst, []fpoint{{9.5, 10.5}, {9.7, 17}}, u, x, y, false, w, c, false)
	strokePath(dst, []fpoint{{12, 10.5}, {12, 17}}, u, x, y, false, w, c, false)
	strokePath(dst, []fpoint{{14.5, 10.5}, {14.3, 17}}, u, x, y, false, w, c, false)
}
