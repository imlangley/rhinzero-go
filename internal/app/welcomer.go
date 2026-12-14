// welcomer.go — v1 stubTypeMsg.js group join/leave notices. The store has held
// WelcomeEnabled/WelcomeText/LeaveText since the settings work landed, but
// nothing ever consumed them; this is that consumer.
package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/store"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// Default notice templates (v1 stubTypeMsg.js:54-55).
const (
	defaultWelcomeText = "[ WELCOME ]\n\nHai <members>\n\nSelamat datang di group \n> _*<subject>*_\n\n<desc>\n"
	defaultLeaveText   = "[ GOOD BYE ]\n\nSelamat tinggal <members>"
	// v1 falls through to linkpreview when wtype is unset and forces ltype to
	// linkpreview (stubTypeMsg.js:124,150). An unsupported default must never
	// silently degrade to text.
	noticeTypeLinkPreview = "linkpreview"
	defaultNoticeType     = noticeTypeLinkPreview
	noticeTypeText        = "text"
	noticeTypeImage       = "image"
	noticeTypeOrder       = "order"
	noticeTypeProduct     = "product"

	// v1 stubTypeMsg.js:96,112,115,182,198,202: fixed catalog identity.
	noticeOrderID       = "530240676665078"
	noticeProductID     = "8080277038663215"
	noticeCurrencyCode  = "TERMAI"
	noticeProductImages = 8

	// v1 stubTypeMsg.js:68-80,154-166: exact link-preview card constants.
	noticeLinkSourceURL   = "https://github.com/imlangley"
	noticeOwnerMediaBase  = "http://ẉa.me"
	noticeForwardingScore = 19
)

// readMore pads a group description below the fold (v1 infos.readMore,
// toolkit/set/locale/id.js:256).
var readMore = strings.Repeat("\u036F", 3646)

// welcomeNotice is one rendered join/leave message ready to send.
type welcomeNotice struct {
	ChatJID string
	Type    string
	Text    string
	// CardMembers is the non-token form of the member list for a card surface
	// (order/product), which carries no mention ContextInfo.
	CardMembers string
	Subject     string
	IsLeave     bool
	// Targets is the canonical, device-stripped, de-duplicated participant
	// list; Mentions is the subset whose @token is actually visible in Text.
	Targets   []string
	Mentions  []string
	Photo     []byte
	PhotoMIME string
	// Link-preview inputs are WA/config-owned values, never guessed:
	// DisplayNames comes from trusted profiles (v1 func.getName), ThumbnailURL
	// from the photo IQ, and the newsletter triple from cfg.menu.chId.
	DisplayNames    []string
	ThumbnailURL    string
	NewsletterJID   string
	NewsletterName  string
	ServerMessageID int32
}

// welcomer sends v1 group join/leave notices (stubTypeMsg.js). One per
// adapter, mirroring newWAAdapter's construction.
type welcomer struct {
	db     *store.DB
	client *whatsmeow.Client
	sender *wapkg.Sender
	botJID string
	logger *slog.Logger
	// ownerContactJID is the PM seller/business identity from the trusted
	// config owner list. Empty means refuse order/product: v1's "0" fallback
	// is a fabricated JID in Go (stubTypeMsg.js:102,119).
	ownerContactJID string
	configMgr       *config.Manager
	orderTokenFn    func() string
	linkSuffixFn    func() string

	// Offline seams. Production leaves them nil and uses the live objects;
	// focused tests replace them without a WA socket or a network fetch.
	groupInfoFn func(context.Context, types.JID) (*types.GroupInfo, error)
	photoFn     func(context.Context, types.JID) ([]byte, string, error)
	photoURLFn  func(context.Context, types.JID) (string, error)
	prepareFn   func(context.Context, []byte, string, string) (*waE2E.Message, error)
	sendFn      func(context.Context, types.JID, *waE2E.Message) error
	// Notice audio is fetched only AFTER the primary send succeeds (v1
	// stubTypeMsg.js:125-129,209-213). Offline seams keep focused tests local.
	audioFetchFn func(context.Context, string) ([]byte, error)
	audioPickFn  func([]string) string
}

