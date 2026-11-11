package sticker

import (
	"errors"
)

// injectEXIF replaces any existing EXIF chunk with exif and ensures the
// container carries a VP8X chunk with the EXIF bit set. Simple VP8 / VP8L
// still images are upgraded to VP8X form. EXIF is always the last chunk
// (matches node-webpmux behaviour; golden-tested byte-for-byte).
func injectEXIF(webp, exif []byte) ([]byte, error) {
	chunks, err := parseContainer(webp)
	if err != nil {
		return nil, err
	}
	if len(chunks) == 0 {
		return nil, errors.New("empty WebP container")
	}
	// Strip any existing EXIF chunk (idempotent re-injection) and locate the
	// first image-data chunk (the position VP8X must occupy).
	var kept []chunk
	needsVP8X := true
	insertAt := 0
	for i, c := range chunks {
		switch c.FourCC {
		case "EXIF":
			continue // drop; replaced below
		case "VP8X":
			needsVP8X = false
			kept = append(kept, c)
		case "VP8 ", "VP8L":
			if needsVP8X {
				insertAt = len(kept)
			}
			kept = append(kept, c)
		default:
			kept = append(kept, c)
		}
		_ = i
	}
	if needsVP8X {
		w, h, err := canvasDims(chunks)
		if err != nil {
			return nil, err
		}
		vp8x := chunk{FourCC: "VP8X", Data: newVP8X(w, h, hasAlpha(chunks), isAnimated(chunks))}
		// VP8X goes before the first image chunk.
		kept = append(kept[:insertAt], append([]chunk{vp8x}, kept[insertAt:]...)...)
	} else {
		// Ensure the existing VP8X has the EXIF flag set.
		for i := range kept {
			if kept[i].FourCC == "VP8X" && len(kept[i].Data) >= 1 {
				kept[i].Data[0] |= 0x08
			}
		}
	}
	kept = append(kept, chunk{FourCC: "EXIF", Data: exif})
	return writeContainer(kept), nil
}

// InjectEXIF produces a new WebP with the WhatsApp sticker EXIF attached.
func InjectEXIF(webpBytes []byte, meta Metadata) ([]byte, error) {
	exif, err := BuildWhatsAppEXIF(meta)
	if err != nil {
		return nil, err
	}
	return injectEXIF(webpBytes, exif)
}

// ExtractMetadata reads the WhatsApp sticker metadata out of a WebP.
func ExtractMetadata(webpBytes []byte) (Metadata, error) {
	chunks, err := parseContainer(webpBytes)
	if err != nil {
		return Metadata{}, err
	}
	for _, c := range chunks {
		if c.FourCC == "EXIF" {
			return ParseMetadata(c.Data)
		}
	}
	return Metadata{}, errors.New("no EXIF chunk in WebP")
}

// HasEXIF reports whether the WebP already carries an EXIF chunk.
func HasEXIF(webpBytes []byte) (bool, error) {
	chunks, err := parseContainer(webpBytes)
	if err != nil {
		return false, err
	}
	for _, c := range chunks {
		if c.FourCC == "EXIF" {
			return true, nil
		}
	}
	return false, nil
}
