package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/panel"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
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

func heardMessage(env ingest.Envelope, msg *waE2E.Message) panel.ChatMessage {
	m := panel.ChatMessage{ID: env.MessageID, Sender: env.SenderJID, Name: env.PushName, Mine: env.IsFromMe, At: env.Timestamp}
	if env.IsGroup && env.SenderAddress != "" {
		m.Sender = env.SenderAddress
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
		m.Kind, m.Text = panelContent(msg)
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
	if kind, text := panelContent(o.Message); kind != "" {
		m := panel.ChatMessage{ID: o.Result.ID, Mine: true, Name: "Bot", Kind: kind, Text: text, At: time.Now()}
		if s := wa.SnapshotMessage(o.Message); s.Quote != nil {
			m.Quote = s.Quote.ID
		}
		a.panel.Heard(o.To.ToNonAD().String(), m)
	}
}

// panelContent is the kind and the visible words of a message; "" is chrome
// such as a reaction or a deletion.
func panelContent(msg *waE2E.Message) (kind, text string) {
	s := wa.SnapshotMessage(msg)
	if s == nil {
		return "", ""
	}
	switch s.Kind {
	case "reaction", "protocol", "revoke", "edit", "unknown", "":
		return "", ""
	}
	text = strings.TrimSpace(s.Text + "\n" + s.Caption)
	if text == "" && s.Interactive != nil {
		text = strings.TrimSpace(s.Interactive.Header + "\n" + s.Interactive.Body)
	}
	if text == "" {
		text = s.FileName
	}
	return s.Kind, text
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