func newWelcomer(svc *wapkg.Service, db *store.DB, botJID string, cfgMgr *config.Manager, logger *slog.Logger) *welcomer {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &welcomer{
		db: db, client: svc.Client(), sender: svc.Sender(), botJID: botJID,
		configMgr: cfgMgr, ownerContactJID: welcomeOwnerContactFromManager(cfgMgr),
		orderTokenFn: newWelcomeOrderToken, logger: logger,
	}
}

// handle is the events.GroupInfo hook: welcome on joins, goodbye on leaves.
// Leave notices are skipped when the BOT itself left (forgetOnBotLeave owns
// archive cleanup there — v1 stubTypeMsg.js:135).
func (w *welcomer) handle(ctx context.Context, evt *events.GroupInfo) {
	if evt == nil || w.db == nil {
		return
	}
	me := parseJID(w.botJID).ToNonAD()

	if len(evt.Join) > 0 {
		if n, ok := w.buildNotice(ctx, evt.JID, evt.Join, false); ok {
			w.send(ctx, n)
		}
	}
	if len(evt.Leave) > 0 && !containsJID(evt.Leave, me) {
		if n, ok := w.buildNotice(ctx, evt.JID, evt.Leave, true); ok {
			w.send(ctx, n)
		}
	}
}

// buildNotice loads the group's settings + metadata and renders the notice.
func (w *welcomer) buildNotice(ctx context.Context, groupJID types.JID, participants []types.JID, isLeave bool) (welcomeNotice, bool) {
	gs, err := w.db.GetGroupSettings(ctx, groupJID.String())
	if err != nil {
		// A group with no row yet is simply not configured — not an error.
		if !errors.Is(err, store.ErrNotFound) {
			w.logger.Warn("group_notice_settings_failed", "jid", groupJID.String(), "err", err.Error())
		}
		return welcomeNotice{}, false
	}
	// Type is part of the v1 per-group preference (wtype/ltype), not a property
	// of the template. Read it for both events so an unsupported rich type can
	// be refused explicitly instead of sending text.
	feats, err := w.db.GetGroupFeatures(ctx, groupJID.String())
	if err != nil {
		w.logger.Warn("group_notice_features_failed", "jid", groupJID.String(), "err", err.Error())
		return welcomeNotice{}, false
	}
	if !shouldSendNotice(gs, feats, isLeave) {
		return welcomeNotice{}, false
	}
	typ := noticeType(feats, isLeave)
	switch typ {
	case noticeTypeText, noticeTypeImage, noticeTypeOrder, noticeTypeProduct, noticeTypeLinkPreview:
	default:
		w.logger.Info("group_notice_type_unsupported", "jid", groupJID.String(), "type", typ, "leave", isLeave)
		return welcomeNotice{}, false
	}
	if (typ == noticeTypeOrder || typ == noticeTypeProduct) && w.ownerContactJID == "" {
		// No trusted seller/business JID means no typed card: never invent "0".
		w.logger.Info("group_notice_owner_missing", "jid", groupJID.String(), "type", typ)
		return welcomeNotice{}, false
	}
	subject, desc := w.groupMetadata(ctx, groupJID)
	n, ok := noticeText(gs, isLeave, participants, subject, desc)
	if !ok {
		return welcomeNotice{}, false
	}
	n.ChatJID, n.Type = groupJID.String(), typ
	n.IsLeave = isLeave
	if typ == noticeTypeText {
		// A text bubble carries the native @token and its MentionedJID.
		return n, true
	}
	if typ == noticeTypeOrder || typ == noticeTypeProduct {
		// A card has no mention ContextInfo: its greeting uses a trusted name
		// (DB profile, no IQ) or a bare handle, never an @token.
		n.CardMembers = strings.Join(w.noticeDisplayNames(ctx, n.Targets), ", ")
	}
	if typ == noticeTypeLinkPreview {
		snap := w.snapshot()
		jid, name, serverID, missing := welcomeNewsletterMeta(snap)
		if missing != "" {
			w.logger.Info("group_notice_linkpreview_missing_source", "jid", groupJID.String(), "missing", missing)
			return welcomeNotice{}, false
		}
		n.NewsletterJID, n.NewsletterName, n.ServerMessageID = jid, name, serverID
		if !snap.Cfg.LinkPreview {
			// v1 initialize.js:150-152 strips externalAdReply when the global
			// linkpreview flag is off; the forwarded context still goes out.
			w.logger.Info("group_notice_linkpreview_ad_disabled", "jid", groupJID.String())
			return n, true
		}
		if w.ownerContactJID == "" {
			w.logger.Info("group_notice_linkpreview_missing_source", "jid", groupJID.String(), "missing", "ownerContactJID")
			return welcomeNotice{}, false
		}
		url, err := w.welcomePhotoURL(ctx, parseJID(n.Targets[0]))
		if err != nil {
			w.logger.Warn("group_notice_linkpreview_photo_failed", "jid", groupJID.String(), "err", err.Error())
			return welcomeNotice{}, false
		}
		if url == "" {
			w.logger.Info("group_notice_linkpreview_missing_source", "jid", groupJID.String(), "missing", "thumbnailURL")
			return welcomeNotice{}, false
		}
		n.ThumbnailURL, n.DisplayNames = url, w.noticeDisplayNames(ctx, n.Targets)
		return n, true
	}
	// v1 uses the first joiner's profile photo for image, order thumbnail and
	// product image. No photo is a no-send: there is no trusted fallback bytes
	// source in Go.
	photo, mime, err := w.welcomePhoto(ctx, parseJID(n.Targets[0]))
	if err != nil {
		w.logger.Warn("group_notice_photo_failed", "jid", groupJID.String(), "err", err.Error())
		return welcomeNotice{}, false
	}
	if len(photo) == 0 {
		w.logger.Info("group_notice_photo_missing", "jid", groupJID.String())
		return welcomeNotice{}, false
	}
	n.Photo, n.PhotoMIME = photo, mime
	return n, true
}

