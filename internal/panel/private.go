package panel

import (
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/diagnostics"
	"github.com/imlangley/rhinzero-go/internal/observability"
)

// Everything in this file shows what people wrote. Each read is logged first,
// and nothing is sent when the log cannot be written.

const (
	recordWindow = 24 * time.Hour
	maxRecords   = 200
)

type factView struct {
	Chat  string `json:"chat"`
	Key   string `json:"key"`
	Value string `json:"value"`
	At    int64  `json:"at"`
}

type reminderView struct {
	ID     string `json:"id"`
	Text   string `json:"text"`
	Due    int64  `json:"due"`
	Status string `json:"status"`
	Chat   string `json:"chat"`
	Repeat bool   `json:"repeat"`
}

type messageView struct {
	ID   int64  `json:"id"`
	Role string `json:"role"`
	From string `json:"from,omitempty"`
	Text string `json:"text"`
	At   int64  `json:"at"`
}

type recordView struct {
	At        time.Time `json:"at"`
	Type      string    `json:"type"`
	Command   string    `json:"command,omitempty"`
	Text      string    `json:"text,omitempty"`
	Quote     string    `json:"quote,omitempty"`
	Outcome   string    `json:"outcome,omitempty"`
	Error     string    `json:"error,omitempty"`
	Truncated bool      `json:"truncated,omitempty"`
}

func (s *Server) privateRoutes(mux *http.ServeMux) {
	db := s.opts.DB
	s.get(mux, "/users/{id}/facts", func(r *http.Request) (any, error) {
		jid, err := s.userID(r)
		if err != nil {
			return nil, err
		}
		if err := s.viewed(r, "memory", jid); err != nil {
			return nil, err
		}
		list, err := db.ListFactsOf(r.Context(), jid)
		if err != nil {
			return nil, err
		}
		out := make([]factView, 0, len(list))
		for _, f := range list {
			out = append(out, factView{Chat: s.chatName(f.ChatJID), Key: f.Key, Value: f.Value, At: f.UpdatedAt})
		}
		return out, nil
	})
	s.get(mux, "/users/{id}/reminders", func(r *http.Request) (any, error) {
		jid, err := s.userID(r)
		if err != nil {
			return nil, err
		}
		if err := s.viewed(r, "reminders", jid); err != nil {
			return nil, err
		}
		list, err := db.ListRemindersPage(r.Context(), jid, 100, 0)
		if err != nil {
			return nil, err
		}
		out := make([]reminderView, 0, len(list))
		for _, m := range list {
			out = append(out, reminderView{ID: m.ReminderID, Text: m.Text, Due: m.DueAt, Status: m.Status, Chat: s.chatName(m.ChatJID), Repeat: m.SeriesID != ""})
		}
		return out, nil
	})
	s.get(mux, "/chats/{id}/messages", func(r *http.Request) (any, error) {
		jid, ok := s.auth.open(r.PathValue("id"))
		if !ok || !strings.Contains(jid, "@") {
			return nil, notFound("Chat itu tidak ditemukan.")
		}
		if err := s.viewed(r, "ai_chat", jid); err != nil {
			return nil, err
		}
		list, err := db.ListAIMessages(r.Context(), jid, maxRecords)
		if err != nil {
			return nil, err
		}
		summary, _, err := db.GetAIChatState(r.Context(), jid)
		if err != nil {
			return nil, err
		}
		out := make([]messageView, 0, len(list))
		for _, m := range list {
			v := messageView{ID: m.ID, Role: m.Role, Text: m.Content, At: m.CreatedAt}
			if m.SenderJID != "" && m.SenderJID != jid {
				v.From = maskID(m.SenderJID)
			}
			out = append(out, v)
		}
		return map[string]any{"name": s.chatName(jid), "summary": summary, "messages": out}, nil
	})
	s.get(mux, "/chats/{id}/records", func(r *http.Request) (any, error) {
		jid, ok := s.auth.open(r.PathValue("id"))
		if !ok || !strings.Contains(jid, "@") {
			return nil, notFound("Chat itu tidak ditemukan.")
		}
		if !s.opts.Env.DiagnosticRecording {
			return map[string]any{"enabled": false, "list": []recordView{}}, nil
		}
		if err := s.viewed(r, "records", jid); err != nil {
			return nil, err
		}
		q := diagnostics.Query{Since: time.Now().Add(-recordWindow), Limit: maxRecords}
		if hash := observability.HashSender(jid); strings.HasSuffix(jid, "@g.us") {
			q.Chat = hash
		} else {
			q.Sender = hash
		}
		// A read parses every segment, so only one runs at a time.
		s.recordRead.Lock()
		defer s.recordRead.Unlock()
		res, err := diagnostics.Read(r.Context(), filepath.Join(s.opts.Env.AuthDir, "diagnostics"), q)
		if err != nil {
			return nil, err
		}
		out := make([]recordView, 0, len(res.Events))
		for _, e := range res.Events {
			v := recordView{At: e.Time, Type: e.Type, Command: e.Command, Outcome: e.Outcome, Error: e.Error, Truncated: e.Truncated}
			if c := e.Content; c != nil {
				v.Text = strings.TrimSpace(c.Text + "\n" + c.Caption)
				if c.Quote != nil {
					v.Quote = c.Quote.Text
				}
			}
			out = append(out, v)
		}
		return map[string]any{"enabled": true, "list": out}, nil
	})
}

// chatName names a chat without showing a number.
func (s *Server) chatName(jid string) string {
	if strings.HasSuffix(jid, "@g.us") {
		if name := s.groupName(jid); name != "" {
			return name
		}
		return maskID(jid)
	}
	return "Chat pribadi"
}
