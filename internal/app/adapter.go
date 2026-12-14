// adapter.go — the live WhatsApp adapter surfaces backing the command
// layer's mockable interfaces: media messenger, group transport, media
// download, ephemeral send hook. One file so the app package stays the only
// place that knows both sides.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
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
	db        *store.DB
	botJID    string
	logger    *slog.Logger
	packCache *pack.Store
	// download, setAnnounce, updateParticipants, sendMedia, sendProto and
	// sendAlbum are the client seams; tests inject them to exercise
	// selection/polarity/error handling and to capture the outbound shape
	// without a live socket. Production binds the real client/sender methods.
	download func(context.Context, whatsmeow.DownloadableMessage) ([]byte, error)
	// downloadToFile is the streaming download seam: the live client writes into
	// the capped temp file instead of buffering the whole body in RAM.
	downloadToFile func(context.Context, whatsmeow.DownloadableMessage, whatsmeow.File) error
	// prepareDocumentReader uploads one document from a reader without sending
	// it; production binds wa.Sender.PrepareDocumentReader.
	prepareDocumentReader func(context.Context, wapkg.MediaSpec, io.Reader, int64) (*waE2E.Message, error)
	// normalizeMedia is the shared oversize policy seam (wa.NormalizeOversizeMedia):
	// inline until the inline cap, then a document, sticker inline-only.
	normalizeMedia     func(wapkg.MediaSpec) (wapkg.MediaSpec, error)
	setAnnounce        func(context.Context, types.JID, bool) error
	updateParticipants func(context.Context, types.JID, []types.JID, whatsmeow.ParticipantChange) ([]types.GroupParticipant, error)
	leaveGroup         func(context.Context, types.JID) error
	sendMedia          func(context.Context, types.JID, wapkg.MediaSpec) (wapkg.SendResult, error)
	sendProto          func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (wapkg.SendResult, error)
	sendAlbum          func(context.Context, types.JID, []wapkg.AlbumSource) (wapkg.AlbumResult, error)
	sendPack           func(context.Context, types.JID, *pack.Bundle) (wapkg.SendResult, error)
	// purgeAntidelete, when set by the runtime, drops a group's in-memory
	// antidelete history on a confirmed bot-leave (the runtime owns the cache).
	purgeAntidelete func(chat string)
	// groupList caches the last joined-group batch: the server query is
	// rate-limited (429) and every .bc tap would otherwise repeat it.
	groupListMu   sync.Mutex
	groupListAt   time.Time
	groupListData []commands.GroupSummary
	// groupListErr caches a 429 for one TTL so repeated taps share the
	// refusal instead of re-hitting the rate-limited IQ. Other errors are
	// never cached.
	groupListErr   error
	groupListErrAt time.Time
	// groupListInflight coalesces concurrent callers onto one active fetch.
	// Waiters select on its done channel or their own context.
	groupListInflight *groupListCall
	// joinedGroups is the client seam; nil falls back to client.GetJoinedGroups.
	joinedGroups func(context.Context) ([]*types.GroupInfo, error)
}

func newWAAdapter(svc *wapkg.Service, db *store.DB, botJID string, logger *slog.Logger) *waAdapter {
	c := svc.Client()
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	sender := svc.Sender()
	return &waAdapter{sender: sender, client: c, db: db, botJID: botJID, logger: logger, download: func(ctx context.Context, m whatsmeow.DownloadableMessage) ([]byte, error) { return c.Download(ctx, m) }, downloadToFile: c.DownloadToFile, prepareDocumentReader: sender.PrepareDocumentReader, setAnnounce: c.SetGroupAnnounce,
		updateParticipants: c.UpdateGroupParticipants, leaveGroup: c.LeaveGroup, sendMedia: sender.SendMedia, sendProto: sender.SendProto}
}

func (w *waAdapter) sendProtoEffect(ctx context.Context, to types.JID, msg *waE2E.Message, extra *whatsmeow.SendRequestExtra) (wapkg.SendResult, error) {
	if ai.IsInternalStage(ctx) {
		// Internal stage: capture a permitted text/url instead of delivering.
		// Anything else (interactive, pager, control proto) is suppressed with a
		// zero result; the bridge fails the turn when nothing was produced.
		if err := ctx.Err(); err != nil {
			return wapkg.SendResult{}, err
		}
		if !artifactSendAllowed(ctx, to) {
			return wapkg.SendResult{}, errors.New("wa adapter: internal stage: not the admitted turn's chat")
		}
		issued, err := stageTurnText(ctx, msg)
		if err != nil {
			return wapkg.SendResult{}, err
		}
		if issued {
			// The preparation completed: nested dispatch requires an effect even
			// though no stanza left the process. Ancillary text records nothing.
			dispatch.RecordEffect(ctx)
		}
		return wapkg.SendResult{}, nil
	}
	result, err := w.sendProto(ctx, to, msg, extra)
	markSendBoundary(ctx, err)
	if err == nil {
		if kind, ok := botActionSendKind(msg); ok {
			w.recordBotActions(ctx, to, []string{string(result.ID)}, kind)
		}
		// Capture ACTUAL delivered text (transcript/answer) for same-turn reuse
		// when a text-producing stage already delivered it. Progress preambles are
		// never captured, so transient status text cannot become a reusable input.
		if artifactSendAllowed(ctx, to) {
			captureTurnText(ctx, msg)
			ai.CommitArtifactBatch(ctx, time.Now())
		}
	}
	return result, err
}

func (w *waAdapter) sendMediaEffect(ctx context.Context, to types.JID, spec wapkg.MediaSpec) (wapkg.SendResult, error) {
	if ai.IsInternalStage(ctx) {
		return w.stageMediaEffect(ctx, to, spec)
	}
	result, err := w.sendMedia(ctx, to, spec)
	markSendBoundary(ctx, err)
	if err == nil {
		w.recordBotActions(ctx, to, []string{string(result.ID)}, botActionMediaKind(spec))
		// Capture the ACTUAL acknowledged bytes for same-turn composition. Only a
		// real, non-progress delivery of an admitted turn is retained. A
		// source-page URL is never a substitute for these bytes.
		if artifactSendAllowed(ctx, to) {
			captureTurnMedia(ctx, spec)
		}
	}
	return result, err
}

// markSendBoundary records the dispatcher outcome of ONE send attempt. An
// acknowledged send is an effect; a possibly-delivered but unacked send
// (wa.IsSendAmbiguous: timeout, disconnect, send-frame failure) is no-retry so
// the deduper cannot replay it. A provably pre-send failure or a proven server
// rejection stays retryable. A progress preamble is never replay evidence, so
// its ambiguous delivery does not block the real attempt.
func markSendBoundary(ctx context.Context, err error) {
	if err == nil {
		dispatch.RecordEffect(ctx)
	} else if wapkg.IsSendAmbiguous(err) && !dispatch.IsProgress(ctx) {
		dispatch.MarkNoRetry(ctx)
	}
}

