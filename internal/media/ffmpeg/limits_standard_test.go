package ffmpeg

import (
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"strconv"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/sticker"
)

// TestConvertLimitsFollowSharedPolicy pins the converter/sticker bounds to the
// shared media policy. The converter keeps the lower 64 MiB input decode guard
// while its output matches the 100 MB inline media cap; the sticker ceilings
// stay at WhatsApp's published 512 px / 100 KiB / 500 KiB / 10 s.
func TestConvertLimitsFollowSharedPolicy(t *testing.T) {
	if MaxConvertInputBytes != media.MaxConvertBytes {
		t.Fatalf("convert input = %d, want shared convert guard %d", MaxConvertInputBytes, media.MaxConvertBytes)
	}
	if MaxNormalizeInputBytes != media.MaxConvertBytes {
		t.Fatalf("normalize input = %d, want shared convert guard %d", MaxNormalizeInputBytes, media.MaxConvertBytes)
	}
	if MaxConvertOutputBytes != media.MaxInlineBytes {
		t.Fatalf("convert output = %d, want shared inline cap %d", MaxConvertOutputBytes, media.MaxInlineBytes)
	}
	if MaxConvertOutputBytes <= MaxConvertInputBytes {
		t.Fatalf("convert output %d must exceed the input guard %d", MaxConvertOutputBytes, MaxConvertInputBytes)
	}
	if cwebpMaxInputBytes != media.MaxDecodeBytes || cwebpMaxOutputBytes != media.MaxDecodeBytes {
		t.Fatalf("cwebp caps = %d/%d, want shared decode guard %d",
			cwebpMaxInputBytes, cwebpMaxOutputBytes, media.MaxDecodeBytes)
	}
	if MaxStickerBytes != media.MaxStickerAnimatedBytes ||
		MaxStaticStickerBytes != media.MaxStickerStaticBytes ||
		MaxVideoStickerSeconds != media.MaxStickerSeconds {
		t.Fatalf("sticker bounds drift from shared media policy: animated=%d static=%d seconds=%d",
			MaxStickerBytes, MaxStaticStickerBytes, MaxVideoStickerSeconds)
	}
	if MaxStickerBytes != 500*1024 || MaxStaticStickerBytes != 100*1024 || MaxVideoStickerSeconds != 10 {
		t.Fatalf("published sticker bounds changed: animated=%d static=%d seconds=%d",
			MaxStickerBytes, MaxStaticStickerBytes, MaxVideoStickerSeconds)
	}
}

// TestOversizeInputsCarryTypedSize proves every converter/sticker source guard
// returns the typed media size cause (so the dispatcher prints one size hint)
// while Burik keeps its input-policy sentinel. One 64 MiB buffer is reused.
func TestOversizeInputsCarryTypedSize(t *testing.T) {
	src := make([]byte, MaxConvertInputBytes+1)
	var size *media.SizeError

	_, err := Convert(context.Background(), src, FormatPNG)
	if !errors.As(err, &size) || size.Size != uint64(len(src)) || size.Cap != int64(MaxConvertInputBytes) {
		t.Fatalf("Convert err = %v, want typed %d over %d", err, len(src), MaxConvertInputBytes)
	}
	for _, want := range []string{strconv.Itoa(len(src)), strconv.Itoa(MaxConvertInputBytes)} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("Convert error %q missing %q", err, want)
		}
	}

	if _, _, err := ConvertToSticker(context.Background(), src, false, sticker.Metadata{}); !errors.As(err, &size) {
		t.Fatalf("ConvertToSticker err = %v, want a typed size cause", err)
	}

	if _, err := Burik(context.Background(), src, FormatJPEG, false); !errors.As(err, &size) || !errors.Is(err, ErrBurikInput) {
		t.Fatalf("Burik err = %v, want typed size + ErrBurikInput", err)
	}
}

// pngBombHeader is a PNG that stops right after a valid IHDR, so its declared
// dimensions are readable while no pixels exist.
func pngBombHeader(w, h int) []byte {
	hdr := []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0, 0, 0, 0,
		0, 0, 0, 0,
		0x08, 0x06, 0x00, 0x00, 0x00,
		0, 0, 0, 0,
	}
	binary.BigEndian.PutUint32(hdr[16:20], uint32(w))
	binary.BigEndian.PutUint32(hdr[20:24], uint32(h))
	binary.BigEndian.PutUint32(hdr[29:33], crc32.ChecksumIEEE(hdr[12:29]))
	return hdr
}

// TestCompressImageToFitRejectsPixelBomb proves the compression path reads the
// header and refuses an over-area still BEFORE ffmpeg decodes the full frame;
// the scale filter alone would run after decode.
func TestCompressImageToFitRejectsPixelBomb(t *testing.T) {
	hdr := pngBombHeader(8192, 8192) // 67 Mpx, over the 32 Mpx shared cap
	_, err := CompressImageToFit(context.Background(), hdr, 1)
	if err == nil || !strings.Contains(err.Error(), "px cap") {
		t.Fatalf("CompressImageToFit err = %v, want the px cap rejection", err)
	}
}
