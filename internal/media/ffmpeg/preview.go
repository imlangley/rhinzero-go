package ffmpeg

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/draw"

	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
)

// StickerPreview decodes a WebP sticker, or the first frame of an animated one
// placed on its canvas.
func StickerPreview(src []byte) (image.Image, error) {
	if !isAnimatedWebP(src) {
		img, _, err := mediaimage.DecodeBounded(bytes.NewReader(src), int64(len(src)), maxConvertDimension)
		return img, err
	}
	end, _ := riffEnd(src)
	canvasW, canvasH := webPCanvasSize(src)
	if canvasW < 1 || canvasH < 1 || canvasW > maxConvertDimension || canvasH > maxConvertDimension {
		return nil, errors.New("ffmpeg: animated webp has no usable canvas")
	}
	for off := 12; off+8 <= end; {
		size := int(binary.LittleEndian.Uint32(src[off+4 : off+8]))
		start := off + 8
		if size < 0 || start+size > end {
			break
		}
		if string(src[off:off+4]) == "ANMF" && size > 16 {
			p := src[start : start+size]
			at := image.Pt(int(readUint24(p[0:3]))*2, int(readUint24(p[3:6]))*2)
			frame, err := decodeWebPFrame(p[16:], int(readUint24(p[6:9]))+1, int(readUint24(p[9:12]))+1)
			if err != nil {
				return nil, err
			}
			canvas := image.NewNRGBA(image.Rect(0, 0, canvasW, canvasH))
			draw.Draw(canvas, frame.Bounds().Sub(frame.Bounds().Min).Add(at), frame, frame.Bounds().Min, draw.Src)
			return canvas, nil
		}
		off = start + size + (size & 1)
	}
	return nil, errors.New("ffmpeg: animated webp has no frame")
}