// ── dispatch.ReplyMessenger ────────────────────────────────────────────────

// quoteFor resolves the outbound quote for one call from the dispatch envelope
// installed on ctx (see resolveQuote for the pairing rules). No global cache.
func (w *waAdapter) quoteFor(ctx context.Context, chatJID, quotedID, quotedSender string) *wapkg.ReplyKey {
	env, _ := dispatch.ReplyEnvelope(ctx)
	return resolveQuote(env, chatJID, quotedID, quotedSender)
}

// resolveQuote resolves the outbound quote for one call. It pairs an explicit
// quoted target (quotedID) ONLY with the original quoted leaf and its own
// participant. When the caller passes the invoking command's own id (the common
// bare-caller pattern), the pair (id, sender) is taken from the same inbound
// envelope, never mismatched across envelopes.
//
// Trust boundary: the id must belong to the resolved envelope. A caller-supplied
// quotedID that is neither the envelope's MessageID nor its Quoted.StanzaID is
// ignored for leaf pairing (the id alone is still quoted, matching v1's
// key-only behaviour), so a wrong-chat, stale or bare-caller id can never drag
// another message's leaf in. The input proto is never mutated: replyContextInfo
// strips the quoted leaf's inherited context on a copy before it rides the
// outbound ContextInfo.
func resolveQuote(env ingest.Envelope, chatJID, quotedID, quotedSender string) *wapkg.ReplyKey {
	if quotedID == "" {
		return nil
	}
	key := &wapkg.ReplyKey{RemoteJID: chatJID, ID: quotedID, Participant: quotedSender}
	if target, ok := matchEnvelopeTarget(env, chatJID, quotedID); ok {
		if target.sender != "" {
			key.Participant = target.sender
		}
		key.FromMe = target.fromMe
		key.Quoted = target.leaf
	}
	return key
}

// envelopeTarget is the identity of the message one id names within an envelope.
type envelopeTarget struct {
	sender string // original sender JID ( "" for own)
	fromMe bool
	leaf   *waE2E.Message
}

// matchEnvelopeTarget pairs quotedID with the envelope's own command message or
// its quoted target, but ONLY when the chat matches — an id from another chat or
// an unknown id yields ok=false so no wrong-message identity leaks. The command
// leaf is the invoker's own message; the quoted target keeps its own sender.
// In a group the participant is the sender's original wire address (the LID in a
// LID-addressed group), not the canonical phone JID, so the quote keeps the
// original namespace. Echoing the phone form is the suspected but
// device-unverified cause of the iOS quote misattribution. DMs keep SenderJID,
// which is already the chat-addressed form.
func matchEnvelopeTarget(env ingest.Envelope, chatJID, quotedID string) (envelopeTarget, bool) {
	if env.ChatJID != chatJID {
		return envelopeTarget{}, false
	}
	switch {
	case env.MessageID != "" && quotedID == env.MessageID:
		sender := env.SenderJID
		if env.IsGroup && env.SenderAddress != "" {
			sender = env.SenderAddress
		}
		return envelopeTarget{sender: sender, fromMe: env.IsFromMe, leaf: env.Raw}, true
	case env.Quoted != nil && env.Quoted.StanzaID != "" && quotedID == env.Quoted.StanzaID:
		return envelopeTarget{sender: env.Quoted.Participant, fromMe: false, leaf: env.Quoted.RawQuoted}, true
	default:
		return envelopeTarget{}, false
	}
}

func (w *waAdapter) ReplyText(ctx context.Context, chatJID, quotedID, quotedSender, text string) error {
	chat := parseJID(chatJID)
	if quote := w.quoteFor(ctx, chatJID, quotedID, quotedSender); quote != nil {
		_, err := w.sendProtoEffect(ctx, chat, wapkg.ReplyProto(text, *quote), nil)
		return err
	}
	_, err := w.sendProtoEffect(ctx, chat, &waE2E.Message{Conversation: proto.String(text)}, nil)
	return err
}

// React sets or clears (empty emoji) a reaction on targetMsgID. The reaction
// key mirrors the target's real identity — its fromMe and, for a foreign group
// message, its original sender — resolved from the dispatch envelope. An
// unresolvable target falls back to the id-only key (v1 cht.react by id).
func (w *waAdapter) React(ctx context.Context, chatJID, targetMsgID, emoji string) error {
	// Lifecycle reactions (ack/failure) are delivery chrome: an internal stage
	// produces artifacts only and must not touch the chat.
	if ai.IsInternalStage(ctx) {
		return nil
	}
	key := wapkg.ReplyKey{RemoteJID: chatJID, ID: targetMsgID}
	if env, ok := dispatch.ReplyEnvelope(ctx); ok {
		if target, matched := matchEnvelopeTarget(env, chatJID, targetMsgID); matched {
			key.FromMe = target.fromMe
			// Participant identifies the author of a FOREIGN group message; it is
			// never set for our own (fromMe) message.
			if !target.fromMe {
				key.Participant = target.sender
			}
		}
	}
	_, err := w.sendProto(ctx, parseJID(chatJID), wapkg.ReactionProto(emoji, key), nil)
	return err
}

// RevokeMessage unsends msgID in chatJID. It builds the revoke stanza with
// client.BuildRevoke — which sets key.FromMe from the real own-ID/LID — and
// ships it through SendProto so the hook policy (ephemeral stamp) applies.
//
// senderJID is the original sender: empty means "our own message". A foreign
// sender is accepted only when it is verifiably another account; an ambiguous
// or malformed sender errors instead of risking a revoke of our own message
// (BuildMessageKey compares only the user part, so a colliding user is unsafe).
func (w *waAdapter) RevokeMessage(ctx context.Context, chatJID, senderJID, msgID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.client == nil {
		return errors.New("wa adapter: revoke: no whatsmeow client")
	}
	chat, err := types.ParseJID(chatJID)
	if err != nil || strings.Count(chatJID, "@") != 1 || chat.User == "" || chat.IsEmpty() {
		return fmt.Errorf("wa adapter: revoke: invalid chat jid %q", chatJID)
	}
	switch chat.Server {
	case types.DefaultUserServer, types.HiddenUserServer, types.GroupServer:
	default:
		return fmt.Errorf("wa adapter: revoke: unsupported chat server %q", chat.Server)
	}
	if strings.TrimSpace(msgID) == "" {
		return errors.New("wa adapter: revoke: empty message id")
	}
	sender := types.EmptyJID
	if senderJID != "" {
		s, perr := types.ParseJID(senderJID)
		if perr != nil || strings.Count(senderJID, "@") != 1 || s.IsEmpty() || s.User == "" || strings.TrimSpace(senderJID) != senderJID {
			return fmt.Errorf("wa adapter: revoke: invalid sender jid %q", senderJID)
		}
		if sender, err = w.classifyRevokeSender(s); err != nil {
			return err
		}
	}
	msg := w.client.BuildRevoke(chat, sender, types.MessageID(msgID))
	if _, err := w.sendProtoEffect(ctx, chat, msg, nil); err != nil {
		return fmt.Errorf("wa adapter: revoke: %w", err)
	}
	return nil
}