func (w *welcomer) groupMetadata(ctx context.Context, groupJID types.JID) (string, string) {
	if w.groupInfoFn != nil {
		gi, err := w.groupInfoFn(ctx, groupJID)
		if err == nil && gi != nil {
			return gi.Name, gi.Topic
		}
		return "", ""
	}
	if w.client == nil {
		return "", ""
	}
	if gi, err := w.client.GetGroupInfo(ctx, groupJID); err == nil && gi != nil {
		return gi.Name, gi.Topic
	}
	return "", ""
}

func (w *welcomer) snapshot() *config.FileConfig {
	if w == nil || w.configMgr == nil {
		return nil
	}
	return w.configMgr.Snapshot()
}

func (w *welcomer) welcomePhoto(ctx context.Context, jid types.JID) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	if w.photoFn != nil {
		return w.photoFn(ctx, jid)
	}
	return fetchWelcomeProfilePhoto(ctx, w.client, jid)
}

// welcomePhotoURL is the URL-only path used by the link-preview card: v1 puts
// the WA-owned photo URL in externalAdReply.thumbnailUrl and never fetches the
// bytes itself (stubTypeMsg.js:42-45,71). No URL from config or user text is
// accepted here.
func (w *welcomer) welcomePhotoURL(ctx context.Context, jid types.JID) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if w.photoURLFn != nil {
		return w.photoURLFn(ctx, jid)
	}
	return fetchWelcomeProfileURL(ctx, w.client, jid)
}

// noticeDisplayNames mirrors v1 func.getName (toolkit/func.js:760-773) for a
// card surface: a trusted stored push name, else the PN user (v1 parity), else
// the neutral label. No digits are derived from LID or socket metadata.
func (w *welcomer) noticeDisplayNames(ctx context.Context, mentions []string) []string {
	names := make([]string, 0, len(mentions))
	for _, raw := range mentions {
		name := ""
		if w.db != nil {
			if p, err := w.db.GetProfile(ctx, raw); err == nil && strings.TrimSpace(p.PushName) != "" {
				name = p.PushName
			}
		}
		names = append(names, noticeDisplayName(raw, name))
	}
	return names
}

