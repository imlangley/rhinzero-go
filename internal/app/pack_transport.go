// pack_transport.go — the live `.pack send` transport plus the two boot-shell
// seams the parent calls (open the cache, capture on real sticker sends).
//
// WHAT THIS IS NOT: a native WhatsApp sticker-pack (StickerPackMessage) send.
// The pinned whatsmeow (c88388f9) exposes whatsmeow.MediaStickerPack but has NO
// media type for the pack thumbnail ("WhatsApp Sticker Pack Thumbnail Keys" /
// /mms/thumbnail-sticker-pack) that a StickerPackMessage's thumbnail* fields
// require. A native pack therefore cannot be assembled on this pin, so this
// transport uses the documented fallback and says so plainly: it delivers the
// requested bounded pack as a sequence of ordinary sticker messages, one at a
// time, streaming each sticker's bytes from the per-chat scope. No code here
// claims a StickerPackMessage was sent and nothing here renders an ACK that
// would imply one.
//
// Partial sends are reported truthfully: if some stickers cannot be read, or a
// send fails partway, the returned error carries how many actually went out, so
// the command layer never tells the user a full pack was delivered when it was
// not.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
)

// OpenPackCache opens the per-chat sticker cache the `.pack` family reads. The
// parent calls this at boot (under the auth root, e.g. filepath.Join(authDir,
// "sticker-pack")) and must Close it on shutdown.
func OpenPackCache(dir string) (*pack.Store, error) {
	return pack.Open(dir)
}

// CaptureSticker records one sticker the bot just produced and sent in chatID.
// The parent wires this after hand-off on the maker send paths (.s/.swm/.smeme/
// .qc/.triggered). Only generated stickers belong here — never a user's raw
// private photo — and a nil store is a no-op so headless boots stay safe.
// Scoping by canonical chatID is what keeps one chat's stickers out of another
// chat's packs.
func CaptureSticker(ctx context.Context, store *pack.Store, chatID string, webp []byte) error {
	if store == nil || len(webp) == 0 {
		return nil
	}
	return store.Capture(ctx, chatID, webp)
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

// PartialSendError reports how many of a pack's stickers actually went out
// before the send stopped. It carries the real counts so logs and callers never
// record a partial delivery as a completed pack; the command layer marks the
// media failure and the dispatcher owns the single user-facing line.
type PartialSendError struct {
	Sent  int
	Total int
	Err   error
}

func (e *PartialSendError) Error() string {
	return fmt.Sprintf("pack transport: sent %d of %d stickers: %v", e.Sent, e.Total, e.Err)
}

func (e *PartialSendError) Unwrap() error { return e.Err }

// SendStickerPack sends the bundle's stickers as sequential sticker messages to
// chatJID. This is the documented fallback, NOT a native pack send. An
// unreadable sticker is skipped (v1 parity: one bad sticker never kills the
// pack), but the returned error is truthful: whenever sent < total — because a
// sticker could not be read, a send failed partway, or the context was canceled
// — it is a *PartialSendError carrying the real counts. nil means every sticker
// went out.
//
// A bundle carries the hashed chat scope it was built for; if that scope does
// not match chatJID this refuses to send, so a caller cannot leak chat A's pack
// into chat B by passing a stale bundle.
func (t *packTransport) SendStickerPack(ctx context.Context, chatJID string, b *pack.Bundle) error {
	if t == nil {
		return errors.New("pack transport: nil transport")
	}
	if t.media == nil {
		return errors.New("pack transport: no media messenger")
	}
	if b == nil || len(b.Stickers) == 0 {
		return pack.ErrPackEmpty
	}
	if b.Scope != "" && b.Scope != pack.ScopeKey(chatJID) {
		return errors.New("pack transport: bundle scope does not match chat")
	}
	total := len(b.Stickers)
	sent := 0
	for _, ref := range b.Stickers {
		if err := ctx.Err(); err != nil {
			return &PartialSendError{Sent: sent, Total: total, Err: err}
		}
		raw, err := b.StickerBytes(ctx, ref.Hash)
		if err != nil {
			// One unreadable sticker must not abort the whole pack, but it does
			// mean fewer than `total` stickers go out — recorded below.
			t.warn("pack_sticker_unreadable", "hash", ref.Hash, "err", err.Error())
			continue
		}
		if err := t.media.SendSticker(ctx, chatJID, "", raw); err != nil {
			return &PartialSendError{Sent: sent, Total: total, Err: err}
		}
		sent++
	}
	if sent < total {
		return &PartialSendError{Sent: sent, Total: total, Err: errors.New("some stickers could not be read")}
	}
	return nil
}

func (t *packTransport) warn(msg string, args ...any) {
	if t.logger != nil {
		t.logger.Warn(msg, args...)
	}
}