// classifyRevokeSender maps a sender to the BuildRevoke sender argument: empty
// for our own account (FromMe=true), the typed foreign JID otherwise. A foreign
// sender whose user part equals our own phone/LID user is refused, because
// BuildMessageKey would misread it as ours and revoke the wrong message.
func (w *waAdapter) classifyRevokeSender(s types.JID) (types.JID, error) {
	sNonAD := s.ToNonAD()
	switch sNonAD.Server {
	case types.DefaultUserServer, types.HiddenUserServer:
	default:
		return types.EmptyJID, fmt.Errorf("wa adapter: revoke: unsupported sender server %q", sNonAD.Server)
	}
	own, ownLID := w.ownJIDs()
	if o := own.ToNonAD(); !o.IsEmpty() && sNonAD == o {
		return types.EmptyJID, nil
	}
	if l := ownLID.ToNonAD(); !l.IsEmpty() && sNonAD == l {
		return types.EmptyJID, nil
	}
	if (!own.IsEmpty() && s.User == own.User) || (!ownLID.IsEmpty() && s.User == ownLID.User) {
		return types.EmptyJID, fmt.Errorf("wa adapter: revoke: sender %q is not verifiably another account", s.String())
	}
	return sNonAD, nil
}

// ownJIDs returns the bot's own phone + LID identities as reported by the live
// client (empty when unpaired/headless).
func (w *waAdapter) ownJIDs() (types.JID, types.JID) {
	if w.client == nil || w.client.Store == nil {
		return types.EmptyJID, types.EmptyJID
	}
	return w.client.Store.GetJID(), w.client.Store.GetLID()
}

// LocalDisplayName resolves one participant's display name from local device
// state only: the whatsmeow contact push name for the exact JID, then the
// PN/LID form the device store itself paired, then that form's stored profile.
// It reads the whole contact table once (GetAllContacts) instead of one exact
// row, so a name stored under a device-suffixed or legacy @c.us key, or behind
// a stale negative per-JID cache, is still found; only PushName is ever read.
// It never issues a network call, never reads FirstName/FullName/BusinessName/
// RedactedPhone (operator-private labels), and never derives one namespace
// from the other's digits; "" = unknown (a name this device has never observed
// stays blank, never a network lookup).
func (w *waAdapter) LocalDisplayName(ctx context.Context, raw string) string {
	if w == nil || w.client == nil || w.client.Store == nil {
		return ""
	}
	jid, ok := localNameJID(raw)
	if !ok {
		return ""
	}
	// An uninitialized/unpaired device has no LID map; never call through nil.
	alt := types.EmptyJID
	if w.client.Store.LIDs != nil {
		if paired, err := w.client.Store.GetAltJID(ctx, jid); err == nil && !paired.IsEmpty() {
			alt, _ = localNameJID(paired.String())
		}
	}
	name, altName := w.contactPushNames(ctx, jid, alt)
	if name != "" {
		return name
	}
	if altName != "" {
		return altName
	}
	if !alt.IsEmpty() && w.db != nil {
		if p, err := w.db.GetProfile(ctx, alt.String()); err == nil && p != nil {
			return strings.TrimSpace(p.PushName)
		}
	}
	return ""
}

// localNameJID parses a personal JID into the key the contact table uses:
// device suffix stripped and the legacy @c.us phone alias folded into
// @s.whatsapp.net. LID and phone remain separate namespaces.
func localNameJID(raw string) (types.JID, bool) {
	jid, err := types.ParseJID(strings.TrimSpace(raw))
	if err != nil || jid.User == "" {
		return types.EmptyJID, false
	}
	jid = jid.ToNonAD()
	switch jid.Server {
	case types.DefaultUserServer, types.HiddenUserServer:
	case types.LegacyUserServer:
		jid.Server = types.DefaultUserServer
	default:
		return types.EmptyJID, false
	}
	return jid, true
}

// contactPushNames scans the current contact table once for the requested JID
// and its store-paired alternative, returning their push names (requested
// preferred). The scan is one bounded read over the table this device already
// holds; nothing is cached here. Placeholder values are unknown.
func (w *waAdapter) contactPushNames(ctx context.Context, jid, alt types.JID) (string, string) {
	if w.client.Store.Contacts == nil {
		return "", ""
	}
	all, err := w.client.Store.Contacts.GetAllContacts(ctx)
	if err != nil {
		return "", ""
	}
	var exactName, exactAlt, looseName, looseAlt string
	for key, info := range all {
		push := cleanPushName(info.PushName)
		if push == "" {
			continue
		}
		canon := key.ToNonAD()
		if canon.Server == types.LegacyUserServer {
			canon.Server = types.DefaultUserServer
		}
		// A canonical row (the live push name) beats a historical
		// device-suffixed or @c.us row for the same person.
		switch {
		case key == jid:
			exactName = push
		case !alt.IsEmpty() && key == alt:
			exactAlt = push
		case canon == jid && looseName == "":
			looseName = push
		case !alt.IsEmpty() && canon == alt && looseAlt == "":
			looseAlt = push
		}
	}
	if exactName == "" {
		exactName = looseName
	}
	if exactAlt == "" {
		exactAlt = looseAlt
	}
	return exactName, exactAlt
}

// cleanPushName trims a stored push name and rejects empty placeholders.
func cleanPushName(push string) string {
	name := strings.TrimSpace(push)
	if name == "" || name == "-" || name == "username" || strings.ContainsRune(name, '@') {
		return ""
	}
	return name
}

// Send delivers a waE2E.Message proto to chatJID via SendProto with the
// required interactive nodes (v1 sendContent for ContactsArrayMessage etc.).
func (w *waAdapter) Send(ctx context.Context, chatJID string, msg *waE2E.Message) error {
	extra := interactive.SendRequestExtraOf(parseJID(chatJID), msg)
	if _, err := w.sendProtoEffect(ctx, parseJID(chatJID), msg, &extra); err != nil {
		return fmt.Errorf("wa adapter: send: %w", err)
	}
	return nil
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
	_, err := w.sendMediaEffect(ctx, parseJID(chatJID), wapkg.MediaSpec{
		Kind: wapkg.MediaKindSticker, Data: webp, MimeType: "image/webp",
		Quote: w.quoteFor(ctx, chatJID, quotedID, ""),
	})
	// A staged sticker was never delivered, so it must not enter the chat's pack.
	if err == nil && quotedID != "" && !ai.IsInternalStage(ctx) {
		if captureErr := CaptureSticker(ctx, w.packCache, chatJID, webp); captureErr != nil {
			w.logger.Warn("sticker_capture_failed", "err", captureErr)
		}
	}
	return err
}