// noticeDisplayName is v1 getName for a card title: the trusted push name, else
// the PN user (v1 parity), else the neutral label. LID digits never render.
func noticeDisplayName(jid, name string) string {
	if strings.TrimSpace(name) != "" {
		return mention.Label(jid, name)
	}
	if canonical := mention.Canonical(jid); strings.HasSuffix(canonical, "@s.whatsapp.net") {
		user, _, _ := strings.Cut(canonical, "@")
		return user
	}
	return mention.Label(jid, "")
}

// welcomeNewsletterMeta reads only the typed public config fields that back
// v1's global.getNewsletterMetadata (toolkit/set/global.js:113-133). Missing or
// wrong-namespace values are named so the caller can fail closed.
func welcomeNewsletterMeta(snap *config.FileConfig) (jid, name string, serverID int32, missing string) {
	if snap == nil {
		return "", "", 0, "config"
	}
	ch := snap.Cfg.Menu.ChID
	parsed, err := types.ParseJID(strings.TrimSpace(ch.NewsletterJID))
	if err != nil || parsed.Server != types.NewsletterServer || parsed.User == "" {
		return "", "", 0, "newsletterJID"
	}
	if strings.TrimSpace(ch.NewsletterName) == "" {
		return "", "", 0, "newsletterName"
	}
	if int64(ch.ServerMessageID) < math.MinInt32 || int64(ch.ServerMessageID) > math.MaxInt32 {
		return "", "", 0, "serverMessageId"
	}
	return parsed.String(), ch.NewsletterName, int32(ch.ServerMessageID), ""
}

// welcomeProfileInfoFn is the pinned whatsmeow photo-IQ seam; tests swap it to
// stay offline while keeping the production method exact.
var welcomeProfileInfoFn = func(ctx context.Context, c *whatsmeow.Client, jid types.JID) (*types.ProfilePictureInfo, error) {
	return c.GetProfilePictureInfo(ctx, jid, nil)
}

func welcomeProfileInfo(ctx context.Context, client *whatsmeow.Client, jid types.JID) (*types.ProfilePictureInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("welcomer: profile photo: no whatsmeow client")
	}
	info, err := welcomeProfileInfoFn(ctx, client, jid)
	if err != nil {
		if errors.Is(err, whatsmeow.ErrProfilePictureNotSet) || errors.Is(err, whatsmeow.ErrProfilePictureUnauthorized) {
			return nil, nil
		}
		return nil, fmt.Errorf("welcomer: profile photo: %w", err)
	}
	if info == nil || info.URL == "" {
		return nil, nil
	}
	return info, nil
}

// fetchWelcomeProfileURL resolves the WA-owned photo URL for the link-preview
// card. It performs no public fetch: the URL is a proto string field, not a
// local download (stubTypeMsg.js:71,160).
func fetchWelcomeProfileURL(ctx context.Context, client *whatsmeow.Client, jid types.JID) (string, error) {
	info, err := welcomeProfileInfo(ctx, client, jid)
	if err != nil {
		return "", err
	}
	if info == nil {
		return "", nil
	}
	return info.URL, nil
}

// fetchWelcomeProfilePhoto resolves the WA-owned photo URL, then downloads it
// through the shared SSRF-safe bounded seam. Missing/hidden photos are not an
// error; transport, over-cap and truncated payloads keep their cause.
func fetchWelcomeProfilePhoto(ctx context.Context, client *whatsmeow.Client, jid types.JID) ([]byte, string, error) {
	info, err := welcomeProfileInfo(ctx, client, jid)
	if err != nil {
		return nil, "", err
	}
	if info == nil {
		return nil, "", nil
	}
	return fetchBoundedProfilePhoto(ctx, info.URL)
}

// shouldSendNotice is the pure enable gate: a welcome uses the legacy scalar
// (kept in sync by `.on welcome`); a leave uses the features leave value, which
// falls back to that same welcome truth when the key was never set
// (v1 stubTypeMsg.js:148).
func shouldSendNotice(gs store.GroupSettings, feats store.GroupFeatures, isLeave bool) bool {
	if isLeave {
		return feats.LeaveNoticeEnabled(gs.WelcomeEnabled)
	}
	return gs.WelcomeEnabled
}

