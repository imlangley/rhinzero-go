// adapter.go — the live WhatsApp adapter surfaces backing the command
// layer's mockable interfaces: media messenger, group transport, media
// download, ephemeral send hook. One file so the app package stays the only
// place that knows both sides.
package app

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ephemeral"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// waAdapter satisfies commands.MediaMessenger + GroupActionTransport + the
// dispatcher's ReplyMessenger + GroupInspector over one *wa.Service.
type waAdapter struct {
	sender *wapkg.Sender
	client *whatsmeow.Client
	// db backs the group-ban lookup; botJID the bot-admin flag.
	db     *store.DB
	botJID string
	// download and setAnnounce are the client-IQ seams; tests inject them to
	// exercise selection/polarity logic without a live socket.
	download    func(context.Context, *waE2E.Message) ([]byte, error)
	setAnnounce func(context.Context, types.JID, bool) error
}

func newWAAdapter(svc *wapkg.Service, db *store.DB, botJID string) *waAdapter {
	c := svc.Client()
	return &waAdapter{sender: svc.Sender(), client: c, db: db, botJID: botJID, download: c.DownloadAny, setAnnounce: c.SetGroupAnnounce}
}

// ── dispatch.ReplyMessenger ────────────────────────────────────────────────

func (w *waAdapter) ReplyText(ctx context.Context, chatJID, quotedID, text string) error {
	chat := parseJID(chatJID)
	if quotedID != "" {
		_, err := w.sender.SendReply(ctx, chat, text, wapkg.ReplyKey{RemoteJID: chatJID, ID: quotedID})
		return err
	}
	_, err := w.sender.SendText(ctx, chat, text)
	return err
}

func (w *waAdapter) React(ctx context.Context, chatJID, targetMsgID, emoji string) error {
	// An empty emoji clears the existing reaction (v1 react parity).
	_, err := w.sender.SendReaction(ctx, parseJID(chatJID), emoji, wapkg.ReplyKey{RemoteJID: chatJID, ID: targetMsgID})
	return err
}

func (w *waAdapter) RevokeMessage(ctx context.Context, chatJID, senderJID, msgID string) error {
	if _, err := w.client.RevokeMessage(ctx, parseJID(chatJID), types.MessageID(msgID)); err != nil {
		return fmt.Errorf("wa adapter: revoke: %w", err)
	}
	return nil
}

