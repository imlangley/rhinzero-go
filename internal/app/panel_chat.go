package app

import (
	"context"
	"fmt"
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

// panelHistory keeps one part of the history the phone sends after the bot is
// linked. It may arrive before the commands are ready, which decide what to hide.
func (a *App) panelHistory(ctx context.Context, evt *events.HistorySync) {
	var svc *wa.Service
	var router *dispatch.Router
	for {
		a.mu.Lock()
		svc, router = a.WA, a.Router
		a.mu.Unlock()
		if svc != nil && router != nil {
			break
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return
		}
	}
	client := svc.Client()
	if a.panel == nil || client == nil {
		return
	}
	got, kept := 0, 0
	for _, conv := range evt.Data.GetConversations() {
		jid, err := types.ParseJID(conv.GetID())
		if err != nil {
			a.Logger.Warn("panel_history_bad_chat", "err", err)
			continue
		}
		switch jid.Server {
		case types.GroupServer, types.DefaultUserServer:
		case types.HiddenUserServer: // private chats are kept under the phone number
			if pn, err := types.ParseJID(conv.GetPnJID()); err == nil && pn.Server == types.DefaultUserServer {
				jid = pn
			} else if pn, err := client.Store.LIDs.GetPNForLID(ctx, jid); err == nil && !pn.IsEmpty() {
				jid = pn
			}
		default:
			continue
		}
		n, err := a.panel.HeardHistory(ctx, jid.ToNonAD().String(), historyMessages(client, jid, conv.GetMessages(), a.normalizeOptions(router)))
		if err != nil {
			a.Logger.Warn("panel_history_not_kept", "err", err)
		}
		got, kept = got+len(conv.GetMessages()), kept+n
	}
	a.Logger.Info("panel_history", "type", evt.Data.GetSyncType().String(), "progress", evt.Data.GetProgress(), "chats", len(evt.Data.GetConversations()), "messages", got, "kept", kept)
}

// historyMessages reads one chat of a history sync, hiding the
// same things as a message that arrives now.
func historyMessages(client *whatsmeow.Client, chat types.JID, found []*waHistorySync.HistorySyncMsg, opts ingest.NormalizeOptions) []panel.ChatMessage {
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
	return out
}
