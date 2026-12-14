package image

import "encoding/binary"

// WebPChunk is one RIFF chunk of a WebP container. Data is the chunk payload
// with the RIFF pad byte excluded.
type WebPChunk struct {
	FourCC string
	Data   []byte
}

// WebPDeclaredEnd returns the RIFF-declared end offset (8 + the size field) for
// a buffer that starts with the RIFF/WEBP magic. It does not prove that the
// declared size fits the buffer; each caller applies its own policy (an exact
// container compares it to len(b), a tolerant walker bounds its walk to it, a
// prefix walker ignores it).
func WebPDeclaredEnd(b []byte) (end int, ok bool) {
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		return 0, false
	}
	return 8 + int(binary.LittleEndian.Uint32(b[4:8])), true
}

// WebPChunks walks the chunk headers in b[12:limit] and calls fn with each one.
// fn returns false to stop early. limit must be a bounded container end (12..
// len(b)); an invalid limit or a truncated header / payload makes complete
// false. complete is true only when the walk reached limit exactly; an early
// stop also makes it false.
func WebPChunks(b []byte, limit int, fn func(WebPChunk) bool) (complete bool) {
	if limit < 12 || limit > len(b) {
		return false
	}
	for off := 12; ; {
		if off+8 > limit {
			return off == limit
		}
		size := int(binary.LittleEndian.Uint32(b[off+4 : off+8]))
		start := off + 8
		end := start + size + (size & 1)
		if size < 0 || end < start || end > limit {
			return false
		}
		if !fn(WebPChunk{FourCC: string(b[off : off+4]), Data: b[start : start+size]}) {
			return false
		}
		off = end
	}
}

// ValidateAnimatedWebP reports whether data is a structurally complete animated
// WebP whose VP8X canvas fits maxDimension. The installed x/image/webp decoder
// only handles still WebP (it requires a top-level VP8/VP8L chunk), so an
// animated sticker — a real WhatsApp sound sticker — always fails a full decode.
// Callers that must accept one (v1 aiInput.js hands animated stickers to the
// vision provider as-is) validate the container instead: the RIFF length must
// match the buffer, every chunk must fit, ANIM plus at least one ANMF frame must
// exist, and the declared canvas must be within the cap. Frame pixels are NOT
// decoded here, so this is a structural trust boundary only — the provider that
// receives the bytes owns decoding them.
func ValidateAnimatedWebP(data []byte, maxDimension int) bool {
	if maxDimension <= 0 {
		return false
	}
	end, ok := WebPDeclaredEnd(data)
	if !ok || end != len(data) {
		return false
	}
	animated, frame, bad := false, false, false
	width, height := 0, 0
	complete := WebPChunks(data, end, func(c WebPChunk) bool {
		switch c.FourCC {
		case "VP8X":
			if len(c.Data) < 10 || c.Data[0]&0x02 == 0 {
				bad = true
				return false // the container does not declare an animation
			}
			width = 1 + (int(c.Data[4]) | int(c.Data[5])<<8 | int(c.Data[6])<<16)
			height = 1 + (int(c.Data[7]) | int(c.Data[8])<<8 | int(c.Data[9])<<16)
		case "ANIM":
			animated = true
		case "ANMF":
			frame = true
		}
		return true
	})
	if !complete || bad || !animated || !frame || width <= 0 || height <= 0 {
		return false
	}
	return width <= maxDimension && height <= maxDimension
}

// maxWebPDimension is the WebP canvas ceiling (VP8X stores each side minus one
// in 14 bits). It is a structural bound only; a caller with a smaller policy
// passes its own limit to ValidateAnimatedWebP.
const maxWebPDimension = 16384

// WebPDurationMS sums every ANMF frame duration of a structurally valid
// animated WebP and reports false when the container is not a valid animation.
// Each duration field is a 24-bit millisecond count, so a real sticker cannot
// overflow the sum; a crafted container still saturates instead of wrapping.
func WebPDurationMS(data []byte) (uint64, bool) {
	if !ValidateAnimatedWebP(data, maxWebPDimension) {
		return 0, false
	}
	end, ok := WebPDeclaredEnd(data)
	if !ok {
		return 0, false
	}
	var total uint64
	complete := WebPChunks(data, end, func(c WebPChunk) bool {
		if c.FourCC != "ANMF" {
			return true
		}
		// X(3) Y(3) W-1(3) H-1(3) duration(3) flags(1). ValidateAnimatedWebP
		// proves an ANMF exists but not its length, so a short frame is refused.
		if len(c.Data) < 16 {
			return false
		}
		frame := uint64(c.Data[12]) | uint64(c.Data[13])<<8 | uint64(c.Data[14])<<16
		if total > ^uint64(0)-frame {
			return false
		}
		total += frame
		return true
	})
	if !complete {
		return 0, false
	}
	return total, true
}
