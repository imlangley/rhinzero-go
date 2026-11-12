// welcomer.go — v1 stubTypeMsg.js group join/leave notices. The store has held
// WelcomeEnabled/WelcomeText/LeaveText since the settings work landed, but
// nothing ever consumed them; this is that consumer.
package app

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strings"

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
)

// readMore pads a group description below the fold (v1 infos.readMore,
// toolkit/set/locale/id.js:256).
var readMore = strings.Repeat("\u036F", 3646)

// welcomeNotice is one rendered join/leave message ready to send.
type welcomeNotice struct {
	ChatJID  string
	Text     string
	Mentions []string
}

// welcomer sends v1 group join/leave notices (stubTypeMsg.js). One per
// adapter, mirroring newWAAdapter's construction.
type welcomer struct {
	db     *store.DB
	client *whatsmeow.Client
	sender *wapkg.Sender
	botJID string
	logger *slog.Logger
}

func newWelcomer(svc *wapkg.Service, db *store.DB, botJID string, logger *slog.Logger) *welcomer {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &welcomer{db: db, client: svc.Client(), sender: svc.Sender(), botJID: botJID, logger: logger}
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
	// Leave uses its OWN gate from the features document (v1 stubTypeMsg.js:148
	// falls back to welcome only when the leave key is absent); welcome keeps
	// the legacy scalar the `.on welcome` sync writes.
	var feats store.GroupFeatures
	if isLeave {
		f, ferr := w.db.GetGroupFeatures(ctx, groupJID.String())
		if ferr != nil {
			w.logger.Warn("group_notice_features_failed", "jid", groupJID.String(), "err", ferr.Error())
			return welcomeNotice{}, false
		}
		feats = f
	}
	if !shouldSendNotice(gs, feats, isLeave) {
		return welcomeNotice{}, false
	}
	var subject, desc string
	if gi, err := w.client.GetGroupInfo(ctx, groupJID); err == nil && gi != nil {
		subject, desc = gi.Name, gi.Topic
	}
	return noticeFor(gs, isLeave, participants, subject, desc)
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

// noticeFor is the pure render of a join/leave notice; the enable gate is
// decided by shouldSendNotice. A nil second return means "send nothing".
func noticeFor(gs store.GroupSettings, isLeave bool, participants []types.JID, subject, desc string) (welcomeNotice, bool) {
	members, mentions := memberText(participants)
	if len(mentions) == 0 {
		return welcomeNotice{}, false
	}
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
	return welcomeNotice{
		Text:     renderNotice(tmpl, members, subject, descBlock),
		Mentions: mentions,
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

// memberText builds "@user, @user" and the mention JID list (v1
// stubTypeMsg.js:40).
func memberText(participants []types.JID) (string, []string) {
	mentions := make([]string, 0, len(participants))
	parts := make([]string, 0, len(participants))
	for _, jid := range participants {
		j := jid.ToNonAD()
		if j.IsEmpty() {
			continue
		}
		mentions = append(mentions, j.String())
		parts = append(parts, "@"+j.User)
	}
	return strings.Join(parts, ", "), mentions
}

func containsJID(jids []types.JID, want types.JID) bool {
	for _, jid := range jids {
		if jid.ToNonAD() == want {
			return true
		}
	}
	return false
}

// send emits the notice as an ExtendedTextMessage carrying the mentions (v1
// sendMessage {text, mentions}). Best-effort: a failure never breaks the event
// loop.
func (w *welcomer) send(ctx context.Context, n welcomeNotice) {
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String(n.Text),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: n.Mentions},
	}}
	if _, err := w.sender.SendProto(ctx, parseJID(n.ChatJID), msg, nil); err != nil {
		w.logger.Warn("group_notice_send_failed", "jid", n.ChatJID, "err", err.Error())
	}
}
