package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/panel"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// panelHeard shows an incoming message on the panel's chat page. View-once
// content and typed credentials never leave the bot.
func (a *App) panelHeard(env ingest.Envelope, msg *waE2E.Message) {
	if a.panel == nil || env.Kind != ingest.KindMessage || env.MessageID == "" {
		return
	}
	if m := heardMessage(env, msg); m.Kind != "" || m.Text != "" {
		a.panel.Heard(env.ChatJID, m)
	}
}

// panelOwn shows what the owner typed on the bot's own phone.
func (a *App) panelOwn(evt *events.Message, router *dispatch.Router) {
	opts := a.normalizeOptions(router)
	opts.KeepFromMe = true
	if env, decision, _ := ingest.Normalize(evt, opts); decision == ingest.DecisionNext {
		a.panelHeard(env, evt.Message)
	}
}

func heardMessage(env ingest.Envelope, msg *waE2E.Message) panel.ChatMessage {
	m := panel.ChatMessage{ID: env.MessageID, Sender: env.SenderJID, Name: env.PushName, Mine: env.IsFromMe, At: env.Timestamp}
	if env.IsGroup && env.SenderAddress != "" {
		m.Sender = env.SenderAddress
	}
	if m.Mine {
		m.Name = "Bot"
	}
	// Only the ID: the page shows its own copy, which already hides what must stay hidden.
	if env.Quoted != nil {
		m.Quote = env.Quoted.StanzaID
	}
	switch {
	case env.IsViewOnce:
		m.Kind = "view_once"
	case sensitiveInbound(env):
		m.Kind = "hidden"
	default:
		panelContent(msg, &m)
		if m.Text == "" {
			m.Text = env.RawText
		}
	}
	return m
}

// panelSent shows what the bot sent itself.
func (a *App) panelSent(o wa.SendObservation) {
	if a.panel == nil || o.Phase != wa.SendPhaseSend || o.Err != nil || o.Message == nil || o.Result.ID == "" {
		return
	}
	switch o.To.Server {
	case types.GroupServer, types.DefaultUserServer, types.HiddenUserServer:
	default:
		return
	}
	m := panel.ChatMessage{ID: o.Result.ID, Mine: true, Name: "Bot", At: time.Now()}
	if panelContent(o.Message, &m); m.Kind != "" {
		a.panel.Heard(o.To.ToNonAD().String(), m)
	}
}

// panelContent fills in the kind, the visible words and the file of a
// message; the kind stays "" for chrome such as a reaction or a deletion.
func panelContent(msg *waE2E.Message, m *panel.ChatMessage) {
	s := wa.SnapshotMessage(msg)
	if s == nil {
		return
	}
	switch s.Kind {
	case "reaction", "protocol", "revoke", "edit", "unknown", "":
		return
	}
	m.Kind = s.Kind
	m.Text = strings.TrimSpace(s.Text + "\n" + s.Caption)
	if m.Text == "" && s.Interactive != nil {
		m.Text = strings.TrimSpace(s.Interactive.Header + "\n" + s.Interactive.Body)
	}
	if m.Text == "" {
		m.Text = s.FileName
	}
	if s.Quote != nil {
		m.Quote = s.Quote.ID
	}
	if s.Expiration > 0 {
		m.Expires = m.At.Add(time.Duration(s.Expiration) * time.Second)
	}
	if !s.ViewOnce {
		m.Media = panelMedia(msg)
	}
}

// maxMediaNote bounds what is kept to fetch a file again.
const maxMediaNote = 8 << 10

// panelMedia keeps where a file is and how to open it, without the preview
// picture or the rest of the message.
func panelMedia(msg *waE2E.Message) []byte {
	out := &waE2E.Message{}
	switch leaf := selectDownloadable(msg).(type) {
	case *waE2E.ImageMessage:
		out.ImageMessage = proto.CloneOf(leaf)
		out.ImageMessage.JPEGThumbnail, out.ImageMessage.ContextInfo, out.ImageMessage.Caption = nil, nil, nil
	case *waE2E.VideoMessage:
		out.VideoMessage = proto.CloneOf(leaf)
		out.VideoMessage.JPEGThumbnail, out.VideoMessage.ContextInfo, out.VideoMessage.Caption = nil, nil, nil
	case *waE2E.AudioMessage:
		out.AudioMessage = proto.CloneOf(leaf)
		out.AudioMessage.ContextInfo = nil
	case *waE2E.DocumentMessage:
		out.DocumentMessage = proto.CloneOf(leaf)
		out.DocumentMessage.JPEGThumbnail, out.DocumentMessage.ContextInfo, out.DocumentMessage.Caption = nil, nil, nil
	case *waE2E.StickerMessage:
		out.StickerMessage = proto.CloneOf(leaf)
		out.StickerMessage.PngThumbnail, out.StickerMessage.ContextInfo = nil, nil
	default:
		return nil
	}
	raw, err := proto.Marshal(out)
	if err != nil || len(raw) > maxMediaNote {
		return nil
	}
	return raw
}