// abortReaction is the dispatcher's reject hook for reaction frames: a ❌ on
// the reaction target (v1 abortReaction → reactStage "failed" parity).
func (w *waAdapter) abortReaction(ctx context.Context, cc *dispatch.CommandContext, reason string) {
	if cc == nil || cc.Envelope.ReactionTargetID == "" {
		return
	}
	_ = w.React(ctx, cc.Envelope.ChatJID, cc.Envelope.ReactionTargetID, "❌")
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
// Direct whatsmeow group IQs (v1 client.group.*).

func (w *waAdapter) GroupInviteLink(ctx context.Context, groupJID string, reset bool) (string, error) {
	jid, err := types.ParseJID(groupJID)
	if err != nil {
		return "", fmt.Errorf("wa adapter: parse group jid: %w", err)
	}
	link, err := w.client.GetGroupInviteLink(ctx, jid, reset)
	if err != nil {
		return "", fmt.Errorf("wa adapter: invite link: %w", err)
	}
	return link, nil
}

func (w *waAdapter) GroupSetOpen(ctx context.Context, groupJID string, locked bool) error {
	jid, err := types.ParseJID(groupJID)
	if err != nil {
		return fmt.Errorf("wa adapter: parse group jid: %w", err)
	}
	// locked means "only admins may send" == WhatsApp announce mode
	// (v1 group.js: open -> announcement false, close -> announcement true).
	if err := w.setAnnounce(ctx, jid, locked); err != nil {
		return fmt.Errorf("wa adapter: set announce: %w", err)
	}
	return nil
}

func (w *waAdapter) GroupParticipants(ctx context.Context, groupJID string) ([]string, error) {
	jid, err := types.ParseJID(groupJID)
	if err != nil {
		return nil, fmt.Errorf("wa adapter: parse group jid: %w", err)
	}
	info, err := w.client.GetGroupInfo(ctx, jid)
	if err != nil {
		return nil, fmt.Errorf("wa adapter: group info: %w", err)
	}
	out := make([]string, len(info.Participants))
	for i, p := range info.Participants {
		out[i] = p.JID.String()
	}
	return out, nil
}

// ── dispatch.GroupInspector ────────────────────────────────────────────────

// IsGroupAdmin resolves both admin flags from one GetGroupInfo round-trip.
// LID and phone fallbacks match mixed-addressing groups (v1 group.js admin
// set carries both shapes).
func (w *waAdapter) IsGroupAdmin(ctx context.Context, groupJID, userJID string) (bool, bool, error) {
	jid, err := types.ParseJID(groupJID)
	if err != nil {
		return false, false, fmt.Errorf("wa adapter: parse group jid: %w", err)
	}
	info, err := w.client.GetGroupInfo(ctx, jid)
	if err != nil {
		return false, false, fmt.Errorf("wa adapter: group info: %w", err)
	}
	isAdmin := func(member string) bool {
		mj, err := types.ParseJID(member)
		if err != nil || mj.IsEmpty() {
			return false
		}
		me := mj.ToNonAD().String()
		for _, p := range info.Participants {
			matched := false
			for _, id := range []types.JID{p.JID, p.LID, p.PhoneNumber} {
				if !id.IsEmpty() && id.ToNonAD().String() == me {
					matched = true
					break
				}
			}
			if matched {
				return p.IsAdmin || p.IsSuperAdmin
			}
		}
		return false
	}
	return isAdmin(userJID), isAdmin(w.botJID), nil
}

// IsCommandBanned reads the group's banned_cmds list from the store.
func (w *waAdapter) IsCommandBanned(ctx context.Context, groupJID, cmd string) (bool, error) {
	g, err := groups.Settings(ctx, w.db, groupJID)
	if err != nil {
		return false, fmt.Errorf("wa adapter: group settings: %w", err)
	}
	for _, b := range groups.BannedCmds(g) {
		if strings.EqualFold(b, cmd) {
			return true, nil
		}
	}
	return false, nil
}

// groupMemberMutation drives one membership/rank IQ; action selects the
// whatsmeow operation.
func (w *waAdapter) groupMemberMutation(ctx context.Context, groupJID, userJID string, action whatsmeow.ParticipantChange) error {
	gjid, err := types.ParseJID(groupJID)
	if err != nil {
		return fmt.Errorf("wa adapter: parse group jid: %w", err)
	}
	ujid, err := types.ParseJID(userJID)
	if err != nil {
		return fmt.Errorf("wa adapter: parse user jid: %w", err)
	}
	if _, err := w.client.UpdateGroupParticipants(ctx, gjid, []types.JID{ujid}, action); err != nil {
		return fmt.Errorf("wa adapter: %s participant: %w", action, err)
	}
	return nil
}

func (w *waAdapter) GroupKick(ctx context.Context, groupJID, userJID string) error {
	return w.groupMemberMutation(ctx, groupJID, userJID, whatsmeow.ParticipantChangeRemove)
}

func (w *waAdapter) GroupAdd(ctx context.Context, groupJID, userJID string) error {
	return w.groupMemberMutation(ctx, groupJID, userJID, whatsmeow.ParticipantChangeAdd)
}

func (w *waAdapter) GroupPromote(ctx context.Context, groupJID, userJID string) error {
	return w.groupMemberMutation(ctx, groupJID, userJID, whatsmeow.ParticipantChangePromote)
}

func (w *waAdapter) GroupDemote(ctx context.Context, groupJID, userJID string) error {
	return w.groupMemberMutation(ctx, groupJID, userJID, whatsmeow.ParticipantChangeDemote)
}

// ── commands.DownloadMediaFunc ─────────────────────────────────────────────

// downloadMedia resolves the command's media bytes: the quoted target when it
// carries media, else the attached message. Errors (never empty+nil) so the
// command layer refunds the user's credits.
func (w *waAdapter) downloadMedia(ctx context.Context, env ingest.Envelope) ([]byte, string, error) {
	raw := env.Raw
	if env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone {
		raw = env.Quoted.RawQuoted
	}
	if raw == nil || ingest.DetectMediaKind(raw) == ingest.MediaNone {
		return nil, "", fmt.Errorf("wa adapter: no media in message %s", env.MessageID)
	}
	data, err := w.download(ctx, raw)
	if err != nil {
		return nil, "", fmt.Errorf("wa adapter: download media: %w", err)
	}
	mime := env.Media.MimeType
	if env.Quoted != nil && env.Quoted.Media.Kind != ingest.MediaNone {
		mime = env.Quoted.Media.MimeType
	}
	if mime == "" {
		mime = http.DetectContentType(data)
	}
	return data, mime, nil
}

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
