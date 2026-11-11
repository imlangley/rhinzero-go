package pack

import "encoding/binary"

// isAnimatedWebP reports whether a RIFF/WEBP container carries an animation
// chunk (v1 stickerPool.isAnimatedWebp: ANIM/ANMF chunk walk). Chunk walking
// stops at the first malformed size so a hostile file cannot loop forever.
func isAnimatedWebP(b []byte) bool {
	if !isWebP(b) {
		return false
	}
	off := 12
	for off+8 <= len(b) {
		fourcc := string(b[off : off+4])
		size := binary.LittleEndian.Uint32(b[off+4 : off+8])
		if fourcc == "ANIM" || fourcc == "ANMF" {
			return true
		}
		next := off + 8 + int(size) + int(size&1)
		if next <= off || next > len(b) {
			return false
		}
		off = next
	}
	return false
}
