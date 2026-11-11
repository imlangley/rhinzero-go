// pack_transport.go — the live `.pack send` transport plus the two hooks the
// boot shell needs (open/close the cache, capture on real sticker sends).
//
// WHAT THIS IS NOT: a native WhatsApp sticker-pack (StickerPackMessage) send.
// The pinned whatsmeow (c88388f9) exposes whatsmeow.MediaStickerPack but has
// NO media type for the pack thumbnail ("WhatsApp Sticker Pack Thumbnail
// Keys" / /mms/thumbnail-sticker-pack) that a StickerPackMessage needs in its
// thumbnail* fields. A native send therefore cannot be assembled reliably on
// this pin, so this transport does the documented fallback: it delivers the
// requested bounded pack as a sequence of ordinary sticker messages, one at a
// time, streaming each sticker's bytes from the cache. When whatsmeow gains the
// thumbnail media type, replace SendStickerPack's body with a native
// StickerPackMessage + uploads without touching the command layer.
//
// Native pack send is deliberately not implemented and must not be claimed:
// sending a StickerPackMessage without a valid thumbnail upload produces a
// broken pack on the recipient's device.
package app

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
)

// OpenPackCache opens the sticker cache the `.pack` family reads. The parent
// calls this at boot (under the auth root, e.g. filepath.Join(authDir,
// "sticker-pack")) and must Close it on shutdown.
func OpenPackCache(dir string) (*pack.Store, error) {
	return pack.Open(dir)
}

// CaptureSticker records one sticker the bot just produced and sent. The parent
// wires this after hand-off on the actual sticker-send paths (.s/.swm/.smeme/
// .qc/.triggered). Only generated stickers belong here — never a user's raw
// private photo — and a nil store is a no-op so headless boots stay safe.
func CaptureSticker(ctx context.Context, store *pack.Store, webp []byte, emoji string) error {
	if store == nil || len(webp) == 0 {
		return nil
	}
	return store.Capture(ctx, webp, emoji)
}

// NewPackTransport builds the live transport. media is the adapter's
// commands.MediaMessenger (SendSticker); it is nil in headless boots, where the
// transport reports a clear error instead of panicking.
func NewPackTransport(media commands.MediaMessenger, logger *slog.Logger) commands.PackTransport {
	return &packTransport{media: media, logger: logger}
}

type packTransport struct {
	media  commands.MediaMessenger
	logger *slog.Logger
}

// SendStickerPack sends the bundle's stickers as sequential sticker messages.
func (t *packTransport) SendStickerPack(ctx context.Context, chatJID string, b *pack.Bundle) error {
	if t == nil {
		return fmt.Errorf("pack transport: nil transport")
	}
	if t.media == nil {
		return fmt.Errorf("pack transport: no media messenger")
	}
	if b == nil || len(b.Stickers) == 0 {
		return pack.ErrPackEmpty
	}
	sent := 0
	for _, ref := range b.Stickers {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, err := b.StickerBytes(ctx, ref.Hash)
		if err != nil {
			// One unreadable sticker must not abort the whole pack (v1 parity).
			t.warn("pack_sticker_unreadable", "hash", ref.Hash, "err", err.Error())
			continue
		}
		if err := t.media.SendSticker(ctx, chatJID, "", raw); err != nil {
			return fmt.Errorf("pack transport: send sticker %s: %w", ref.Hash, err)
		}
		sent++
	}
	if sent == 0 {
		return fmt.Errorf("pack transport: no sticker in pack %d could be read", b.PackNumber)
	}
	return nil
}

func (t *packTransport) warn(msg string, args ...any) {
	if t.logger != nil {
		t.logger.Warn(msg, args...)
	}
}