func (w *waAdapter) SendSoundSticker(ctx context.Context, chatJID, quotedID string, webp, opus []byte, durationMS uint32, waveform []byte) error {
	_, err := w.sendMediaEffect(ctx, parseJID(chatJID), wapkg.MediaSpec{
		Kind: wapkg.MediaKindSticker, Data: webp, MimeType: "image/webp",
		Quote: w.quoteFor(ctx, chatJID, quotedID, ""),
		Sound: &wapkg.SoundStickerAudio{Data: opus, DurationMS: durationMS, Waveform: waveform},
	})
	if err == nil && quotedID != "" && !ai.IsInternalStage(ctx) {
		if captureErr := CaptureSoundSticker(ctx, w.packCache, chatJID, webp, opus, durationMS, waveform); captureErr != nil {
			w.logger.Warn("sound_sticker_capture_failed", "err", captureErr)
		}
	}
	return err
}

// SendMenuMedia sends the active menu media. Its 32 MiB bound is menu-only and
// never becomes an inline or document ceiling: the generic sends use the shared
// media policy instead.
func (w *waAdapter) SendMenuMedia(ctx context.Context, chatJID, caption, kind string, data []byte) error {
	if len(data) == 0 {
		return errors.New("wa adapter: send menu media: empty payload")
	}
	if int64(len(data)) > menuMediaCap {
		return media.TooLarge(uint64(len(data)), menuMediaCap)
	}
	spec := wapkg.MediaSpec{Data: data, Caption: caption, Quote: w.quoteFor(ctx, chatJID, "", "")}
	if kind == "video" {
		if !isMP4(data) {
			return errors.New("wa adapter: send menu media: payload is not an MP4 container")
		}
		spec.Kind = wapkg.MediaKindVideo
		spec.MimeType = "video/mp4"
	} else {
		spec.Kind = wapkg.MediaKindImage
		spec.MimeType = imageMime(data)
	}
	_, err := w.sendMediaEffect(ctx, parseJID(chatJID), spec)
	return err
}

// SendImage sends one image message. The shared oversize policy decides inline
// vs document from the sniffed payload before any upload (see sendMediaSpec).
func (w *waAdapter) SendImage(ctx context.Context, chatJID, quotedID, caption string, img []byte) error {
	return w.sendMediaSpec(ctx, chatJID, wapkg.MediaSpec{
		Kind: wapkg.MediaKindImage, Data: img, Caption: caption,
		MimeType: imageMime(img),
		Quote:    w.quoteFor(ctx, chatJID, quotedID, ""),
	})
}

// PrepareMediaLeaf uploads and prepares ONE image or video leaf WITHOUT
// sending it, so an interactive picker header can embed the same media instead
// of a second message (v1 others.js menu header). The leaf is built by the
// shared wa.Sender.PrepareMedia path, so URL/keys/SHA come from a real upload.
// An internal stage skips the upload: the bytes are staged and the returned leaf
// is local construction only (no URL/key).
func (w *waAdapter) PrepareMediaLeaf(ctx context.Context, kind string, data []byte) (*waE2E.Message, error) {
	if len(data) == 0 {
		return nil, errors.New("wa adapter: prepare media: empty payload")
	}
	if int64(len(data)) > menuMediaCap {
		return nil, media.TooLarge(uint64(len(data)), menuMediaCap)
	}
	spec := wapkg.MediaSpec{Data: data}
	switch kind {
	case "video":
		if !isMP4(data) {
			return nil, errors.New("wa adapter: prepare media: payload is not an MP4 container")
		}
		spec.Kind = wapkg.MediaKindVideo
		spec.MimeType = "video/mp4"
	default:
		spec.Kind = wapkg.MediaKindImage
		spec.MimeType = imageMime(data)
	}
	if ai.IsInternalStage(ctx) {
		// Internal stage: no upload. The bytes are captured and the returned leaf
		// is local construction only — it carries no URL, key or provenance.
		chat, ok := artifactStageChat(ctx)
		if !ok {
			return nil, errors.New("wa adapter: prepare media: not the admitted turn's chat")
		}
		if _, err := w.stageMediaEffect(ctx, parseJID(chat), spec); err != nil {
			return nil, err
		}
		return stageMediaLeaf(spec), nil
	}
	if w.sender == nil {
		return nil, errors.New("wa adapter: prepare media: sender unavailable")
	}
	leaf, err := w.sender.PrepareMedia(ctx, spec)
	if err == nil {
		if kind, ok := artifactKindForMedia(spec.Kind); ok {
			ai.StageArtifactMedia(ctx, kind, data, spec.MimeType)
		}
	}
	return leaf, err
}

// stageMediaLeaf builds the local image/video leaf a caller may use to construct
// a containing message. It deliberately omits URL/mediaKey so nothing looks like
// an uploaded, deliverable leaf.
func stageMediaLeaf(spec wapkg.MediaSpec) *waE2E.Message {
	if spec.Kind == wapkg.MediaKindVideo {
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Mimetype: proto.String(spec.MimeType)}}
	}
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String(spec.MimeType)}}
}

func (w *waAdapter) SendVideo(ctx context.Context, chatJID, quotedID, caption string, video []byte) error {
	return w.sendMediaSpec(ctx, chatJID, wapkg.MediaSpec{
		Kind: wapkg.MediaKindVideo, Data: video, Caption: caption,
		MimeType: videoMime(video),
		Quote:    w.quoteFor(ctx, chatJID, quotedID, ""),
	})
}

func (w *waAdapter) SendAudio(ctx context.Context, chatJID, quotedID string, audio []byte, ptt bool) error {
	spec := wapkg.MediaSpec{Kind: wapkg.MediaKindAudio, Data: audio, PTT: ptt, Quote: w.quoteFor(ctx, chatJID, quotedID, "")}
	if ptt {
		// A voice note is OGG/Opus only; labelling anything else as a PTT would
		// make WhatsApp show a broken clip (v1 audioMessage mime gating). An
		// oversized voice note still fails that check in the shared policy. The
		// waveform is only built for a payload that can stay a voice note: the
		// document fallback carries no waveform, so decoding an over-cap clip
		// would be wasted work on the largest inputs.
		spec.MimeType = "audio/ogg; codecs=opus"
		if int64(len(audio)) <= int64(media.MaxInlineBytes) {
			spec.Waveform = wapkg.WaveformFromOpus(ctx, audio)
		}
	}
	return w.sendMediaSpec(ctx, chatJID, spec)
}

