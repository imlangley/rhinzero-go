package panel

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/wa"
)

// The chat page shows what reached the bot lately and answers as the bot.
// Messages live in memory only: nothing here is written to disk, and a restart
// forgets it.

const (
	chatsKept      = 200
	chatMessages   = 60
	chatTextBytes  = 2000
	maxChatMedia   = 16 << 20
	maxChatSend    = 4096 // letters
	previewLetters = 120
	viewLoggedOnce = 10 * time.Minute
)

// ChatMessage is one message in the recent chats.
type ChatMessage struct {
	ID     string
	Sender string // as WhatsApp addressed it, for a quote
	Name   string
	Mine   bool
	Kind   string // text, image, video, view_once, hidden and so on
	Text   string
	Quote  string // ID of the message this one answers
	At     time.Time
}

// ChatSend is one message the owner sends as the bot.
type ChatSend struct {
	Chat  string
	Text  string
	Media []byte
	Mime  string
	Quote *ChatMessage
}

type recentChat struct {
	list   []ChatMessage
	unread int
}

type recentChats struct {
	mu     sync.Mutex
	chats  map[string]*recentChat
	viewed map[string]time.Time
}

// Heard keeps one message for the chat page.
func (s *Server) Heard(chat string, m ChatMessage) {
	if len(m.Text) > chatTextBytes {
		m.Text = strings.ToValidUTF8(m.Text[:chatTextBytes], "") + "…"
	}
	if s.recent.add(chat, m) {
		s.hub.publish("chat", map[string]string{"id": s.auth.seal(chat)})
	}
}

func (c *recentChats) add(chat string, m ChatMessage) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	one := c.chats[chat]
	if one == nil {
		if c.chats == nil {
			c.chats = map[string]*recentChat{}
		}
		if len(c.chats) >= chatsKept {
			c.dropOldest()
		}
		one = &recentChat{}
		c.chats[chat] = one
	}
	if slices.ContainsFunc(one.list, func(have ChatMessage) bool { return have.ID == m.ID }) {
		return false // WhatsApp delivered it again
	}
	if len(one.list) >= chatMessages {
		one.list = slices.Delete(one.list, 0, len(one.list)-chatMessages+1)
	}
	one.list = append(one.list, m)
	if m.Mine {
		one.unread = 0
	} else {
		one.unread++
	}
	return true
}

func (c *recentChats) dropOldest() {
	oldest, at := "", time.Time{}
	for jid, one := range c.chats {
		if last := one.list[len(one.list)-1].At; oldest == "" || last.Before(at) {
			oldest, at = jid, last
		}
	}
	delete(c.chats, oldest)
}

func (c *recentChats) messages(chat string) []ChatMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	if one := c.chats[chat]; one != nil {
		one.unread = 0
		return slices.Clone(one.list)
	}
	return nil
}

// firstView is true when opening key should be logged again: a page that
// refreshes itself is one view, not one per message.
func (c *recentChats) firstView(key string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.viewed[key]) < viewLoggedOnce {
		return false
	}
	if c.viewed == nil || len(c.viewed) > 1000 {
		c.viewed = map[string]time.Time{}
	}
	c.viewed[key] = now
	return true
}

type chatView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Detail string `json:"detail"`
	Group  bool   `json:"group"`
	Unread int    `json:"unread"`
	At     int64  `json:"at"`
	// The newest message, cut to one line.
	Last chatLine `json:"last"`
}

type chatLine struct {
	ID    string `json:"id"`
	From  string `json:"from"`
	Mine  bool   `json:"mine"`
	Kind  string `json:"kind"`
	Text  string `json:"text"`
	Quote string `json:"quote,omitempty"`
	At    int64  `json:"at"`
}

func lineOf(m ChatMessage) chatLine {
	return chatLine{ID: m.ID, From: cmp.Or(m.Name, maskID(m.Sender)), Mine: m.Mine, Kind: m.Kind, Text: m.Text, Quote: m.Quote, At: m.At.UnixMilli()}
}

func (s *Server) chatRoutes(mux *http.ServeMux) {
	s.get(mux, "/inbox", func(r *http.Request) (any, error) {
		// The list shows the newest words of every chat, so opening it is a view.
		if err := s.viewedOnce(r, "inbox", ""); err != nil {
			return nil, err
		}
		_, _ = s.groupList(r.Context()) // names only; the list works without them
		return s.recentList(r.Context()), nil
	})
	s.get(mux, "/inbox/{id}", func(r *http.Request) (any, error) {
		jid, err := s.chatID(r)
		if err != nil {
			return nil, err
		}
		if err := s.viewedOnce(r, "chat", jid); err != nil {
			return nil, err
		}
		lines := []chatLine{}
		for _, m := range s.recent.messages(jid) {
			lines = append(lines, lineOf(m))
		}
		_, _ = s.groupList(r.Context())
		return map[string]any{"name": s.chatTitle(r.Context(), jid), "detail": maskID(jid), "group": strings.HasSuffix(jid, "@g.us"), "messages": lines}, nil
	})
	s.change(mux, "POST /inbox/{id}", "chat.send", s.sendChat)
}

