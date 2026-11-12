package search

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	// Image decoders register their formats; a webp sniff + jpeg/png/gif are
	// all WhatsApp accepts for a sticker pipeline input.
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	_ "golang.org/x/image/webp"
)

// GuardBytes enforces the byte ceiling BEFORE any decode work and returns a
// descriptive error. v1 enforced the same 8 MiB image limit in fetchGuards.
func GuardBytes(data []byte, max int) error {
	if len(data) == 0 {
		return errors.New("search: media kosong")
	}
	if len(data) > max {
		return fmt.Errorf("search: media melebihi %d byte", max)
	}
	return nil
}

// sniffImageMIME reports the image MIME type from magic bytes (never the
// declared Content-Type, which an attacker controls). Empty means "not a
// supported still image".
func sniffImageMIME(data []byte) string {
	switch {
	case len(data) >= 4 && bytes.HasPrefix(data, []byte("\x89PNG")):
		return "image/png"
	case len(data) >= 3 && bytes.HasPrefix(data, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case len(data) >= 6 && (bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a"))):
		return "image/gif"
	case len(data) >= 12 && bytes.HasPrefix(data, []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return "image/webp"
	default:
		return ""
	}
}

// sniffVideoMIME reports the video MIME type from magic bytes. Empty means
// "not a supported container". v1 trusted the platform; here a pinvid
// download is only forwarded after this check.
func sniffVideoMIME(data []byte) string {
	switch {
	case len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")):
		return "video/mp4"
	case len(data) >= 4 && bytes.HasPrefix(data, []byte("\x1a\x45\xdf\xa3")):
		return "video/webm"
	default:
		return ""
	}
}

// ValidateVideoInput is the trust-boundary check for a downloaded video:
// byte ceiling plus container sniff. It returns the detected MIME.
func ValidateVideoInput(data []byte, maxBytes int) (string, error) {
	if err := GuardBytes(data, maxBytes); err != nil {
		return "", err
	}
	mime := sniffVideoMIME(data)
	if mime == "" {
		return "", fmt.Errorf("%w: bukan video yang didukung", ErrUnsupportedMedia)
	}
	return mime, nil
}

// ValidateImageStickerInput is the trust-boundary check for a sticker source
// (v1 pinstik): byte ceiling, magic-byte image sniff, and a bounded decode
// that rejects decompression bombs before pixel allocation
// (internal/media/image.DecodeBounded). It returns the decoded image so the
// caller does not decode twice.
func ValidateImageStickerInput(data []byte, maxBytes int) (image.Image, string, error) {
	if err := GuardBytes(data, maxBytes); err != nil {
		return nil, "", err
	}
	mime := sniffImageMIME(data)
	if mime == "" {
		return nil, "", fmt.Errorf("%w: bukan gambar yang didukung", ErrUnsupportedMedia)
	}
	img, _, err := mediaimage.DecodeBounded(bytes.NewReader(data), int64(maxBytes), maxImageDimension)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrUnsupportedMedia, err)
	}
	return img, mime, nil
}
