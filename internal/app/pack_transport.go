// pack_transport.go — the live `.pack send` transport plus the two boot-shell
// seams the parent calls (open the cache, capture on real sticker sends).
//
// `.pack send <n>` sends ONE native WhatsApp StickerPackMessage: ZIP + JPEG
// cover are encrypted with one shared media key, uploaded through the pinned
// whatsmeow client, and the single proto goes through the shared SendProto
// funnel. See internal/wa/sticker_pack.go for the Zapo-derived wire contract.
// There is no sequential-sticker fallback: a partial or failed send is an
// error, never a claimed successful pack.
package app

import (
	"context"
	"errors"
	"log/slog"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"github.com/imlangley/rhinzero-go/internal/media/sticker"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// OpenPackCache opens the per-chat sticker cache the `.pack` family reads. The
// parent calls this at boot (under the auth root, e.g. filepath.Join(authDir,
// "sticker-pack")) and must Close it on shutdown.
func OpenPackCache(dir string) (*pack.Store, error) {
	store, err := pack.Open(dir)
	if err != nil {
		return nil, err
	}
	store.Shrink = func(ctx context.Context, webp []byte) ([]byte, error) {
		out, _, err := ffmpeg.ConvertToSticker(ctx, webp, false, sticker.Metadata{PackName: pack.PackName, Publisher: pack.Publisher})
		return out, err
	}
	return store, nil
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

// CaptureSoundSticker records both payloads only after the transport accepts them.
func CaptureSoundSticker(ctx context.Context, store *pack.Store, chatID string, webp, audio []byte, durationMS uint32, waveform []byte) error {
	if store == nil || len(webp) == 0 {
		return nil
	}
	return store.CaptureSound(ctx, chatID, webp, audio, durationMS, waveform)
}

// nativePackSender is the narrow transport seam. The live waAdapter implements
// it; headless tests inject a fake and never open a WhatsApp socket.
type nativePackSender interface {
	SendStickerPack(ctx context.Context, chatJID string, b *pack.Bundle) error
}

// NewPackTransport builds the live transport. sender is the adapter bound to
// the active WhatsApp sender/client; nil reports a clear error instead of
// panicking in a headless boot.
func NewPackTransport(sender nativePackSender, _ *slog.Logger) commands.PackTransport {
	t := &packTransport{sender: sender}
	if interactive, ok := sender.(nativePackInteractiveSender); ok {
		return &interactivePackTransport{packTransport: t, interactive: interactive}
	}
	return t
}

type nativePackInteractiveSender interface {
	SendInteractive(context.Context, string, *waE2E.Message) error
}

type interactivePackTransport struct {
	*packTransport
	interactive nativePackInteractiveSender
}

func (t *interactivePackTransport) SendInteractive(ctx context.Context, chatJID string, msg *waE2E.Message) error {
	return t.interactive.SendInteractive(ctx, chatJID, msg)
}

type packTransport struct {
	sender nativePackSender
}

// SendStickerPack sends the bundle as one native pack to chatJID. A bundle
// carries the hashed chat scope it was built for; a stale bundle cannot leak
// chat A's pack into chat B. Errors preserve the sender's cause.
func (t *packTransport) SendStickerPack(ctx context.Context, chatJID string, b *pack.Bundle) error {
	if t == nil {
		return errors.New("pack transport: nil transport")
	}
	if t.sender == nil {
		return errors.New("pack transport: no pack sender")
	}
	if b == nil || len(b.Stickers) == 0 {
		return pack.ErrPackEmpty
	}
	if b.Scope != "" && b.Scope != pack.ScopeKey(chatJID) {
		return errors.New("pack transport: bundle scope does not match chat")
	}
	return t.sender.SendStickerPack(ctx, chatJID, b)
}

// SendStickerPack is the waAdapter's native-pack implementation. The proto
// send already went through Sender.SendProto (hooks included); recording the
// effect here prevents a later reaction failure from replaying an accepted
// pack send.
func (w *waAdapter) SendStickerPack(ctx context.Context, chatJID string, b *pack.Bundle) error {
	if w == nil || w.sender == nil {
		return errors.New("pack transport: no WhatsApp sender")
	}
	to := parseJID(chatJID)
	send := w.sendPack
	if send == nil {
		send = wapkg.NewStickerPackSender(w.sender, w.client).Send
	}
	result, err := send(ctx, to, b)
	if err != nil {
		return err
	}
	dispatch.RecordEffect(ctx)
	w.recordBotActions(ctx, to, []string{string(result.ID)}, "sticker_pack")
	return nil
}