// noticeType resolves v1's wtype/ltype. An unset key is NOT text: welcome
// falls through to linkpreview and leave forces linkpreview
// (stubTypeMsg.js:124,150).
func noticeType(feats store.GroupFeatures, isLeave bool) string {
	if isLeave {
		if feats.LeaveType != "" {
			return feats.LeaveType
		}
		return defaultNoticeType
	}
	if feats.WelcomeType != "" {
		return feats.WelcomeType
	}
	return defaultNoticeType
}

// noticeFor is the text-only gate; no other v1 type may degrade into a text
// notice. noticeText is the shared caption renderer for text and image leaves.
func noticeFor(gs store.GroupSettings, feats store.GroupFeatures, isLeave bool, participants []types.JID, subject, desc string) (welcomeNotice, bool) {
	if noticeType(feats, isLeave) != noticeTypeText {
		return welcomeNotice{}, false
	}
	n, ok := noticeText(gs, isLeave, participants, subject, desc)
	if ok {
		n.Type = noticeTypeText
	}
	return n, ok
}

func noticeText(gs store.GroupSettings, isLeave bool, participants []types.JID, subject, desc string) (welcomeNotice, bool) {
	targets := noticeTargets(participants)
	if len(targets) == 0 {
		return welcomeNotice{}, false
	}
	members, cardMembers, mentions := noticeMembers(targets)
	tmpl := gs.WelcomeText
	if isLeave {
		tmpl = gs.LeaveText
	}
	if tmpl == "" {
		tmpl = defaultWelcomeText
		if isLeave {
			tmpl = defaultLeaveText
		}
	}
	// v1 only prefixes the padded description when the group has one.
	descBlock := ""
	if desc != "" {
		descBlock = "\n" + readMore + "\n" + desc
	}
	// Passive sources are neutralized BEFORE the member tokens go in: an
	// admin-typed template, subject or description can never ping an outsider.
	// The template then decides the mention list: without <members> there is no
	// token, so no hidden MentionedJID.
	tmpl = mention.Passive(tmpl, nil)
	subject = mention.Passive(subject, nil)
	descBlock = mention.Passive(descBlock, nil)
	text := renderNotice(tmpl, members, subject, descBlock)
	return welcomeNotice{
		Text:        text,
		CardMembers: cardMembers,
		Subject:     subject,
		IsLeave:     isLeave,
		Targets:     targets,
		Mentions:    mention.Visible(text, mentions),
	}, true
}

// renderNotice substitutes v1's <members>/<subject>/<desc> tags; unknown tags
// are left intact (v1 tagReplacer, toolkit/func.js:483).
func renderNotice(tmpl, members, subject, desc string) string {
	return noticeTag.ReplaceAllStringFunc(tmpl, func(tag string) string {
		switch tag {
		case "<members>":
			return members
		case "<subject>":
			return subject
		case "<desc>":
			return desc
		default:
			return tag
		}
	})
}

var noticeTag = regexp.MustCompile(`<([^>]+)>`)

// noticeTargets is the canonical, device-stripped, de-duplicated participant
// list (one member may be reported twice by the event).
func noticeTargets(participants []types.JID) []string {
	raw := make([]string, 0, len(participants))
	for _, jid := range participants {
		if canonical := mention.Canonical(jid.String()); canonical != "" {
			raw = append(raw, canonical)
		}
	}
	return mention.Targets(raw)
}

// noticeMembers builds the visible "@user" list (a bubble with a mention
// ContextInfo resolves a token) and the non-token card list, plus the mention
// candidates the visible text may keep.
func noticeMembers(targets []string) (members, cardMembers string, mentions []string) {
	parts := make([]string, 0, len(targets))
	cards := make([]string, 0, len(targets))
	for _, jid := range targets {
		token := mention.Token(jid)
		if token == "" {
			token = mention.Label(jid, "")
		} else {
			mentions = append(mentions, jid)
		}
		parts = append(parts, token)
		cards = append(cards, noticeDisplayName(jid, ""))
	}
	return strings.Join(parts, ", "), strings.Join(cards, ", "), mentions
}

