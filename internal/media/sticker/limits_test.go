package sticker

import (
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media"
)

// TestLimitsFollowSharedPolicy pins the sticker aliases to the shared media
// policy and to WhatsApp's published limits: a 512 canvas, 100 KiB static and
// 500 KiB animated. These are the numeric boundaries the maker and pack paths
// rely on, so a silent change to either side must fail here.
func TestLimitsFollowSharedPolicy(t *testing.T) {
	if MaxSide != media.StickerSide || MaxStaticBytes != media.MaxStickerStaticBytes || MaxAnimatedBytes != media.MaxStickerAnimatedBytes {
		t.Fatalf("sticker aliases drift from shared media policy: side=%d static=%d animated=%d",
			MaxSide, MaxStaticBytes, MaxAnimatedBytes)
	}
	if MaxSide != 512 || MaxStaticBytes != 100*1024 || MaxAnimatedBytes != 500*1024 {
		t.Fatalf("published WhatsApp sticker limits changed: side=%d static=%d animated=%d",
			MaxSide, MaxStaticBytes, MaxAnimatedBytes)
	}
}