// sendFromPanel sends one message the owner wrote in the panel.
func (a *App) sendFromPanel(ctx context.Context, m panel.ChatSend) error {
	a.mu.Lock()
	svc := a.WA
	a.mu.Unlock()
	if svc == nil {
		return whatsmeow.ErrNotConnected
	}
	to, err := types.ParseJID(m.Chat)
	if err != nil {
		return fmt.Errorf("app: panel chat: %w", err)
	}
	var quote *wa.ReplyKey
	if q := m.Quote; q != nil {
		quote = &wa.ReplyKey{RemoteJID: m.Chat, ID: q.ID, Participant: q.Sender, FromMe: q.Mine, Quoted: &waE2E.Message{Conversation: proto.String(q.Text)}}
		if q.Mine {
			quote.Participant = a.Env.WAPhoneNumber + "@" + types.DefaultUserServer
		}
	}
	switch {
	case len(m.Media) > 0:
		kind := wa.MediaKindImage
		if strings.HasPrefix(m.Mime, "video/") {
			kind = wa.MediaKindVideo
		}
		_, err = svc.Sender().SendMedia(ctx, to, wa.MediaSpec{Kind: kind, Data: m.Media, MimeType: m.Mime, Caption: m.Text, Quote: quote})
	case quote != nil:
		_, err = svc.Sender().SendProto(ctx, to, wa.ReplyProto(m.Text, *quote), nil)
	default:
		_, err = svc.Sender().SendText(ctx, to, m.Text)
	}
	return err
}

// olderCount is how many messages the main phone is asked for at once.
const olderCount = 50

// askOlder asks the main phone for the messages before one the panel has. The
// phone answers later, with a history sync, and only while it is online.
func (a *App) askOlder(ctx context.Context, chat string, before panel.ChatMessage) error {
	a.mu.Lock()
	svc := a.WA
	a.mu.Unlock()
	if svc == nil || svc.Client() == nil {
		return whatsmeow.ErrNotConnected
	}
	jid, err := types.ParseJID(chat)
	if err != nil {
		return fmt.Errorf("app: panel chat: %w", err)
	}
	client := svc.Client()
	sent, err := client.SendPeerMessage(ctx, olderRequest(client, jid, before))
	if err != nil {
		return fmt.Errorf("app: ask for older messages: %w", err)
	}
	a.Logger.Info("panel_older_asked", "request", sent.ID)
	return nil
}

// olderRequest asks for the messages before one. whatsmeow fills the time in
// seconds, and the phone answered those requests with no messages at all.
func olderRequest(client *whatsmeow.Client, chat types.JID, before panel.ChatMessage) *waE2E.Message {
	msg := client.BuildHistorySyncRequest(&types.MessageInfo{ID: before.ID, Timestamp: before.At, MessageSource: types.MessageSource{Chat: chat, IsFromMe: before.Mine}}, olderCount)
	msg.GetProtocolMessage().GetPeerDataOperationRequestMessage().GetHistorySyncOnDemandRequest().OldestMsgTimestampMS = proto.Int64(before.At.UnixMilli())
	return msg
}

// panelOlderReceipt logs that the main phone got a request, which tells a
// phone that is offline from one that stays silent.
func (a *App) panelOlderReceipt(evt *events.Receipt) {
	if evt.Type == types.ReceiptTypePeerMsg {
		a.Logger.Info("panel_older_reached_phone", "request", evt.MessageIDs)
	}
}

// panelOlder keeps the answer to askOlder. Every other history sync is ignored.
func (a *App) panelOlder(ctx context.Context, evt *events.HistorySync) {
	a.mu.Lock()
	svc, router := a.WA, a.Router
	a.mu.Unlock()
	a.Logger.Info("history_sync", "type", evt.Data.GetSyncType().String(), "chats", len(evt.Data.GetConversations()), "request", evt.Notification.GetPeerDataRequestSessionID())
	if a.panel == nil || svc == nil || evt.Data.GetSyncType() != waHistorySync.HistorySync_ON_DEMAND {
		return
	}
	client := svc.Client()
	if client == nil {
		return
	}
	for _, conv := range evt.Data.GetConversations() {
		jid, err := types.ParseJID(conv.GetID())
		if err != nil {
			a.Logger.Warn("panel_older_bad_chat", "err", err)
			continue
		}
		list := olderMessages(client, jid, conv.GetMessages(), a.normalizeOptions(router))
		known, err := a.panel.HeardOlder(ctx, jid.ToNonAD().String(), list)
		if !known && err == nil && jid.Server == types.HiddenUserServer {
			// The phone may name a private chat by its other address.
			if pn, lookupErr := client.Store.LIDs.GetPNForLID(ctx, jid); lookupErr == nil && !pn.IsEmpty() {
				known, err = a.panel.HeardOlder(ctx, pn.ToNonAD().String(), list)
			}
		}
		if err != nil {
			a.Logger.Warn("panel_older_not_kept", "err", err)
		}
		a.Logger.Info("panel_older_received", "messages", len(conv.GetMessages()), "readable", len(list), "known_chat", known, "end", conv.GetEndOfHistoryTransferType().String())
	}
}

// olderMessages reads one chat of a history sync, newest first, hiding the
// same things as a message that arrives now.
func olderMessages(client *whatsmeow.Client, chat types.JID, found []*waHistorySync.HistorySyncMsg, opts ingest.NormalizeOptions) []panel.ChatMessage {
	opts.KeepFromMe = true
	out := []panel.ChatMessage{}
	for _, f := range found {
		evt, err := client.ParseWebMessage(chat, f.GetMessage())
		if err != nil || evt.Message == nil {
			continue // a notice such as "joined the group" has no message
		}
		env, decision, _ := ingest.Normalize(evt, opts)
		if decision != ingest.DecisionNext || env.Kind != ingest.KindMessage || env.MessageID == "" {
			continue
		}
		m := heardMessage(env, evt.Message)
		if m.Kind == "" && m.Text == "" {
			continue
		}
		out = append(out, m)
	}
	slices.SortStableFunc(out, func(x, y panel.ChatMessage) int { return y.At.Compare(x.At) })
	return out
}
