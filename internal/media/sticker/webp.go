package sticker

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// chunk is one RIFF chunk: a FourCC and its raw payload (padding stripped).
type chunk struct {
	FourCC string
	Data   []byte
}

var errNotWebP = errors.New("not a WebP file")

// parseContainer reads the RIFF/WEBP header and splits the file into chunks.
// Nested chunks inside ANMF are NOT descended into; the writer re-emits every
// chunk as an opaque blob, so nesting is preserved byte-for-byte.
func parseContainer(b []byte) ([]chunk, error) {
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		return nil, errNotWebP
	}
	riffSize := binary.LittleEndian.Uint32(b[4:8])
	// RIFF size counts from offset 8; some writers pad the tail, so trust the
	// smaller of the declared size and the actual buffer.
	end := 8 + int(riffSize)
	if end > len(b) {
		end = len(b)
	}

	var chunks []chunk
	off := 12
	for off+8 <= end {
		fourcc := string(b[off : off+4])
		size := int(binary.LittleEndian.Uint32(b[off+4 : off+8]))
		start := off + 8
		if size < 0 || start+size > len(b) {
			return nil, fmt.Errorf("chunk %q size %d exceeds buffer", fourcc, size)
		}
		chunks = append(chunks, chunk{FourCC: fourcc, Data: b[start : start+size]})
		off = start + size + (size & 1) // odd payload -> 1 pad byte
	}
	return chunks, nil
}

// writeContainer re-emits chunks with correct padding and RIFF size.
func writeContainer(chunks []chunk) []byte {
	body := make([]byte, 0, 64)
	for _, c := range chunks {
		body = append(body, c.FourCC...)
		body = binary.LittleEndian.AppendUint32(body, uint32(len(c.Data)))
		body = append(body, c.Data...)
		if len(c.Data)&1 == 1 {
			body = append(body, 0) // RIFF pad byte MUST be 0
		}
	}
	out := make([]byte, 0, 12+len(body))
	out = append(out, "RIFF"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(4+len(body)))
	out = append(out, "WEBP"...)
	return append(out, body...)
}

// canvasDims returns the pixel width/height for synthesizing a VP8X chunk when
// the input has none. Only VP8 and VP8L still images need this: animated WebP
// always carries a VP8X.
func canvasDims(chunks []chunk) (w, h int, err error) {
	for _, c := range chunks {
		switch c.FourCC {
		case "VP8 ":
			// 3-byte frame tag, 3-byte sync 0x9d012a, then 16-bit dims.
			if len(c.Data) < 10 || c.Data[3] != 0x9d || c.Data[4] != 0x01 || c.Data[5] != 0x2a {
				return 0, 0, fmt.Errorf("VP8: bad frame header")
			}
			w = int(binary.LittleEndian.Uint16(c.Data[6:8]) & 0x3fff)
			h = int(binary.LittleEndian.Uint16(c.Data[8:10]) & 0x3fff)
			return w, h, nil
		case "VP8L":
			if len(c.Data) < 5 || c.Data[0] != 0x2f {
				return 0, 0, fmt.Errorf("VP8L: bad signature")
			}
			bits := binary.LittleEndian.Uint32(c.Data[1:5])
			w = int(bits&0x3fff) + 1
			h = int((bits>>14)&0x3fff) + 1
			return w, h, nil
		}
	}
	return 0, 0, fmt.Errorf("no VP8/VP8L image chunk to size canvas")
}

// hasAlpha reports whether the container declares/holds an alpha channel.
func hasAlpha(chunks []chunk) bool {
	for _, c := range chunks {
		if c.FourCC == "VP8X" && len(c.Data) >= 1 && c.Data[0]&0x10 != 0 {
			return true
		}
		if c.FourCC == "ALPH" {
			return true
		}
	}
	return false
}

// isAnimated reports whether the container carries an animation chunk.
func isAnimated(chunks []chunk) bool {
	for _, c := range chunks {
		if c.FourCC == "ANIM" || c.FourCC == "ANMF" {
			return true
		}
		if c.FourCC == "VP8X" && len(c.Data) >= 1 && c.Data[0]&0x02 != 0 {
			return true
		}
	}
	return false
}

// newVP8X builds a 10-byte VP8X payload. EXIF flag (bit 3, 0x08) is always set.
func newVP8X(w, h int, alpha, anim bool) []byte {
	d := make([]byte, 10)
	var flags byte = 0x08 // EXIF
	if anim {
		flags |= 0x02
	}
	if alpha {
		flags |= 0x10
	}
	d[0] = flags
	// bytes 1..3 reserved
	dx := uint32(w - 1)
	dy := uint32(h - 1)
	d[4], d[5], d[6] = byte(dx), byte(dx>>8), byte(dx>>16)
	d[7], d[8], d[9] = byte(dy), byte(dy>>8), byte(dy>>16)
	return d
}
