// adapter.go — the live WhatsApp adapter surfaces backing the command
// layer's mockable interfaces: media messenger, group transport, media
// download, ephemeral send hook. One file so the app package stays the only
// place that knows both sides.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ephemeral"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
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
	logger *slog.Logger
	// download and setAnnounce are the client-IQ seams; tests inject them to
	// exercise selection/polarity logic without a live socket.
	download    func(context.Context, whatsmeow.DownloadableMessage) ([]byte, error)
	setAnnounce func(context.Context, types.JID, bool) error
}

func newWAAdapter(svc *wapkg.Service, db *store.DB, botJID string, logger *slog.Logger) *waAdapter {
	c := svc.Client()
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &waAdapter{sender: svc.Sender(), client: c, db: db, botJID: botJID, logger: logger, download: c.Download, setAnnounce: c.SetGroupAnnounce}
}

// ── dispatch.ReplyMessenger ────────────────────────────────────────────────

func (w *waAdapter) ReplyText(ctx context.Context, chatJID, quotedID, quotedSender, text string) error {
	chat := parseJID(chatJID)
	if quotedID != "" {
		_, err := w.sender.SendReply(ctx, chat, text, wapkg.ReplyKey{RemoteJID: chatJID, ID: quotedID, Participant: quotedSender})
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
	if err := ctx.Err(); err != nil {
		return err
	}
	chat, err := types.ParseJID(chatJID)
	if err != nil || strings.Count(chatJID, "@") != 1 || chat.User == "" || strings.TrimSpace(msgID) == "" {
		return errors.New("wa adapter: revoke: invalid target")
	}
	switch chat.Server {
	case types.DefaultUserServer, types.HiddenUserServer, types.GroupServer:
	default:
		return errors.New("wa adapter: revoke: unsupported chat")
	}
	sender, err := revokeSender(senderJID)
	if err != nil {
		return err
	}
	if w.client == nil || w.client.Store == nil || w.sender == nil {
		return errors.New("wa adapter: revoke: own identity unavailable")
	}
	sender = sender.ToNonAD()
	own, ownLID := w.client.Store.GetJID().ToNonAD(), w.client.Store.GetLID().ToNonAD()
	// The old API revoked only our messages; foreign-message deletion needs separate authorization.
	if (own.IsEmpty() || sender != own) && (ownLID.IsEmpty() || sender != ownLID) {
		return errors.New("wa adapter: revoke: target sender is not this bot")
	}
	revoke := w.client.BuildRevoke(chat.ToNonAD(), types.EmptyJID, types.MessageID(msgID))
	if _, err := w.sender.SendProto(ctx, chat, revoke, nil); err != nil {
		return fmt.Errorf("wa adapter: revoke: %w", err)
	}
	return nil
}

// revokeSender validates provenance without converting unknown input to own-self.
func revokeSender(raw string) (types.JID, error) {
	jid, err := types.ParseJID(raw)
	if err != nil || strings.Count(raw, "@") != 1 || jid.User == "" || strings.TrimSpace(raw) != raw {
		return types.EmptyJID, errors.New("wa adapter: revoke: invalid sender")
	}
	switch jid.Server {
	case types.DefaultUserServer, types.HiddenUserServer:
		return jid, nil
	default:
		return types.EmptyJID, errors.New("wa adapter: revoke: unsupported sender namespace")
	}
}

func (w *waAdapter) SendChatState(ctx context.Context, chatJID string, composing bool) error {
	if err := w.sender.SendChatState(ctx, parseJID(chatJID), composing); err != nil {
		return fmt.Errorf("wa adapter: chatstate: %w", err)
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
	leaf := selectDownloadable(raw)
	if leaf == nil {
		return nil, "", fmt.Errorf("wa adapter: download media: %w", whatsmeow.ErrNothingDownloadableFound)
	}
	data, err := w.download(ctx, leaf)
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

// selectDownloadable picks the typed leaf to download. It unwraps wrapper
// frames and follows the same precedence the deprecated DownloadAny used
// (image, video, audio, document, sticker), returning nil for anything else
// (PTV included — DownloadAny never handled it).
func selectDownloadable(msg *waE2E.Message) whatsmeow.DownloadableMessage {
	inner, _ := ingest.UnwrapMessage(msg)
	if inner == nil {
		return nil
	}
	switch {
	case inner.GetImageMessage() != nil:
		return inner.GetImageMessage()
	case inner.GetVideoMessage() != nil:
		return inner.GetVideoMessage()
	case inner.GetAudioMessage() != nil:
		return inner.GetAudioMessage()
	case inner.GetDocumentMessage() != nil:
		return inner.GetDocumentMessage()
	case inner.GetStickerMessage() != nil:
		return inner.GetStickerMessage()
	default:
		return nil
	}
}

// ── Group archive hygiene (v1 connection/chatArchive.js) ──────────────────

// forgetOnBotLeave is the events.GroupInfo hook: when THIS bot appears in
// evt.Leave (kicked or left), the group's archive record is dropped
// (v1 forgetChat on stubTypeMsg leave/kick).
func (w *waAdapter) forgetOnBotLeave(ctx context.Context, evt *events.GroupInfo) {
	if evt == nil || len(evt.Leave) == 0 {
		return
	}
	me := parseJID(w.botJID).ToNonAD()
	for _, jid := range evt.Leave {
		if jid.ToNonAD() != me {
			continue
		}
		// Best-effort (v1): a store failure never breaks the event path.
		if err := groups.ForgetChat(ctx, w.db, evt.JID.String()); err != nil {
			w.logger.Warn("group_archive_forget_failed", "jid", evt.JID.String(), "err", err.Error())
		}
		return
	}
}

// pruneInspector adapts the whatsmeow client onto groups.GroupExistenceInspector.
// Symbol note: whatsmeow has no queryAllGroups/queryGroupMetadata symbols —
// GetJoinedGroups is group.queryAllGroups and GetGroupInfo is
// group.queryGroupMetadata.
type pruneInspector struct {
	client *whatsmeow.Client
}

func (p pruneInspector) QueryAllGroups(ctx context.Context) ([]string, error) {
	infos, err := p.client.GetJoinedGroups(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(infos))
	for _, g := range infos {
		out = append(out, g.JID.String())
	}
	return out, nil
}

// GroupStillExists positively proves membership via GetGroupInfo
// (group.queryGroupMetadata). Definitive absence (404 → ErrGroupNotFound)
// reports (false, nil); anything else — raw 400/403, transport trouble —
// reports an error so the pruner KEEPS the record instead of guessing
// (v1 groupStillExists: absence must never be inferred from an error shape
// that a non-admin member of a live group also gets).
func (p pruneInspector) GroupStillExists(ctx context.Context, groupJID string) (bool, error) {
	jid, err := types.ParseJID(groupJID)
	if err != nil {
		return false, fmt.Errorf("prune inspector: parse group jid: %w", err)
	}
	if _, err := p.client.GetGroupInfo(ctx, jid); err != nil {
		if errors.Is(err, whatsmeow.ErrGroupNotFound) {
			return false, nil
		}
		return false, fmt.Errorf("prune inspector: group info %s: %w", groupJID, err)
	}
	return true, nil
}

// ── Ephemeral send hook ────────────────────────────────────────────────────

// ephemeralTransport adapts the whatsmeow client onto ephemeral.Transport
// (v1 client.group.* / client.profile.* shape the policy package drives).
// Symbol note: whatsmeow has no SetGroupEphemeralOn/Off or
// SetDefaultDisappearingMode — SetDisappearingTimer IS both group paths
// (non-zero → <ephemeral expiration>, 0 → the boolean <not_ephemeral> IQ),
// and SetDefaultDisappearingTimer is the account default.
type ephemeralTransport struct {
	client  *whatsmeow.Client
	selfJID string
}

func (t ephemeralTransport) SetGroupEphemeralOn(ctx context.Context, groupJID string, durationSec uint32) error {
	return t.setGroupTimer(ctx, groupJID, time.Duration(durationSec)*time.Second)
}

func (t ephemeralTransport) SetGroupEphemeralOff(ctx context.Context, groupJID string) error {
	return t.setGroupTimer(ctx, groupJID, 0)
}

func (t ephemeralTransport) setGroupTimer(ctx context.Context, groupJID string, d time.Duration) error {
	jid, err := types.ParseJID(groupJID)
	if err != nil {
		return fmt.Errorf("ephemeral transport: parse group jid: %w", err)
	}
	if err := t.client.SetDisappearingTimer(ctx, jid, d, time.Now()); err != nil {
		return fmt.Errorf("ephemeral transport: set group timer: %w", err)
	}
	return nil
}

func (t ephemeralTransport) SetDefaultDisappearingMode(ctx context.Context, durationSec uint32) error {
	if err := t.client.SetDefaultDisappearingTimer(ctx, time.Duration(durationSec)*time.Second); err != nil {
		return fmt.Errorf("ephemeral transport: set default timer: %w", err)
	}
	return nil
}

func (t ephemeralTransport) QueryGroupMetadata(ctx context.Context, groupJID string) (ephemeral.GroupMeta, error) {
	jid, err := types.ParseJID(groupJID)
	if err != nil {
		return ephemeral.GroupMeta{}, fmt.Errorf("ephemeral transport: parse group jid: %w", err)
	}
	info, err := t.client.GetGroupInfo(ctx, jid)
	if err != nil {
		return ephemeral.GroupMeta{}, fmt.Errorf("ephemeral transport: group info: %w", err)
	}
	isAdmin := false
	me := parseJID(t.selfJID).ToNonAD().String()
	for _, p := range info.Participants {
		for _, id := range []types.JID{p.JID, p.LID, p.PhoneNumber} {
			if !id.IsEmpty() && id.ToNonAD().String() == me {
				isAdmin = p.IsAdmin || p.IsSuperAdmin
				break
			}
		}
	}
	return ephemeral.GroupMeta{JID: groupJID, Ephemeral: info.DisappearingTimer, IsBotAdmin: isAdmin}, nil
}

// buildEphemeralToggle returns the Deps.EphemeralToggle closure: account
// default via ToggleScope, groups via SweepGroups (quirks d/e: parallel,
// jittered, metadata-probed, aborts after 5 consecutive failures — v1
// applyEphemeralToChats).
func buildEphemeralToggle(svc *wapkg.Service, botJID string) ephemeral.ToggleFunc {
	tr := ephemeralTransport{client: svc.Client(), selfJID: botJID}
	return func(ctx context.Context, states ephemeral.ScopeStates, scope ephemeral.Scope, enabled bool) error {
		if err := ephemeral.ToggleScope(ctx, tr, states, scope, enabled, nil); err != nil {
			return err
		}
		if scope == ephemeral.ScopePrivate {
			return nil // no group traffic for a private-only sweep (v1 parity)
		}
		groups, err := svc.Client().GetJoinedGroups(ctx)
		if err != nil {
			return fmt.Errorf("ephemeral: list joined groups: %w", err)
		}
		jids := make([]string, 0, len(groups))
		for _, g := range groups {
			jids = append(jids, g.JID.String())
		}
		target := uint32(0)
		if enabled {
			target = ephemeral.OnSeconds
		}
		result := ephemeral.SweepGroups(ctx, tr, jids, target, ephemeral.SweepOptions{})
		if result.Aborted {
			return fmt.Errorf("ephemeral: group sweep aborted after %d consecutive failures", ephemeral.AbortAfterFails)
		}
		return nil
	}
}

// ── commands.InteractiveSender ─────────────────────────────────────────────

// SendInteractive sends a pre-built interactive proto (list menu) with the
// biz/bot nodes the payload needs (v1 carousel.js resolveInteractiveNodes).
func (w *waAdapter) SendInteractive(ctx context.Context, chatJID string, msg *waE2E.Message) error {
	extra := interactive.SendRequestExtraOf(parseJID(chatJID), msg)
	if _, err := w.sender.SendProto(ctx, parseJID(chatJID), msg, &extra); err != nil {
		return fmt.Errorf("wa adapter: send interactive: %w", err)
	}
	return nil
}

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
		// ApplySendPolicy is the per-JID send guard v1 ran on every outbound
		// path; it resolves the expiration to stamp (0 = off).
		if expiration := ephemeral.ApplySendPolicy(states, to.String(), ephemeral.IsGroupJID(to.String())); expiration > 0 {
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
