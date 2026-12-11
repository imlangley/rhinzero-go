package image

import "encoding/binary"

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
	if maxDimension <= 0 || len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return false
	}
	if int64(binary.LittleEndian.Uint32(data[4:8]))+8 != int64(len(data)) {
		return false
	}
	animated, frame := false, false
	width, height := 0, 0
	for off := 12; off < len(data); {
		if len(data)-off < 8 {
			return false
		}
		fourcc := string(data[off : off+4])
		size := int(binary.LittleEndian.Uint32(data[off+4 : off+8]))
		end := off + 8 + size + size%2
		if size < 0 || end > len(data) {
			return false
		}
		switch fourcc {
		case "VP8X":
			if size < 10 {
				return false
			}
			p := data[off+8 : off+18]
			if p[0]&0x02 == 0 {
				return false // the container does not declare an animation
			}
			width = 1 + (int(p[4]) | int(p[5])<<8 | int(p[6])<<16)
			height = 1 + (int(p[7]) | int(p[8])<<8 | int(p[9])<<16)
		case "ANIM":
			animated = true
		case "ANMF":
			frame = true
		}
		off = end
	}
	if !animated || !frame || width <= 0 || height <= 0 {
		return false
	}
	return width <= maxDimension && height <= maxDimension
}
