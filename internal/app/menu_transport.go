// menu_transport.go — the optional document seam the menu uses to deliver the
// v1 document mode (others.js:722-753) in ONE message. The body is the caller's
// OPAQUE document bytes (v1 passes []byte("Rhinzero Menu") labelled
// application/pdf); per the operator's v1-fidelity choice it is NOT validated or
// re-encoded and is not guaranteed to be a structurally valid PDF. The seam adds
// caption, JPEG thumbnail and trusted quote and never emits the caption as a
// separate message.
package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
)

// SendMenuDocument sends one document with an optional raw JPEG thumbnail,
// caption and trusted quote through the same upload/send/effect funnel as the
// sibling document wrappers (caps, ephemeral hooks, dispatch effect). The
// thumbnail is validated by the shared wa spec boundary before upload.
func (w *waAdapter) SendMenuDocument(ctx context.Context, chatJID, quotedID, fileName, mime, caption string, data, thumbnail []byte) error {
	if len(data) == 0 {
		return errors.New("wa adapter: send menu document: empty payload")
	}
	if int64(len(data)) > mediaDocumentCap {
		return fmt.Errorf("menu document exceeds size limit: %w", media.TooLarge(uint64(len(data)), mediaDocumentCap))
	}
	name := strings.TrimSpace(fileName)
	if name == "" {
		return errors.New("wa adapter: send menu document: empty file name")
	}
	_, err := w.sendMediaEffect(ctx, parseJID(chatJID), wapkg.MediaSpec{
		Kind:          wapkg.MediaKindDocument,
		Data:          data,
		MimeType:      resolveDocumentMime(mime, data),
		FileName:      name,
		Caption:       caption,
		JPEGThumbnail: thumbnail,
		Quote:         w.menuQuote(ctx, chatJID, quotedID),
	})
	return err
}

// menuQuote resolves the menu document quote ONLY from the trusted dispatch
// envelope: the id must belong to this chat's command message or its quoted
// target, and only that target's real leaf + sender are used. A bare, unknown or
// wrong-chat id yields no quote instead of a fabricated key-only bubble.
func (w *waAdapter) menuQuote(ctx context.Context, chatJID, quotedID string) *wapkg.ReplyKey {
	if quotedID == "" {
		return nil
	}
	env, ok := dispatch.ReplyEnvelope(ctx)
	if !ok {
		return nil
	}
	target, matched := matchEnvelopeTarget(env, chatJID, quotedID)
	if !matched || target.leaf == nil || target.sender == "" {
		return nil
	}
	return &wapkg.ReplyKey{RemoteJID: chatJID, ID: quotedID, Participant: target.sender, FromMe: target.fromMe, Quoted: target.leaf}
}
