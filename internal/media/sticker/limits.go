package sticker

import "github.com/imlangley/rhinzero-go/internal/media"

// WhatsApp's published sticker limits (WhatsApp/stickers iOS Limits.swift,
// mirrored by the official Android sample): a 512x512 WebP canvas, static
// stickers up to 100 KiB and animated stickers up to 500 KiB. The consumer
// client is more lenient in practice, but generated stickers target the
// published values so they also survive pack import. The values live in the
// shared media package; these aliases keep the existing callers readable.
const (
	MaxSide          = media.StickerSide
	MaxStaticBytes   = media.MaxStickerStaticBytes
	MaxAnimatedBytes = media.MaxStickerAnimatedBytes
)
