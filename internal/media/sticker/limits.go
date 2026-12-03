package sticker

// WhatsApp's published sticker limits (WhatsApp/stickers iOS Limits.swift,
// mirrored by the official Android sample): a 512x512 WebP canvas, static
// stickers up to 100 KiB and animated stickers up to 500 KiB. The consumer
// client is more lenient in practice, but generated stickers target the
// published values so they also survive pack import.
const (
	MaxSide          = 512
	MaxStaticBytes   = 100 * 1024
	MaxAnimatedBytes = 500 * 1024
)