// SendAudioMime sends ordinary (non-PTT) audio carrying an explicit MIME type
// (v1 mp3/m4a sends label the container; MediaMessenger.SendAudio leaves it
// empty). The MIME is honoured as declared — ordinary audio here is not a voice
// note, so no OGG/Opus coercion applies. An oversized payload keeps that MIME
// and rides the shared document fallback.
func (w *waAdapter) SendAudioMime(ctx context.Context, chatJID, quotedID, mimeType string, audio []byte) error {
	if len(audio) == 0 {
		return errors.New("wa adapter: send audio: empty payload")
	}
	return w.sendMediaSpec(ctx, chatJID, wapkg.MediaSpec{
		Kind: wapkg.MediaKindAudio, Data: audio, MimeType: mimeType,
		Quote: w.quoteFor(ctx, chatJID, quotedID, ""),
	})
}

// SendVideoGif sends an MP4 as a WhatsApp GIF-playback clip (v1
// `{ video: { url }, gifPlayback: true }`, the `.togif` intent). The payload
// must be a real MP4: the gifPlayback flag on a non-video container renders
// nothing. Above the inline cap the shared policy delivers it as a plain MP4
// document (a document cannot carry the gifPlayback flag), decided before the
// upload.
func (w *waAdapter) SendVideoGif(ctx context.Context, chatJID, quotedID string, video []byte) error {
	if len(video) == 0 {
		return errors.New("wa adapter: send gif: empty payload")
	}
	if !isMP4(video) {
		return errors.New("wa adapter: send gif: payload is not an MP4 container")
	}
	return w.sendMediaSpec(ctx, chatJID, wapkg.MediaSpec{
		Kind: wapkg.MediaKindVideo, Data: video, MimeType: "video/mp4", GifPlayback: true,
		Quote: w.quoteFor(ctx, chatJID, quotedID, ""),
	})
}

// SendRichHTML sends one pre-built rich-HTML bubble proto (v1 GenAI HTML
// primitive). It rides the same SendProto funnel so hooks and the interactive
// AdditionalNodes still apply, exactly like SendInteractive's sibling path.
func (w *waAdapter) SendRichHTML(ctx context.Context, chatJID string, msg *waE2E.Message) error {
	if msg == nil {
		return errors.New("wa adapter: send rich html: nil message")
	}
	extra := interactive.SendRequestExtraOf(parseJID(chatJID), msg)
	if _, err := w.sendProtoEffect(ctx, parseJID(chatJID), msg, &extra); err != nil {
		return fmt.Errorf("wa adapter: send rich html: %w", err)
	}
	return nil
}

// SendDocument sends one file as a WhatsApp document (v1 sendContent dlAudioDoc
// path, e.g. `.ytmp3`), labelled with the caller's file name and MIME. It routes
// through the same Sender.SendMedia funnel as the sibling media wrappers so the
// upload and the SendProto hooks (ephemeral stamp) still apply, and re-checks
// the document byte cap before the upload allocates. This []byte path keeps the
// 200 MB one-payload RAM cap; a larger file goes through SendDocumentReader.
func (w *waAdapter) SendDocument(ctx context.Context, chatJID, quotedID, fileName, mime string, data []byte) error {
	if len(data) == 0 {
		return errors.New("wa adapter: send document: empty payload")
	}
	if int64(len(data)) > int64(media.MaxDownloadBytes) {
		return media.TooLarge(uint64(len(data)), int64(media.MaxDownloadBytes))
	}
	name := strings.TrimSpace(fileName)
	if name == "" {
		return errors.New("wa adapter: send document: empty file name")
	}
	_, err := w.sendMediaEffect(ctx, parseJID(chatJID), wapkg.MediaSpec{
		Kind:     wapkg.MediaKindDocument,
		Data:     data,
		MimeType: resolveDocumentMime(mime, data),
		FileName: name,
		Quote:    w.quoteFor(ctx, chatJID, quotedID, ""),
	})
	return err
}

// SendDocumentCaption is the document variant that carries a bounded metadata
// card in the proto caption (DocumentMessage supports Caption). It keeps the
// same validation as SendDocument.
func (w *waAdapter) SendDocumentCaption(ctx context.Context, chatJID, quotedID, fileName, mime, caption string, data []byte) error {
	if len(data) == 0 {
		return errors.New("wa adapter: send document: empty payload")
	}
	if int64(len(data)) > int64(media.MaxDownloadBytes) {
		return media.TooLarge(uint64(len(data)), int64(media.MaxDownloadBytes))
	}
	name := strings.TrimSpace(fileName)
	if name == "" {
		return errors.New("wa adapter: send document: empty file name")
	}
	_, err := w.sendMediaEffect(ctx, parseJID(chatJID), wapkg.MediaSpec{
		Kind:     wapkg.MediaKindDocument,
		Data:     data,
		MimeType: resolveDocumentMime(mime, data),
		FileName: name,
		Caption:  caption,
		Quote:    w.quoteFor(ctx, chatJID, quotedID, ""),
	})
	return err
}

// SendDocumentReader sends a document straight from a reader without buffering
// it: the downloader path stages the file and hands it over with its exact size,
// and wa.Sender.PrepareDocumentReader streams it through the upload. The size is
// validated against the document cap before any upload, and an internal AI stage
// is refused rather than uploading or replaying bytes it cannot capture.
func (w *waAdapter) SendDocumentReader(ctx context.Context, chatJID, quotedID, fileName, mime, caption string, src io.Reader, size int64) error {
	if ai.IsInternalStage(ctx) {
		return errors.New("wa adapter: send document stream: an internal stage cannot stream a document")
	}
	if src == nil {
		return errors.New("wa adapter: send document: empty payload")
	}
	if size <= 0 {
		return errors.New("wa adapter: send document: unknown payload size")
	}
	if size > int64(media.MaxDocumentBytes) {
		return media.TooLarge(uint64(size), int64(media.MaxDocumentBytes))
	}
	name := strings.TrimSpace(fileName)
	if name == "" {
		return errors.New("wa adapter: send document: empty file name")
	}
	if mime == "" {
		// A reader cannot be sniffed without consuming it; the caller's
		// declaration is the only label, so an absent one stays generic.
		mime = "application/octet-stream"
	}
	spec := wapkg.MediaSpec{
		Kind: wapkg.MediaKindDocument, MimeType: mime, FileName: name, Caption: caption,
		Quote: w.quoteFor(ctx, chatJID, quotedID, ""),
	}
	prepare := w.prepareDocumentReader
	if prepare == nil {
		if w.sender == nil {
			return errors.New("wa adapter: send document stream: sender unavailable")
		}
		prepare = w.sender.PrepareDocumentReader
	}
	msg, err := prepare(ctx, spec, src, size)
	if err != nil {
		return err
	}
	_, err = w.sendProtoEffect(ctx, parseJID(chatJID), msg, nil)
	return err
}

