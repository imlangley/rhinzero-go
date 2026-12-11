package pack

import (
	"errors"

	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
)

// validateWebPStruct walks the whole container: the RIFF length must match the
// buffer, every chunk must fit inside it, and at least one frame chunk must be
// present (VP8/VP8L for a still, ANMF inside an animation). It reports whether
// the container is animated. It is structural only: the installed
// x/image/webp decoder cannot decode animation, so an animated sticker's
// framing is bounded by this walk while a still sticker is fully decoded by the
// caller.
func validateWebPStruct(b []byte) (animated bool, err error) {
	end, ok := mediaimage.WebPDeclaredEnd(b)
	if !ok {
		return false, errors.New("pack: not a WebP container")
	}
	if end != len(b) {
		return false, errors.New("pack: truncated WebP container")
	}
	frame := false
	complete := mediaimage.WebPChunks(b, end, func(c mediaimage.WebPChunk) bool {
		switch c.FourCC {
		case "ANIM":
			animated = true
		case "ANMF":
			animated, frame = true, true
		case "VP8 ", "VP8L":
			frame = true
		}
		return true
	})
	if !complete {
		return false, errors.New("pack: malformed WebP chunk")
	}
	if !frame {
		return false, errors.New("pack: WebP carries no image frame")
	}
	return animated, nil
}

// isAnimatedWebP reports whether a RIFF/WEBP container carries an animation
// chunk (v1 stickerPool.isAnimatedWebp: ANIM/ANMF chunk walk). Chunk walking
// stops at the first malformed size so a hostile file cannot loop forever.
func isAnimatedWebP(b []byte) bool { return animatedWebP(b) }

// animatedFromPrefix answers "is this WebP animated?" from a bounded leading
// prefix. It returns false when the prefix is too short to see the animation
// chunk: an ANIM chunk normally sits immediately after VP8X, but a truncated
// prefix must never be mistaken for a still image, and for the animated count
// a false negative is far less harmful than a wrong true.
func animatedFromPrefix(prefix []byte) bool { return animatedWebP(prefix) }

// animatedWebP walks the chunk headers of b, stopping at the first animation
// chunk. It ignores the RIFF size field: a caller may pass a bounded prefix of
// a larger container, and an incomplete walk is reported as "not animated".
func animatedWebP(b []byte) bool {
	if _, ok := mediaimage.WebPDeclaredEnd(b); !ok {
		return false
	}
	animated := false
	mediaimage.WebPChunks(b, len(b), func(c mediaimage.WebPChunk) bool {
		if c.FourCC == "ANIM" || c.FourCC == "ANMF" {
			animated = true
			return false
		}
		return true
	})
	return animated
}
