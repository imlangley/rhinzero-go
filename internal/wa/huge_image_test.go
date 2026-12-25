package wa

import (
	"bytes"
	"image"
	"image/png"
	"testing"
)

// No image is refused for its pixels. One over the memory budget goes without
// a preview instead of being opened.
func TestImagesOfAnyPixelSizeAreSent(t *testing.T) {
	for _, tc := range []struct {
		w, h    int
		preview bool
	}{{9000, 20, true}, {40_000, 900, false}} {
		var buf bytes.Buffer
		if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, tc.w, tc.h))); err != nil {
			t.Fatal(err)
		}
		spec, err := validateMedia(MediaSpec{Kind: MediaKindImage, Data: buf.Bytes()})
		if err == nil {
			spec, err = ensureThumbnail(t.Context(), spec)
		}
		if err != nil || (len(spec.JPEGThumbnail) > 0) != tc.preview {
			t.Errorf("%dx%d: preview %d bytes, %v", tc.w, tc.h, len(spec.JPEGThumbnail), err)
		}
	}
}