// sendMediaSpec routes one inline image/video/audio spec through the shared WA
// oversize policy (inline until the inline cap, then a document with the same
// bytes, caption and quote; sticker stays inline-only) and sends the result
// once. The policy owns the ceiling and returns the typed size cause; the
// decision happens before any upload, so an ambiguous send is never retried as
// another kind, and nothing is converted, re-encoded or captioned.
func (w *waAdapter) sendMediaSpec(ctx context.Context, chatJID string, spec wapkg.MediaSpec) error {
	normalize := w.normalizeMedia
	if normalize == nil {
		normalize = wapkg.NormalizeOversizeMedia
	}
	normalized, err := normalize(spec)
	if err != nil {
		return err
	}
	_, err = w.sendMediaEffect(ctx, parseJID(chatJID), normalized)
	return err
}

// SendAudioCaption emits one metadata text stanza before the audio. WA's
// AudioMessage has no caption field, so this is a separate acknowledged send;
// a send failure does not replay an already accepted audio message. An internal
// stage skips the caption: it is delivery chrome, not the produced audio.
func (w *waAdapter) SendAudioCaption(ctx context.Context, chatJID, quotedID, caption string, audio []byte, ptt bool) error {
	if strings.TrimSpace(caption) != "" && !ai.IsInternalStage(ctx) {
		captionCtx := dispatch.WithoutResultRefs(ctx)
		captionCtx = ai.WithArtifactCapture(captionCtx, nil)
		if err := w.ReplyText(captionCtx, chatJID, quotedID, "", caption); err != nil {
			return fmt.Errorf("wa adapter: audio caption: %w", err)
		}
	}
	return w.SendAudio(ctx, chatJID, quotedID, audio, ptt)
}

// isMP4 reports whether data starts with an ISO-BMFF (MP4) ftyp box, the
// container WhatsApp renders as a gif-playback clip. Go's sniffer does not
// identify MP4, so the box magic is checked directly.
func isMP4(data []byte) bool {
	return len(data) >= 12 && string(data[4:8]) == "ftyp"
}

// resolveDocumentMime labels an outbound document: a positive magic-byte match
// wins so a mislabeled payload is corrected, otherwise the caller's declared
// MIME is kept (`.ytmp3` labels its MP3 export "audio/mpeg"), and an unspecified
// MIME falls back to a generic sniff.
func resolveDocumentMime(declared string, data []byte) string {
	if m := magicMIME(data); m != "" {
		return m
	}
	if declared != "" {
		return declared
	}
	return http.DetectContentType(data)
}

func parseJID(s string) types.JID {
	jid, _ := types.ParseJID(s)
	return jid
}

// SendAlbum delegates one multi-item album to the shared sender. The sender's
// partial-result contract is returned verbatim - no sequential fallback here.
// Only an acknowledged parent/child is effect evidence; an attempted but
// unacked parent is no-retry evidence, never a fake completion.
func (w *waAdapter) SendAlbum(ctx context.Context, to types.JID, sources []wapkg.AlbumSource) (wapkg.AlbumResult, error) {
	if ai.IsInternalStage(ctx) {
		return w.stageAlbum(ctx, to, sources)
	}
	ctx = ai.WithArtifactBatch(ctx)
	wrapped := make([]wapkg.AlbumSource, len(sources))
	for i, source := range sources {
		if source == nil {
			wrapped[i] = nil
			continue
		}
		wrapped[i] = func(c context.Context) (wapkg.MediaSpec, error) {
			spec, err := source(c)
			if err == nil {
				if kind, ok := artifactKindForMedia(spec.Kind); ok {
					ai.StageArtifactMedia(ctx, kind, spec.Data, spec.MimeType)
				}
			}
			return spec, err
		}
	}
	send := w.sendAlbum
	if send == nil {
		if w.sender == nil {
			return wapkg.AlbumResult{}, errors.New("wa adapter: send album: sender unavailable")
		}
		send = w.sender.SendAlbum
	}
	result, err := send(ctx, to, wrapped)
	if err == nil && result.Sent == len(sources) && len(result.IDs) == len(sources) && artifactSendAllowed(ctx, to) {
		ai.CommitArtifactBatch(ctx, time.Now())
	}
	if result.ParentID != "" || result.Sent > 0 {
		dispatch.RecordEffect(ctx)
	} else if result.SendAttempted {
		dispatch.MarkNoRetry(ctx)
	}
	ids := make([]string, 0, len(result.IDs)+1)
	if result.ParentID != "" {
		ids = append(ids, string(result.ParentID))
	}
	for _, id := range result.IDs {
		ids = append(ids, string(id))
	}
	if len(ids) > 0 {
		w.recordBotActions(ctx, to, ids, "album")
	}
	return result, err
}

