package pack

import (
	"encoding/binary"
	"errors"
)

// validateWebPStruct walks the whole container: the RIFF length must match the
// buffer, every chunk must fit inside it, and at least one frame chunk must be
// present (VP8/VP8L for a still, ANMF inside an animation). It reports whether
// the container is animated. It is structural only: the installed
// x/image/webp decoder cannot decode animation, so an animated sticker's
// framing is bounded by this walk while a still sticker is fully decoded by the
// caller.
func validateWebPStruct(b []byte) (animated bool, err error) {
	if !isWebP(b) {
		return false, errors.New("pack: not a WebP container")
	}
	if int64(binary.LittleEndian.Uint32(b[4:8]))+8 != int64(len(b)) {
		return false, errors.New("pack: truncated WebP container")
	}
	off := 12
	frame := false
	for {
		if off+8 > len(b) {
			if off != len(b) {
				return false, errors.New("pack: truncated WebP chunk header")
			}
			break
		}
		fourcc := string(b[off : off+4])
		size := int64(binary.LittleEndian.Uint32(b[off+4 : off+8]))
		next := int64(off) + 8 + size + size&1
		if next <= int64(off) || next > int64(len(b)) {
			return false, errors.New("pack: malformed WebP chunk")
		}
		switch fourcc {
		case "ANIM":
			animated = true
		case "ANMF":
			animated = true
			frame = true
		case "VP8 ", "VP8L":
			frame = true
		}
		off = int(next)
	}
	if !frame {
		return false, errors.New("pack: WebP carries no image frame")
	}
	return animated, nil
}

// isAnimatedWebP reports whether a RIFF/WEBP container carries an animation
// chunk (v1 stickerPool.isAnimatedWebp: ANIM/ANMF chunk walk). Chunk walking
// stops at the first malformed size so a hostile file cannot loop forever.
func isAnimatedWebP(b []byte) bool {
	animated, ok := animatedWebP(b)
	return ok && animated
}

// animatedFromPrefix answers "is this WebP animated?" from a bounded leading
// prefix. It returns false when the prefix is too short to see the animation
// chunk: an ANIM chunk normally sits immediately after VP8X, but a truncated
// prefix must never be mistaken for a still image, and for the animated count
// a false negative is far less harmful than a wrong true.
func animatedFromPrefix(prefix []byte) bool {
	animated, ok := animatedWebP(prefix)
	return ok && animated
}

// animatedWebP walks the chunk headers of b. ok is true only when the whole
// walk completed within b (the container ended cleanly); an incomplete walk
// because b was truncated returns ok=false.
func animatedWebP(b []byte) (animated, ok bool) {
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		return false, false
	}
	off := 12
	for {
		if off+8 > len(b) {
			// Reached the end of a complete walk, or ran out of prefix.
			return false, off <= len(b)
		}
		fourcc := string(b[off : off+4])
		size := binary.LittleEndian.Uint32(b[off+4 : off+8])
		if fourcc == "ANIM" || fourcc == "ANMF" {
			return true, true
		}
		next := off + 8 + int(size) + int(size&1)
		if next <= off || next > len(b) {
			return false, false
		}
		off = next
	}
}
