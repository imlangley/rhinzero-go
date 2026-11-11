// Package sticker provides a pure-Go WebP RIFF container muxer with WhatsApp
// EXIF metadata injection. Output is byte-identical to node-webpmux.
//
// WhatsApp's EXIF format is a 22-byte TIFF UserComment block followed by a
// compact JSON payload. The JSON keys are exactly:
//
//	sticker-pack-id, sticker-pack-name, sticker-pack-publisher, emojis
package sticker

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
)

const packID = "https://github.com/imlangley"

// Metadata holds the WhatsApp sticker-pack metadata written into the EXIF
// UserComment chunk.
type Metadata struct {
	PackID              string   // sticker-pack-id (default: packID constant above)
	PackName            string   // sticker-pack-name
	Publisher           string   // sticker-pack-publisher
	Emojis              []string // emojis (default [""])
	AndroidAppStoreLink string   // optional Android link
	IOSAppStoreLink     string   // optional iOS link
}

// stickerJSON is the exact JSON shape v1's node-webpmux writes.
type stickerJSON struct {
	PackID      string   `json:"sticker-pack-id"`
	PackName    string   `json:"sticker-pack-name"`
	Publisher   string   `json:"sticker-pack-publisher"`
	Emojis      []string `json:"emojis"`
	AndroidLink string   `json:"android-app-store-link,omitempty"`
	IOSLink     string   `json:"ios-app-store-link,omitempty"`
}

// BuildWhatsAppEXIF produces the exact 22-byte TIFF header + AW UserComment
// JSON payload used by WhatsApp. The layout matches node-webpmux byte-for-byte:
//
//	II*\0 | IFD offset 8 | entry count 1 | tag 0x5741 (AW) type 7 (UNDEFINED)
//	| count (JSON length) | offset 22 | JSON bytes (compact, no extra NUL).
func BuildWhatsAppEXIF(meta Metadata) ([]byte, error) {
	pack := meta.PackID
	if pack == "" {
		pack = packID
	}
	emojis := meta.Emojis
	if len(emojis) == 0 {
		emojis = []string{""}
	}
	payload := stickerJSON{
		PackID:      pack,
		PackName:    meta.PackName,
		Publisher:   meta.Publisher,
		Emojis:      emojis,
		AndroidLink: meta.AndroidAppStoreLink,
		IOSLink:     meta.IOSAppStoreLink,
	}
	jsonBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	// 22-byte TIFF header (little-endian):
	// bytes 0-3:  49 49 2a 00  (II*\0 — little-endian TIFF)
	// bytes 4-7:  08 00 00 00  (IFD offset = 8)
	// bytes 8-9:  01 00        (number of entries = 1)
	// bytes 10-13: 41 57 07 00 (tag 0x5741, type 7 UNDEFINED)
	// bytes 14-17: <uint32 count = json length>
	// bytes 18-21: <uint32 offset = 22>
	header := make([]byte, 22, 22+len(jsonBytes))
	copy(header, []byte{0x49, 0x49, 0x2a, 0, 8, 0, 0, 0, 1, 0, 0x41, 0x57, 7, 0})
	binary.LittleEndian.PutUint32(header[14:18], uint32(len(jsonBytes)))
	binary.LittleEndian.PutUint32(header[18:22], 22)
	return append(header, jsonBytes...), nil
}

// ParseMetadata extracts the sticker metadata from a WebP's EXIF chunk.
// Returns an error if the EXIF chunk does not contain a valid WhatsApp
// UserComment JSON.
func ParseMetadata(exifBytes []byte) (Metadata, error) {
	m, err := parseStickerJSON(exifBytes)
	if err != nil {
		return Metadata{}, err
	}
	packName, _ := m["sticker-pack-name"].(string)
	publisher, _ := m["sticker-pack-publisher"].(string)
	packID2, _ := m["sticker-pack-id"].(string)
	emojisRaw, _ := m["emojis"].([]any)
	emojis := make([]string, len(emojisRaw))
	for i, e := range emojisRaw {
		if s, ok := e.(string); ok {
			emojis[i] = s
		}
	}
	return Metadata{
		PackID:    packID2,
		PackName:  packName,
		Publisher: publisher,
		Emojis:    emojis,
	}, nil
}

// parseStickerJSON extracts the JSON from the WhatsApp EXIF UserComment layout.
func parseStickerJSON(exif []byte) (map[string]any, error) {
	if len(exif) < 22 {
		return nil, errors.New("EXIF too short")
	}
	// Verify TIFF header: II*\0 | IFD offset 8 | entry count 1 | tag 0x5741 | type 7
	if !bytes.Equal(exif[:4], []byte{0x49, 0x49, 0x2a, 0}) ||
		!bytes.Equal(exif[8:10], []byte{1, 0}) ||
		!bytes.Equal(exif[10:14], []byte{0x41, 0x57, 7, 0}) {
		return nil, errors.New("unsupported WhatsApp sticker EXIF header")
	}
	n := int(binary.LittleEndian.Uint32(exif[14:18]))
	off := int(binary.LittleEndian.Uint32(exif[18:22]))
	if off < 22 || n < 0 || off+n > len(exif) {
		return nil, fmt.Errorf("EXIF UserComment extent invalid: off=%d n=%d len=%d", off, n, len(exif))
	}
	var value map[string]any
	if err := json.Unmarshal(exif[off:off+n], &value); err != nil {
		return nil, err
	}
	return value, nil
}