// stageAlbum prepares each source serially into the turn registry and returns a
// prepared-only result: no upload, no parent/child stanza and no fake message
// id. Sent counts staged items; ParentID/IDs stay empty and SendAttempted false,
// so a caller can tell this apart from a real ACK.
func (w *waAdapter) stageAlbum(ctx context.Context, to types.JID, sources []wapkg.AlbumSource) (wapkg.AlbumResult, error) {
	if err := ctx.Err(); err != nil {
		return wapkg.AlbumResult{}, err
	}
	if len(sources) < 2 {
		return wapkg.AlbumResult{}, errors.New("wa adapter: internal stage: album requires at least two items")
	}
	var result wapkg.AlbumResult
	for i, source := range sources {
		if source == nil {
			return result, fmt.Errorf("wa adapter: internal stage: album source %d is nil", i)
		}
		spec, err := source(ctx)
		if err != nil {
			return result, fmt.Errorf("wa adapter: internal stage: prepare album item %d: %w", i, err)
		}
		switch spec.Kind {
		case wapkg.MediaKindImage, wapkg.MediaKindVideo:
		default:
			return result, fmt.Errorf("wa adapter: internal stage: album item %d has unsupported kind %q", i, spec.Kind)
		}
		if _, err := w.stageMediaEffect(ctx, to, spec); err != nil {
			return result, err
		}
		result.Sent++
	}
	return result, nil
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
	if reset {
		dispatch.RecordEffect(ctx)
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
	dispatch.RecordEffect(ctx)
	return nil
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
// whatsmeow operation. The returned []types.GroupParticipant is authoritative:
// a top-level error, a missing target row, or a non-zero per-item Error all
// mean the mutation did NOT apply, so the command must not report success.
func (w *waAdapter) groupMemberMutation(ctx context.Context, groupJID, userJID string, action whatsmeow.ParticipantChange) error {
	gjid, err := types.ParseJID(groupJID)
	if err != nil {
		return fmt.Errorf("wa adapter: parse group jid %q: %w", groupJID, err)
	}
	if gjid.User == "" || gjid.IsEmpty() {
		return fmt.Errorf("wa adapter: parse group jid %q: empty", groupJID)
	}
	ujid, err := types.ParseJID(userJID)
	if err != nil {
		return fmt.Errorf("wa adapter: parse user jid %q: %w", userJID, err)
	}
	if ujid.User == "" || ujid.IsEmpty() {
		return fmt.Errorf("wa adapter: parse user jid %q: empty", userJID)
	}
	want := ujid.ToNonAD()
	results, err := w.updateParticipants(ctx, gjid, []types.JID{ujid}, action)
	if err != nil {
		return fmt.Errorf("wa adapter: %s participant: %w", action, err)
	}
	if len(results) == 0 {
		return fmt.Errorf("wa adapter: %s participant: empty result for %s", action, want.String())
	}
	matched := false
	for _, p := range results {
		for _, id := range []types.JID{p.JID, p.PhoneNumber, p.LID} {
			if !id.IsEmpty() && id.ToNonAD() == want {
				matched = true
			}
		}
		if p.Error != 0 {
			return fmt.Errorf("wa adapter: %s participant %s failed (server error %d)", action, want.String(), p.Error)
		}
	}
	if !matched {
		return fmt.Errorf("wa adapter: %s participant: target %s missing from result", action, want.String())
	}
	dispatch.RecordEffect(ctx)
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

// mediaFetchTimeout bounds one media download; the runtime env carries a
// MediaFetchTimeout field but the adapter (constructed without Env) uses this
// conservative fixed cap instead.
const mediaFetchTimeout = 80 * time.Second

// Shared caps for the adapter's own guards. Every generic inline cap comes from
// internal/media; the menu and capture bounds are named here because they are
// adapter-only policy, not send ceilings.
const (
	// mediaAudioVideoCap is the turn-artifact capture bound, not a send cap: a
	// produced payload above it is sent through the policy but never pinned for
	// the rest of the turn.
	mediaAudioVideoCap = media.MaxAITurnBytes
	// menuMediaCap is the menu-only bound (operator spec: image <=8 MiB, video
	// <=32 MiB). It stays out of the inline cap so no other send is widened.
	menuMediaCap = media.MaxMenuVideoBytes
	// mediaDocumentCap is the menu PDF/document bound (v1 fidelity payload); the
	// generic document paths use media.MaxDownloadBytes / MaxDocumentBytes.
	mediaDocumentCap = media.MaxMenuVideoBytes
)

// mediaSizeCap returns the byte cap for one downloadable media kind: every
// generic inline kind shares the inline cap, stickers keep the WA sticker caps,
// and documents/unknown kinds take the one-payload RAM budget.
func mediaSizeCap(kind ingest.MediaKind) int64 {
	switch kind {
	case ingest.MediaSticker:
		return int64(media.MaxStickerStaticBytes)
	case ingest.MediaAnimatedSticker:
		return int64(media.MaxStickerAnimatedBytes)
	case ingest.MediaImage, ingest.MediaVideo, ingest.MediaGif, ingest.MediaAudio, ingest.MediaVoiceNote:
		return int64(media.MaxInlineBytes)
	default:
		return int64(media.MaxDownloadBytes)
	}
}

// magicMIME returns the sniffed MIME when magic bytes positively identify a
// concrete image/video/audio type; otherwise "" so the caller falls back to the
// declared MIME. Go's sniffer cannot recognize most mp4/amr/mp3-sync/ogg
// payloads, so an inconclusive result must not override a correct declaration.
func magicMIME(data []byte) string {
	sniffed := http.DetectContentType(data[:min(len(data), 512)])
	for _, prefix := range []string{"image/", "video/", "audio/"} {
		if strings.HasPrefix(sniffed, prefix) {
			return sniffed
		}
	}
	return ""
}

// imageMime labels an outbound image truthfully: a positive image magic-byte
// match (PNG/JPEG/WebP/GIF) wins, else the WA-preferred image/jpeg. A non-image
// sniff is ignored so an image message never carries a contradictory family.
func imageMime(data []byte) string {
	if m := magicMIME(data); strings.HasPrefix(m, "image/") {
		return m
	}
	return "image/jpeg"
}

// videoMime labels an outbound video truthfully: a real MP4 (ftyp box) is
// video/mp4, an animated container Go sniffs as video keeps its type, and an
// unrecognized payload falls back to video/mp4 (the container WhatsApp plays as
// a video). A non-video sniff is ignored — the kind is chosen by the caller.
func videoMime(data []byte) string {
	if isMP4(data) {
		return "video/mp4"
	}
	if m := magicMIME(data); strings.HasPrefix(m, "video/") {
		return m
	}
	return "video/mp4"
}

// mediaDownloader is the typed-download seam onto *whatsmeow.Client; the
// interface lets a test prove which concrete message type is selected without
// a live socket (client.Download fits it directly).
type mediaDownloader interface {
	Download(context.Context, whatsmeow.DownloadableMessage) ([]byte, error)
}

// downloadMedia resolves the command's media bytes: the quoted target when it
// carries media, else the attached message. The declared FileLength is refused
// above the kind's cap before any fetch, the body is streamed into a capped
// private temp file (whatsmeow's in-memory Download is an unbounded ReadAll, so
// a lying or missing FileLength must not decide RAM), the real plaintext size is
// checked again after decryption, and the fetch runs under mediaFetchTimeout.
// Errors (never empty+nil) so the command layer refunds the user's credits.
func (w *waAdapter) downloadMedia(ctx context.Context, env ingest.Envelope) ([]byte, string, error) {
	// A chained consumer stage reads the exact media bytes an earlier stage
	// produced in this same turn, never a re-fetch and never a page URL.
	if data, mime, ok := resolvedMediaBytes(ctx); ok {
		return data, mime, nil
	}
	// A trusted input overlay (a sole burst sibling) supplies the media source
	// without changing the parent identity or the outbound quote. Same
	// chat+sender only; a foreign/stale frame is ignored (fail closed).
	src := env
	if in, ok := dispatch.TrustedInputFrom(ctx); ok && in.Source != nil {
		if s := *in.Source; s.ChatJID == env.ChatJID && s.SenderJID == env.SenderJID {
			src = s
		}
	}
	raw := src.Raw
	declared := src.Media.MimeType
	size := src.Media.Size
	quoted := src.Quoted != nil && src.Quoted.Media.Kind != ingest.MediaNone
	if quoted {
		raw = src.Quoted.RawQuoted
		declared = src.Quoted.Media.MimeType
		size = src.Quoted.Media.Size
	}
	kind := ingest.DetectMediaKind(raw)
	if raw == nil || kind == ingest.MediaNone {
		return nil, "", fmt.Errorf("wa adapter: no media in message %s", src.MessageID)
	}
	leaf := selectDownloadable(raw)
	if leaf == nil {
		return nil, "", fmt.Errorf("wa adapter: download media: %w", whatsmeow.ErrNothingDownloadableFound)
	}
	// A metadata-only view-once quote can carry DirectPath but omit the crypto
	// keys, so downloading it would fail after the fetch. Refuse BEFORE the
	// downloader; no key is fabricated and ordinary media is untouched.
	if viewOnceDownload(src, quoted) {
		if m, ok := leaf.(interface {
			GetMediaKey() []byte
			GetFileEncSHA256() []byte
		}); ok && (len(m.GetMediaKey()) == 0 || len(m.GetFileEncSHA256()) == 0) {
			return nil, "", fmt.Errorf("wa adapter: download media: %w", commands.ErrMediaUnavailable)
		}
	}
	// A leaf with no DirectPath carries no payload the bot can fetch (e.g. a
	// view-once WhatsApp never delivered). Refuse BEFORE the downloader and tag
	// it ErrMediaUnavailable so the command layer treats it as no-work; the
	// underlying ErrNoURLPresent cause is preserved for the log.
	if len(leaf.GetDirectPath()) == 0 {
		return nil, "", fmt.Errorf("wa adapter: download media: %w",
			errors.Join(commands.ErrMediaUnavailable, whatsmeow.ErrNoURLPresent))
	}
	cap := mediaSizeCap(kind)
	if size > uint64(cap) {
		return nil, "", media.TooLarge(size, cap)
	}
	dctx, cancel := context.WithTimeout(ctx, mediaFetchTimeout)
	defer cancel()
	data, err := w.fetchMedia(dctx, leaf, cap)
	if err != nil {
		// The bounded fetch already classified an over-cap body; keep the typed
		// cause unwrapped so callers can classify and hint.
		var tooLarge *media.SizeError
		if errors.As(err, &tooLarge) {
			return nil, "", err
		}
		// A dead URL (404/410) or a vanished path (no url) is unavailable, not a
		// transient failure: keep both identities so callers can classify while
		// the real cause survives. Timeouts, cancellations, 403 (auth), HMAC and
		// hash mismatches stay genuine failures and are deliberately NOT mapped.
		if errors.Is(err, whatsmeow.ErrNoURLPresent) ||
			errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) ||
			errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410) {
			return nil, "", fmt.Errorf("wa adapter: download media: %w", errors.Join(commands.ErrMediaUnavailable, err))
		}
		return nil, "", fmt.Errorf("wa adapter: download media: %w", err)
	}
	mime := magicMIME(data)
	if mime == "" {
		mime = declared
	}
	if mime == "" {
		mime = http.DetectContentType(data)
	}
	return data, mime, nil
}

// The selected quote owns its privacy flags, not the command frame.
func viewOnceDownload(env ingest.Envelope, quoted bool) bool {
	raw := env.Raw
	if quoted {
		raw = env.Quoted.RawQuoted
	} else if env.IsViewOnce {
		return true
	}
	return ingest.ChainPrivacyFlags(raw).ViewOnce
}

// selectDownloadable picks the typed leaf to download. It unwraps wrapper
// frames and follows the same precedence the deprecated DownloadAny used
// (image, video/PTV, audio, document, sticker), returning nil for anything
// else. PTV shares the VideoMessage leaf type, so a view-once PTV converts
// like any video.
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
	case inner.GetPtvMessage() != nil:
		return inner.GetPtvMessage()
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

// downloadLeaf resolves msg's unwrapped leaf to its concrete downloadable type
// and calls the typed Download. Kept as a small seam for tests that prove the
// selected concrete type without a live socket.
func downloadLeaf(ctx context.Context, cli mediaDownloader, msg *waE2E.Message) ([]byte, error) {
	leaf := selectDownloadable(msg)
	if leaf == nil {
		return nil, whatsmeow.ErrNothingDownloadableFound
	}
	return cli.Download(ctx, leaf)
}

// ── Group archive hygiene (v1 connection/chatArchive.js) ──────────────────

// forgetOnBotLeave is the events.GroupInfo hook: when THIS bot appears in
// evt.Leave (kicked or left), the group's archive record is dropped
// (v1 forgetChat on stubTypeMsg leave/kick).
func (w *waAdapter) forgetOnBotLeave(ctx context.Context, evt *events.GroupInfo) {
	if evt == nil || len(evt.Leave) == 0 {
		return
	}
	// Build the set of our own identities: the configured bot JID plus the live
	// client's ID/LID. A leave event may carry either the phone or the LID form,
	// so a single botJID comparison misses LID-addressed events.
	mine := make(map[types.JID]struct{}, 3)
	add := func(j types.JID) {
		if n := j.ToNonAD(); !n.IsEmpty() {
			mine[n] = struct{}{}
		}
	}
	add(parseJID(w.botJID))
	own, ownLID := w.ownJIDs()
	add(own)
	add(ownLID)
	if len(mine) == 0 {
		return
	}
	for _, jid := range evt.Leave {
		if _, ok := mine[jid.ToNonAD()]; !ok {
			continue
		}
		// Best-effort (v1): a store failure never breaks the event path.
		if err := groups.ForgetChat(ctx, w.db, evt.JID.String()); err != nil {
			w.logger.Warn("group_archive_forget_failed", "jid", evt.JID.String(), "err", err.Error())
		}
		// Clear the group's in-memory antidelete history too (no group archive).
		if w.purgeAntidelete != nil {
			w.purgeAntidelete(evt.JID.String())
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
	// listGroups, when set, routes the archive prune through the adapter's
	// coalesced/TTL cache so a scheduled sweep never bypasses it with a raw
	// GetJoinedGroups IQ. nil keeps the direct client fallback.
	listGroups func(context.Context) ([]commands.GroupSummary, error)
}

func (p pruneInspector) QueryAllGroups(ctx context.Context) ([]string, error) {
	if p.listGroups != nil {
		summaries, err := p.listGroups(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]string, 0, len(summaries))
		for _, g := range summaries {
			out = append(out, g.JID)
		}
		return out, nil
	}
	if p.client == nil {
		return nil, fmt.Errorf("prune inspector: no whatsmeow client")
	}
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
	dispatch.RecordEffect(ctx)
	return nil
}

func (t ephemeralTransport) SetDefaultDisappearingMode(ctx context.Context, durationSec uint32) error {
	if err := t.client.SetDefaultDisappearingTimer(ctx, time.Duration(durationSec)*time.Second); err != nil {
		return fmt.Errorf("ephemeral transport: set default timer: %w", err)
	}
	dispatch.RecordEffect(ctx)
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
	_, err := w.SendInteractiveID(ctx, chatJID, msg)
	return err
}

// SendInteractiveID is SendInteractive returning the accepted stanza ID so a
// one-tap prompt can bind its tokens to the actual sent message.
func (w *waAdapter) SendInteractiveID(ctx context.Context, chatJID string, msg *waE2E.Message) (string, error) {
	extra := interactive.SendRequestExtraOf(parseJID(chatJID), msg)
	res, err := w.sendProtoEffect(ctx, parseJID(chatJID), msg, &extra)
	if err != nil {
		return "", fmt.Errorf("wa adapter: send interactive: %w", err)
	}
	return string(res.ID), nil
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