func containsJID(jids []types.JID, want types.JID) bool {
	for _, jid := range jids {
		if jid.ToNonAD() == want {
			return true
		}
	}
	return false
}

// noticeProto is the exact outbound payload for the text-only render. Rich
// contextInfo leaves are never added here: that would claim a type Go cannot
// source or render.
func noticeProto(n welcomeNotice) *waE2E.Message {
	return &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String(n.Text),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: n.Mentions},
	}}
}

// send emits the notice through the shared sender. Text uses an
// ExtendedTextMessage with mentions; image uploads the trusted profile photo
// and attaches the same mentions to ImageMessage.contextInfo. Best-effort: a
// failure never breaks the event loop.
func (w *welcomer) send(ctx context.Context, n welcomeNotice) {
	if err := ctx.Err(); err != nil {
		w.logger.Warn("group_notice_send_canceled", "jid", n.ChatJID, "err", err.Error())
		return
	}
	to := parseJID(n.ChatJID)
	if to.IsEmpty() {
		w.logger.Warn("group_notice_send_no_chat", "jid", n.ChatJID)
		return
	}
	var msg *waE2E.Message
	switch n.Type {
	case "", noticeTypeText:
		msg = noticeProto(n)
	case noticeTypeImage:
		prepared, err := w.prepareImageMessage(ctx, n, n.Text)
		if err != nil {
			w.logger.Warn("group_notice_image_prepare_failed", "jid", n.ChatJID, "err", err.Error())
			return
		}
		img := prepared.GetImageMessage()
		if img == nil {
			w.logger.Warn("group_notice_image_missing_leaf", "jid", n.ChatJID)
			return
		}
		img.ContextInfo = &waE2E.ContextInfo{MentionedJID: n.Mentions}
		msg = prepared
	case noticeTypeOrder:
		token := w.orderToken()
		if w.ownerContactJID == "" || len(n.Photo) == 0 || token == "" {
			w.logger.Info("group_notice_order_missing_source", "jid", n.ChatJID)
			return
		}
		msg = &waE2E.Message{OrderMessage: noticeOrderProto(n, w.ownerContactJID, token)}
	case noticeTypeProduct:
		if w.ownerContactJID == "" || len(n.Photo) == 0 {
			w.logger.Info("group_notice_product_missing_source", "jid", n.ChatJID)
			return
		}
		prepared, err := w.prepareImageMessage(ctx, n, "")
		if err != nil {
			w.logger.Warn("group_notice_product_prepare_failed", "jid", n.ChatJID, "err", err.Error())
			return
		}
		img := prepared.GetImageMessage()
		if img == nil {
			w.logger.Warn("group_notice_product_missing_image", "jid", n.ChatJID)
			return
		}
		msg = &waE2E.Message{ProductMessage: noticeProductProto(n, w.ownerContactJID, img)}
	case noticeTypeLinkPreview:
		if n.NewsletterJID == "" || n.NewsletterName == "" {
			w.logger.Info("group_notice_linkpreview_missing_source", "jid", n.ChatJID, "missing", "newsletterJID/newsletterName")
			return
		}
		msg = noticeProto(n)
		ci := msg.GetExtendedTextMessage().GetContextInfo()
		ci.ForwardingScore = proto.Uint32(noticeForwardingScore)
		ci.IsForwarded = proto.Bool(true)
		ci.ForwardedNewsletterMessageInfo = &waE2E.ContextInfo_ForwardedNewsletterMessageInfo{
			NewsletterJID:   proto.String(n.NewsletterJID),
			NewsletterName:  proto.String(n.NewsletterName),
			ServerMessageID: proto.Int32(n.ServerMessageID),
		}
		if n.ThumbnailURL != "" {
			suffix := w.linkSuffix()
			if w.ownerContactJID == "" || suffix == "" {
				w.logger.Info("group_notice_linkpreview_missing_source", "jid", n.ChatJID, "missing", "ownerContactJID/linkSuffix")
				return
			}
			ci.ExternalAdReply = noticeExternalAdReply(n, w.ownerContactJID, suffix)
		}
	default:
		w.logger.Info("group_notice_type_unsupported", "jid", n.ChatJID, "type", n.Type)
		return
	}
	if err := w.sendProto(ctx, to, msg); err != nil {
		w.logger.Warn("group_notice_send_failed", "jid", n.ChatJID, "err", err.Error())
		return
	}
	// v1 fires the audio send after the notice without awaiting it. Go keeps
	// the order but stays inside the event context: no unjoined goroutine and
	// no claim of a successful append when audio preparation/fetch fails.
	w.appendNoticeAudio(ctx, to, n.IsLeave)
}

