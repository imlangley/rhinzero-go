// adapter.go — the live WhatsApp adapter surfaces backing the command
// layer's mockable interfaces: media messenger, group transport, ephemeral
// send hook. One file so the app package stays the only place that knows
// both sides. Media download needs whatsmeow's per-message cryptos; the
// DownloadMedia hook stays nil until that adapter lands (commands refund
// cleanly on nil, so nothing breaks).
package app

import (
	"context"
	"strings"

	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ephemeral"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// waAdapter satisfies commands.MediaMessenger + GroupActionTransport over
// one *wa.Service.
type waAdapter struct {
	sender *wapkg.Sender
}

func newWAAdapter(svc *wapkg.Service) *waAdapter {
	return &waAdapter{sender: svc.Sender()}
}

// ── commands.MediaMessenger ────────────────────────────────────────────────

func (w *waAdapter) SendSticker(ctx context.Context, chatJID, quotedID string, webp []byte) error {
	_, err := w.sender.SendMedia(ctx, parseJID(chatJID), wapkg.MediaSpec{
		Kind: wapkg.MediaKindSticker, Data: webp, MimeType: "image/webp",
	})
	return err
}

func (w *waAdapter) SendImage(ctx context.Context, chatJID, quotedID, caption string, img []byte) error {
	_, err := w.sender.SendMedia(ctx, parseJID(chatJID), wapkg.MediaSpec{
		Kind: wapkg.MediaKindImage, Data: img, Caption: caption,
	})
	return err
}

func (w *waAdapter) SendVideo(ctx context.Context, chatJID, quotedID, caption string, video []byte) error {
	_, err := w.sender.SendMedia(ctx, parseJID(chatJID), wapkg.MediaSpec{
		Kind: wapkg.MediaKindVideo, Data: video, Caption: caption,
	})
	return err
}

func (w *waAdapter) SendAudio(ctx context.Context, chatJID, quotedID string, audio []byte, ptt bool) error {
	spec := wapkg.MediaSpec{Kind: wapkg.MediaKindAudio, Data: audio}
	if ptt {
		spec.MimeType = "audio/ogg; codecs=opus"
	}
	_, err := w.sender.SendMedia(ctx, parseJID(chatJID), spec)
	return err
}

func parseJID(s string) types.JID {
	jid, _ := types.ParseJID(s)
	return jid
}

// ── commands.GroupActionTransport ──────────────────────────────────────────
//
// The wa.Service does not yet expose the group-mutation IQs; each call
// returns a clear not-implemented error so the command layer refunds and
// reports instead of silently doing nothing. Wiring the IQs is the M6.2
//WhatsApps-shell task; the interfaces here are already final.

func (w *waAdapter) GroupInviteLink(context.Context, string, bool) (string, error) {
	return "", errAdapterNotWired("group invite link")
}
func (w *waAdapter) GroupSetOpen(context.Context, string, bool) error {
	return errAdapterNotWired("group open/close")
}
func (w *waAdapter) GroupParticipants(context.Context, string) ([]string, error) {
	return nil, errAdapterNotWired("group participants")
}
func (w *waAdapter) GroupKick(context.Context, string, string) error {
	return errAdapterNotWired("kick")
}
func (w *waAdapter) GroupPromote(context.Context, string, string) error {
	return errAdapterNotWired("promote")
}
func (w *waAdapter) GroupDemote(context.Context, string, string) error {
	return errAdapterNotWired("demote")
}

type adapterNotWired string

func (e adapterNotWired) Error() string { return "wa adapter not wired: " + string(e) }

func errAdapterNotWired(what string) error { return adapterNotWired(what) }

// ── Ephemeral send hook ────────────────────────────────────────────────────

// ephemeralSendHook stamps the resolved ephemeral expiration onto every
// outbound message per the global policy (v1 applyEphemeralPolicy).
func ephemeralSendHook(a *App) wapkg.SendHook {
	return func(to types.JID, msg *waE2E.Message) *waE2E.Message {
		if msg == nil {
			return msg
		}
		var group, priv, all int
		if a.ConfigMgr != nil {
			snap := a.ConfigMgr.Snapshot()
			group, priv, all = snap.Cfg.EphemeralGroup, snap.Cfg.EphemeralPrivate, snap.Cfg.Ephemeral
		}
		states := ephemeral.ScopeStates{All: all, Group: group, Private: priv}
		isGroup := strings.HasSuffix(strings.ToLower(to.String()), "@g.us")
		if expiration := ephemeral.ResolveExpiration(states, isGroup); expiration > 0 {
			stampEphemeralExpiration(msg, expiration)
		}
		return msg
	}
}

// stampEphemeralExpiration sets contextInfo.expiration on every context-
// carrying leaf (v1 walks the same leaf set inside send.js).
func stampEphemeralExpiration(msg *waE2E.Message, expiration uint32) {
	ensureContext := func(ci **waE2E.ContextInfo) {
		if *ci == nil {
			*ci = &waE2E.ContextInfo{}
		}
		(*ci).Expiration = proto.Uint32(expiration)
	}
	if im := msg.GetImageMessage(); im != nil {
		ensureContext(&im.ContextInfo)
	}
	if vm := msg.GetVideoMessage(); vm != nil {
		ensureContext(&vm.ContextInfo)
	}
	if am := msg.GetAudioMessage(); am != nil {
		ensureContext(&am.ContextInfo)
	}
	if dm := msg.GetDocumentMessage(); dm != nil {
		ensureContext(&dm.ContextInfo)
	}
	if em := msg.GetExtendedTextMessage(); em != nil {
		ensureContext(&em.ContextInfo)
	}
	if sm := msg.GetStickerMessage(); sm != nil {
		ensureContext(&sm.ContextInfo)
	}
	// Plain conversation messages have nowhere to carry expiration —
	// WhatsApp derives it from the chat setting; nothing to stamp.
}
