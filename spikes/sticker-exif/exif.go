package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
)

const stickerPackID = "https://github.com/imlangley"

// StickerMetadata mirrors the metadata object v1 passes to exif.writeExif*.
type StickerMetadata struct {
	Packname   string
	Author     string
	Categories []string
}

type stickerJSON struct {
	PackID   string   `json:"sticker-pack-id"`
	Packname string   `json:"sticker-pack-name"`
	Author   string   `json:"sticker-pack-publisher"`
	Emojis   []string `json:"emojis"`
}

// buildEXIF reproduces the exact 22-byte TIFF UserComment header in v1:
// II*\0, IFD at 8, one entry, tag 0x5741 (UserComment), type 7 (UNDEFINED),
// count/offset patched below, offset 22. The JSON is compact (no spaces).
func buildEXIF(m StickerMetadata) ([]byte, error) {
	emojis := m.Categories
	if emojis == nil {
		emojis = []string{""}
	}
	j, err := json.Marshal(stickerJSON{stickerPackID, m.Packname, m.Author, emojis})
	if err != nil {
		return nil, err
	}
	payload := make([]byte, 22, 22+len(j))
	copy(payload, []byte{0x49, 0x49, 0x2a, 0, 8, 0, 0, 0, 1, 0, 0x41, 0x57, 7, 0})
	binary.LittleEndian.PutUint32(payload[14:18], uint32(len(j))) // label count = JSON length
	binary.LittleEndian.PutUint32(payload[18:22], 22)             // UserComment data offset
	return append(payload, j...), nil
}

// parseStickerJSON extracts the UserComment JSON from v1's exact layout.
func parseStickerJSON(exif []byte) (map[string]any, error) {
	if len(exif) < 22 || !bytes.Equal(exif[:14], []byte{0x49, 0x49, 0x2a, 0, 8, 0, 0, 0, 1, 0, 0x41, 0x57, 7, 0}) {
		return nil, errors.New("unsupported WhatsApp sticker EXIF header")
	}
	n, off := int(binary.LittleEndian.Uint32(exif[14:18])), int(binary.LittleEndian.Uint32(exif[18:22]))
	if off < 22 || n < 0 || off+n > len(exif) {
		return nil, fmt.Errorf("EXIF UserComment extent invalid")
	}
	var value map[string]any
	if err := json.Unmarshal(exif[off:off+n], &value); err != nil {
		return nil, err
	}
	return value, nil
}

// injectEXIF replaces an existing EXIF chunk (or appends one) and ensures a
// VP8X exists with the EXIF flag set. Placement mirrors v1 node-webpmux: EXIF
// goes LAST in the chunk list (after VP8/VP8L or ANIM/ANMF).
func injectEXIF(webp, exif []byte) ([]byte, error) {
	chunks, err := parseContainer(webp)
	if err != nil {
		return nil, err
	}
	if _, err := parseStickerJSON(exif); err != nil {
		return nil, err
	}
	vp8x := -1
	for i := range chunks {
		if chunks[i].FourCC == "VP8X" {
			vp8x = i
			break
		}
	}
	if vp8x < 0 {
		w, h, err := canvasDims(chunks)
		if err != nil {
			return nil, err
		}
		chunks = append([]chunk{{FourCC: "VP8X", Data: newVP8X(w, h, hasAlpha(chunks), false)}}, chunks...)
		vp8x = 0
	} else {
		chunks[vp8x].Data = append([]byte(nil), chunks[vp8x].Data...) // don't alias input
		if len(chunks[vp8x].Data) < 10 {
			return nil, errors.New("invalid VP8X payload")
		}
		chunks[vp8x].Data[0] |= 0x08 // set EXIF flag, preserve the rest
	}

	out := make([]chunk, 0, len(chunks)+1)
	for _, c := range chunks {
		if c.FourCC != "EXIF" {
			out = append(out, c)
		}
	}
	out = append(out, chunk{FourCC: "EXIF", Data: exif})
	return writeContainer(out), nil
}