func (w *welcomer) prepareImageMessage(ctx context.Context, n welcomeNotice, caption string) (*waE2E.Message, error) {
	if len(n.Photo) == 0 {
		return nil, errors.New("welcomer: empty image notice")
	}
	if w.prepareFn != nil {
		return w.prepareFn(ctx, n.Photo, n.PhotoMIME, caption)
	}
	if w.sender == nil {
		return nil, errors.New("welcomer: image notice: no sender")
	}
	return w.sender.PrepareMedia(ctx, wapkg.MediaSpec{
		Kind: wapkg.MediaKindImage, Data: n.Photo, MimeType: n.PhotoMIME, Caption: caption,
	})
}

func (w *welcomer) sendProto(ctx context.Context, to types.JID, msg *waE2E.Message) error {
	if w.sendFn != nil {
		return w.sendFn(ctx, to, msg)
	}
	if w.sender == nil {
		return errors.New("welcomer: notice: no sender")
	}
	_, err := w.sender.SendProto(ctx, to, msg, nil)
	return err
}

// welcomeOwnerContactJID reads only FileConfig.Owner, the same trusted value
// v1 uses for global.ownerContactNumber (toolkit/set/global.js). LID/group
// identities are refused: their digits are not a phone JID.
func welcomeOwnerContactJID(cfg *config.FileConfig) string {
	if cfg == nil || len(cfg.Owner) == 0 {
		return ""
	}
	raw := strings.TrimSpace(cfg.Owner[0])
	if raw == "" {
		return ""
	}
	if at := strings.LastIndexByte(raw, '@'); at >= 0 {
		jid, err := types.ParseJID(raw)
		if err != nil || jid.Server != types.DefaultUserServer {
			return ""
		}
		return welcomePhoneJID(jid.ToNonAD().User)
	}
	var digits strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	return welcomePhoneJID(digits.String())
}

// welcomePhoneJID refuses short/oversized phone values instead of turning v1's
// "0" fallback into a real-looking seller JID.
func welcomePhoneJID(digits string) string {
	if len(digits) < 5 || len(digits) > 15 {
		return ""
	}
	return types.NewJID(digits, types.DefaultUserServer).String()
}

// welcomeOwnerContactFromManager is the runtime-facing form: live config is
// always read through Snapshot, never held as mutable state by the welcomer.
func welcomeOwnerContactFromManager(mgr *config.Manager) string {
	if mgr == nil {
		return ""
	}
	return welcomeOwnerContactJID(mgr.Snapshot())
}

// newWelcomeOrderToken mirrors v1 global.orderMessageToken: 32 random bytes,
// base64. A crypto failure returns empty so the order is refused, not faked.
func newWelcomeOrderToken() string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(buf)
}

func (w *welcomer) orderToken() string {
	if w.orderTokenFn != nil {
		return w.orderTokenFn()
	}
	return newWelcomeOrderToken()
}

func (w *welcomer) linkSuffix() string {
	if w.linkSuffixFn != nil {
		return w.linkSuffixFn()
	}
	return newWelcomeLinkSuffix()
}

// newWelcomeLinkSuffix mirrors v1's Math.floor(Math.random() * 1e17) suffix
// (stubTypeMsg.js:73,159): a fresh decimal below 1e17. A crypto failure returns
// empty so the card is refused, not sent with a fabricated identity.
func newWelcomeLinkSuffix() string {
	n, err := rand.Int(rand.Reader, big.NewInt(100000000000000000))
	if err != nil {
		return ""
	}
	return n.String()
}