// viewedOnce logs a view, again only after viewLoggedOnce.
func (s *Server) viewedOnce(r *http.Request, what, jid string) error {
	key := sessionOf(r).TokenHash + what + jid
	if !s.recent.firstView(key, time.Now()) {
		return nil
	}
	err := s.viewed(r, what, jid)
	if err != nil {
		s.recent.forgetView(key)
	}
	return err
}

func (c *recentChats) forgetView(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.viewed, key)
}

func (s *Server) recentList(ctx context.Context) []chatView {
	s.recent.mu.Lock()
	out := make([]chatView, 0, len(s.recent.chats))
	jids := make([]string, 0, len(s.recent.chats))
	for jid, one := range s.recent.chats {
		jids = append(jids, jid)
		last := lineOf(one.list[len(one.list)-1])
		if letters := []rune(last.Text); len(letters) > previewLetters {
			last.Text = string(letters[:previewLetters])
		}
		out = append(out, chatView{ID: s.auth.seal(jid), Detail: maskID(jid), Group: strings.HasSuffix(jid, "@g.us"), Unread: one.unread, At: last.At, Last: last})
	}
	s.recent.mu.Unlock()
	for i, jid := range jids {
		out[i].Name = s.chatTitle(ctx, jid)
	}
	slices.SortFunc(out, func(a, b chatView) int { return cmp.Compare(b.At, a.At) })
	return out
}

// chatTitle is the group name or the name of the person, "" when unknown.
func (s *Server) chatTitle(ctx context.Context, jid string) string {
	if strings.HasSuffix(jid, "@g.us") {
		return s.groupName(jid)
	}
	if p, err := s.opts.DB.GetProfile(ctx, jid); err == nil && p != nil {
		return p.PushName
	}
	return ""
}

func (s *Server) chatID(r *http.Request) (string, error) {
	jid, ok := s.auth.open(r.PathValue("id"))
	if !ok || (!strings.HasSuffix(jid, "@g.us") && !strings.HasSuffix(jid, "@s.whatsapp.net") && !strings.HasSuffix(jid, "@lid")) {
		return "", notFound("Chat itu tidak ditemukan.")
	}
	return jid, nil
}

// sendChat sends one message to one chat. It is never sent a second time by
// itself: a send without a clear answer is reported as such.
func (s *Server) sendChat(r *http.Request) (any, error) {
	jid, err := s.chatID(r)
	if err != nil {
		return nil, err
	}
	rt := s.runtime.Load()
	if rt == nil || rt.Send == nil {
		return nil, errOffline
	}
	msg, err := s.readChatSend(r, jid)
	if err != nil {
		return nil, err
	}
	n := noteOf(r)
	n.target, n.after = jid, "teks"
	if len(msg.Media) > 0 {
		n.after = msg.Mime
		_, release, err := media.AcquirePayload(r.Context())
		if err != nil {
			return nil, err
		}
		defer release()
	}
	if err = rt.Send(r.Context(), msg); err == nil {
		return true, nil
	}
	s.opts.Logger.Warn("panel_chat_send_failed", "err", err)
	if wa.IsSendAmbiguous(err) {
		return nil, &apiError{status: 502, code: "unsure", message: "Belum pasti terkirim. Cek dulu di WhatsApp sebelum mengirim lagi.", unknown: true}
	}
	if asAPIError(err) != nil {
		return nil, err
	}
	return nil, &apiError{status: 502, code: "whatsapp_refused", message: "WhatsApp menolak pesan ini. Rinciannya ada di Log."}
}

// readChatSend reads the form: text, quote and file, each at most once.
func (s *Server) readChatSend(r *http.Request, jid string) (ChatSend, error) {
	msg := ChatSend{Chat: jid}
	form, err := r.MultipartReader()
	if err != nil {
		return msg, badRequest("Tulis pesannya dulu.")
	}
	for {
		part, err := form.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return msg, badRequest("Pesan tidak sampai utuh. Coba lagi.")
		}
		limit := int64(maxChatSend * utf8.UTFMax)
		if part.FormName() == "file" {
			limit = maxChatMedia
		}
		data, err := io.ReadAll(io.LimitReader(part, limit+1))
		if err != nil {
			return msg, badRequest("Pesan tidak sampai utuh. Coba lagi.")
		}
		if int64(len(data)) > limit {
			return msg, tooBig(limit)
		}
		switch part.FormName() {
		case "text":
			msg.Text = strings.TrimSpace(string(data))
		case "quote":
			for _, m := range s.recent.messages(jid) {
				if m.ID == string(data) {
					msg.Quote = &m
				}
			}
			if msg.Quote == nil {
				return msg, conflict("quote_gone", "Pesan yang dibalas sudah tidak ada di panel. Kirim tanpa membalasnya.")
			}
		case "file":
			if msg.Media, msg.Mime = data, broadcastMime(data[:min(len(data), 512)]); msg.Mime == "" {
				return msg, badRequest("Pilih gambar JPG atau PNG, atau video MP4.")
			}
		}
	}
	if msg.Text == "" && len(msg.Media) == 0 {
		return msg, badRequest("Tulis pesannya dulu.")
	}
	if !utf8.ValidString(msg.Text) || utf8.RuneCountInString(msg.Text) > maxChatSend {
		return msg, badRequest("Pesannya paling panjang 4.096 huruf.")
	}
	return msg, nil
}
