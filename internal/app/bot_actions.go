// bot_actions.go — adapter-side capture of successful bot-produced sends.
//
// The transport already knows the real acknowledged message id; this seam
// records normalized metadata (chat, id, trusted requester/command, kind) only
// after a confirmed content send. Detail stays empty: reply bodies, captions,
// prompts and URLs are never persisted. It never records a failed/ambiguous
// attempt, progress preamble, reaction, protocol mutation or a send outside the
// admitted command's own chat.
package app

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

// botActionRecordTimeout bounds the detached metadata write; it is a tiny local
// SQLite finalization, never network work.
const botActionRecordTimeout = 2 * time.Second

// recordBotActions persists only confirmed content sends from the admitted
// command's own chat and requester. A trusted runtime marker may stand in for a
// dispatcher handler (the passive sticker reply); the reply envelope alone is
// not enough. Store failure is best effort: the send is already accepted, so it
// must not turn into an error or a replay.
func (w *waAdapter) recordBotActions(ctx context.Context, to types.JID, ids []string, kind string) {
	if w == nil || w.db == nil || kind == "" || dispatch.IsProgress(ctx) {
		return
	}
	env, ok := dispatch.ReplyEnvelope(ctx)
	if !ok || env.ChatJID == "" || env.SenderJID == "" {
		return
	}
	command := env.Command
	if !dispatch.IsAdmitted(ctx) {
		marked, ok := dispatch.BotActionCommand(ctx)
		if !ok {
			return
		}
		command = marked
	}
	if command == "" {
		return
	}
	if to.String() != env.ChatJID && to.ToNonAD().String() != env.ChatJID {
		return
	}
	recCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), botActionRecordTimeout)
	defer cancel()
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		err := w.db.AppendBotAction(recCtx, store.BotAction{
			ChatJID:      env.ChatJID,
			MessageID:    id,
			RequesterJID: env.SenderJID,
			Command:      command,
			Kind:         kind,
		})
		if err != nil {
			if w.logger != nil {
				w.logger.Warn("bot action metadata skipped", slog.String("reason", "store"))
			}
			return
		}
	}
}

// botActionSendKind classifies a proto content leaf after bounded wrapper
// unwrapping. Details stay empty: bodies, captions and file names never enter
// action memory. Reaction/protocol and unknown leaves return ok=false.
func botActionSendKind(msg *waE2E.Message) (kind string, ok bool) {
	inner, _ := ingest.UnwrapMessage(msg)
	if inner == nil {
		return "", false
	}
	if inner.GetConversation() != "" || inner.GetExtendedTextMessage() != nil {
		return "text", true
	}
	switch {
	case inner.GetImageMessage() != nil:
		return "image", true
	case inner.GetVideoMessage() != nil:
		return "video", true
	case inner.GetAudioMessage() != nil:
		return "audio", true
	case inner.GetDocumentMessage() != nil:
		return "document", true
	case inner.GetStickerMessage() != nil:
		return "sticker", true
	case inner.GetInteractiveMessage() != nil:
		return "interactive", true
	case inner.GetButtonsMessage() != nil:
		return "buttons", true
	case inner.GetListMessage() != nil:
		return "list", true
	case inner.GetTemplateMessage() != nil:
		return "template", true
	case inner.GetStickerPackMessage() != nil:
		return "sticker_pack", true
	case inner.GetAlbumMessage() != nil:
		return "album", true
	default:
		return "", false
	}
}

// botActionMediaKind maps a media spec to the stored kind only.
func botActionMediaKind(spec wapkg.MediaSpec) string { return string(spec.Kind) }