// noticeExternalAdReply is the exact v1 payload (stubTypeMsg.js:68-77,154-163).
// No thumbnail bytes are added: v1 supplies thumbnailUrl only.
func noticeExternalAdReply(n welcomeNotice, ownerJID, suffix string) *waE2E.ContextInfo_ExternalAdReplyInfo {
	title := "Hai "
	if n.IsLeave {
		title = "Byee "
	}
	return &waE2E.ContextInfo_ExternalAdReplyInfo{
		Title:                 proto.String(title + strings.Join(n.DisplayNames, ", ")),
		Body:                  proto.String(noticeCatalogSubject(n)),
		ThumbnailURL:          proto.String(n.ThumbnailURL),
		SourceURL:             proto.String(noticeLinkSourceURL),
		MediaURL:              proto.String(noticeOwnerMediaURL(ownerJID, suffix)),
		MediaType:             waE2E.ContextInfo_ExternalAdReplyInfo_IMAGE.Enum(),
		RenderLargerThumbnail: proto.Bool(true),
		ShowAdAttribution:     proto.Bool(true),
	}
}

// noticeOwnerMediaURL mirrors global.ownerContactUrl("http://ẉa.me", "/<suffix>")
// (toolkit/set/global.js:97-103). Only a trusted PN supplies the digits; LID
// digits are never converted into a wa.me identity.
func noticeOwnerMediaURL(ownerJID, suffix string) string {
	return noticeOwnerMediaBase + "/" + parseJID(ownerJID).User + "/" + suffix
}

// noticeGreeting/noticeCatalogSubject are the exact v1 order/product strings
// (stubTypeMsg.js:100-101,113-116,186-187,199-202). The greeting is a card
// field, not a mention surface, so it uses the label form.
func noticeGreeting(n welcomeNotice) string {
	if n.IsLeave {
		return "Byee " + n.CardMembers
	}
	return "Hai " + n.CardMembers
}

func noticeCatalogSubject(n welcomeNotice) string {
	if n.IsLeave {
		return "Selamat tinggal dari group " + n.Subject
	}
	return "Selamat datang di group " + n.Subject
}

// noticePriceAmount1000 follows zapo's protobuf int64 writer: v1 puts the
// subject string in this numeric field and nonnumeric text encodes as zero.
func noticePriceAmount1000(subject string) int64 {
	amount, err := strconv.ParseInt(subject, 10, 64)
	if err != nil {
		return 0
	}
	return amount
}

func noticeOrderProto(n welcomeNotice, sellerJID, token string) *waE2E.OrderMessage {
	return &waE2E.OrderMessage{
		OrderID:           proto.String(noticeOrderID),
		Thumbnail:         append([]byte(nil), n.Photo...),
		ItemCount:         proto.Int32(0),
		Status:            waE2E.OrderMessage_INQUIRY.Enum(),
		Surface:           waE2E.OrderMessage_CATALOG.Enum(),
		Message:           proto.String(noticeGreeting(n)),
		SellerJID:         proto.String(sellerJID),
		Token:             proto.String(token),
		TotalCurrencyCode: proto.String(noticeCatalogSubject(n)),
	}
}

func noticeProductProto(n welcomeNotice, businessJID string, image *waE2E.ImageMessage) *waE2E.ProductMessage {
	description := "Hai " + n.CardMembers
	if n.IsLeave {
		description = "Byee " + n.CardMembers
	}
	return &waE2E.ProductMessage{
		Product: &waE2E.ProductMessage_ProductSnapshot{
			ProductImage:      image,
			ProductID:         proto.String(noticeProductID),
			Title:             proto.String("Hai " + n.CardMembers),
			Description:       proto.String(description),
			CurrencyCode:      proto.String(noticeCurrencyCode),
			PriceAmount1000:   proto.Int64(noticePriceAmount1000(n.Subject)),
			ProductImageCount: proto.Uint32(noticeProductImages),
		},
		BusinessOwnerJID: proto.String(businessJID),
	}
}
