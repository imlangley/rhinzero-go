package panel

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// The chat page shows what reached the bot and answers as the bot. Messages
// live in a file of their own, for as long as the owner chose.

const (
	chatPage       = 60
	chatTextBytes  = 16 << 10
	maxChatMedia   = 16 << 20
	maxChatOpen    = 64 << 20 // a file opened from a chat
	maxChatSend    = 4096     // letters
	previewLetters = 120
	chatsListed    = 200
	maxChatsListed = 5000
	searchHits     = 50
	chatWriteBound = 5 * time.Second
	viewLoggedOnce = 10 * time.Minute
)

// ChatMessage is one message in a chat.
type ChatMessage = store.ChatMessage

// ChatSend is one message the owner sends as the bot.
type ChatSend struct {
	Chat  string
	Text  string
	Media []byte
	Mime  string
	Quote *ChatMessage
}

// HeardOlder keeps messages from the main phone, newest first, that are still
// within the time the owner chose. False means the chat is not known.
func (s *Server) HeardOlder(ctx context.Context, chat string, list []ChatMessage) (bool, error) {
	keep := s.keepFrom(time.Now())
	kept := make([]ChatMessage, 0, len(list))
	for _, m := range list {
		if m.At.Before(keep) {
			continue
		}
		if len(m.Text) > chatTextBytes {
			m.Text = strings.ToValidUTF8(m.Text[:chatTextBytes], "") + "…"
		}
		kept = append(kept, m)
	}
	return s.opts.Chats.AddOlder(ctx, chat, kept)
}

// chatViews remembers which chats a session opened lately.
type chatViews struct {
	mu     sync.Mutex
	viewed map[string]time.Time
}

// Heard keeps one message for the chat page.
func (s *Server) Heard(chat string, m ChatMessage) {
	if len(m.Text) > chatTextBytes {
		m.Text = strings.ToValidUTF8(m.Text[:chatTextBytes], "") + "…"
	}
	ctx, cancel := context.WithTimeout(context.Background(), chatWriteBound)
	defer cancel()
	added, err := s.opts.Chats.Add(ctx, chat, m)
	if err != nil {
		s.opts.Logger.Warn("panel_chat_not_kept", "err", err)
		return
	}
	if added {
		s.hub.publish("chat", map[string]string{"id": s.auth.seal(chat)})
	}
}

// firstView is true when opening key should be logged again: a page that
// refreshes itself is one view, not one per message.
func (c *chatViews) firstView(key string, now time.Time) bool {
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
	Seq   int64  `json:"seq"`
	From  string `json:"from"`
	Mine  bool   `json:"mine"`
	Kind  string `json:"kind"`
	Text  string `json:"text"`
	At    int64  `json:"at"`
	Media bool   `json:"media,omitempty"` // the file can be opened
	// Quote is the ID of the answered message, Reply its words when kept.
	Quote string    `json:"quote,omitempty"`
	Reply *chatLine `json:"reply,omitempty"`
}

func lineOf(m ChatMessage) chatLine {
	line := chatLine{ID: m.ID, Seq: m.Seq, From: cmp.Or(m.Name, maskID(m.Sender)), Mine: m.Mine, Kind: m.Kind, Text: m.Text, Quote: m.Quote, At: m.At.UnixMilli(), Media: len(m.Media) > 0}
	if m.Reply != nil {
		reply := previewOf(*m.Reply)
		line.Reply = &reply
	}
	return line
}

func previewOf(m ChatMessage) chatLine {
	line := lineOf(m)
	if letters := []rune(line.Text); len(letters) > previewLetters {
		line.Text = string(letters[:previewLetters])
	}
	return line
}

func (s *Server) chatRoutes(mux *http.ServeMux) {
	s.get(mux, "/inbox", func(r *http.Request) (any, error) {
		// The list shows the newest words of every chat, so opening it is a view.
		if err := s.viewedOnce(r, "inbox", ""); err != nil {
			return nil, err
		}
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		limit = min(max(limit, chatsListed), maxChatsListed)
		var found []store.ChatSummary
		var err error
		text := strings.TrimSpace(q.Get("text"))
		if text != "" {
			limit = searchHits
			found, err = s.opts.Chats.Search(r.Context(), time.Now(), text, limit)
		} else {
			found, err = s.opts.Chats.Chats(r.Context(), time.Now(), limit)
		}
		if err != nil {
			return nil, err
		}
		_, _ = s.groupList(r.Context()) // names only; the list works without them
		names, out := map[string]string{}, make([]chatView, 0, len(found))
		for _, c := range found {
			name, known := names[c.Chat]
			if !known {
				name = s.chatTitle(r.Context(), c.Chat)
				names[c.Chat] = name
			}
			last := previewOf(c.Last)
			if text != "" {
				last.Text = around(c.Last.Text, text)
			}
			out = append(out, chatView{ID: s.auth.seal(c.Chat), Name: name, Detail: maskID(c.Chat), Group: strings.HasSuffix(c.Chat, "@g.us"), Unread: c.Unread, At: last.At, Last: last})
		}
		return map[string]any{"list": out, "more": len(found) == limit, "days": s.chatDays()}, nil
	})
	s.get(mux, "/inbox/{id}", func(r *http.Request) (any, error) {
		jid, err := s.chatID(r)
		if err != nil {
			return nil, err
		}
		if err := s.viewedOnce(r, "chat", jid); err != nil {
			return nil, err
		}
		before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
		found, err := s.opts.Chats.Page(r.Context(), jid, time.Now(), before, chatPage)
		if err != nil {
			return nil, err
		}
		if before == 0 {
			if err := s.opts.Chats.Read(r.Context(), jid); err != nil {
				return nil, err
			}
		}
		lines := []chatLine{}
		for _, m := range found {
			lines = append(lines, lineOf(m))
		}
		_, _ = s.groupList(r.Context())
		return map[string]any{"name": s.chatTitle(r.Context(), jid), "detail": maskID(jid), "group": strings.HasSuffix(jid, "@g.us"), "messages": lines, "more": len(found) == chatPage}, nil
	})
	mux.HandleFunc("GET /api/v1/inbox/{id}/media/{message}", func(w http.ResponseWriter, r *http.Request) {
		// WhatsApp may be slow to hand over a big file.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(changeTimeout + writeDeadline))
		data, err := s.chatMedia(r)
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		kind, inline := safeMime(data)
		w.Header().Set("Content-Type", kind)
		if !inline {
			w.Header().Set("Content-Disposition", "attachment")
		}
		_, _ = w.Write(data)
	})
	s.change(mux, "POST /inbox/{id}", "chat.send", s.sendChat)
	s.change(mux, "POST /inbox/{id}/older", "chat.older", func(r *http.Request) (any, error) {
		jid, err := s.chatID(r)
		if err != nil {
			return nil, err
		}
		noteOf(r).target = jid
		rt := s.runtime.Load()
		if rt == nil || rt.Older == nil {
			return nil, errOffline
		}
		first, err := s.opts.Chats.Oldest(r.Context(), jid)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, notFound("Belum ada pesan di chat ini.")
		}
		if err != nil {
			return nil, err
		}
		return true, rt.Older(r.Context(), jid, *first)
	})
	s.change(mux, "DELETE /inbox/{id}", "chat.forget", func(r *http.Request) (any, error) {
		jid, err := s.chatID(r)
		if err != nil {
			return nil, err
		}
		noteOf(r).target = jid
		if err := s.opts.Chats.Forget(r.Context(), jid); err != nil {
			return nil, err
		}
		s.hub.publish("chat", map[string]string{"id": r.PathValue("id")})
		return true, nil
	})
}

// around cuts text to a piece that holds the words found.
func around(text, found string) string {
	letters := []rune(text)
	at := strings.Index(strings.ToLower(text), strings.ToLower(found))
	if at < 0 || at > len(text) || len(letters) <= previewLetters {
		at = 0
	}
	from := max(utf8.RuneCountInString(text[:at])-20, 0)
	from = min(from, len(letters))
	piece := string(letters[from:min(from+previewLetters, len(letters))])
	if from > 0 {
		return "…" + piece
	}
	return piece
}

// safeMime names the type by its bytes. Only types that cannot run anything
// open in the page; every other file is a download.
func safeMime(data []byte) (kind string, inline bool) {
	switch kind = http.DetectContentType(data); kind {
	case "image/jpeg", "image/png", "image/webp", "image/gif", "video/mp4", "video/webm", "audio/mpeg", "audio/wave":
		return kind, true
	case "application/ogg":
		return "audio/ogg", true
	}
	return "application/octet-stream", false
}

// chatMedia fetches the file of one message from WhatsApp; the panel keeps no copy.
func (s *Server) chatMedia(r *http.Request) ([]byte, error) {
	jid, err := s.chatID(r)
	if err != nil {
		return nil, err
	}
	if err := s.viewedOnce(r, "chat", jid); err != nil {
		return nil, err
	}
	m, err := s.opts.Chats.Message(r.Context(), jid, time.Now(), r.PathValue("message"))
	if errors.Is(err, sql.ErrNoRows) || (err == nil && len(m.Media) == 0) {
		return nil, notFound("File itu tidak ada.")
	}
	if err != nil {
		return nil, err
	}
	d, err := s.deps()
	if err != nil {
		return nil, err
	}
	if d.DownloadMedia == nil {
		return nil, errOffline
	}
	var msg waE2E.Message
	if err := proto.Unmarshal(m.Media, &msg); err != nil {
		return nil, fmt.Errorf("panel: chat media: %w", err)
	}
	info := ingest.MediaInfoOf(&msg)
	if info.Size > maxChatOpen {
		return nil, tooBig(maxChatOpen)
	}
	ctx, release, err := media.AcquirePayload(r.Context())
	if err != nil {
		return nil, err
	}
	defer release()
	data, _, err := d.DownloadMedia(ctx, ingest.Envelope{ChatJID: jid, MessageID: m.ID, Raw: &msg, Media: info})
	if errors.Is(err, commands.ErrMediaUnavailable) {
		return nil, notFound("File ini sudah dihapus dari WhatsApp.")
	}
	return data, err
}

// chatDays is how long messages are kept, 0 for ever.
func (s *Server) chatDays() int {
	if s.opts.Config == nil {
		return config.DefaultChatDays
	}
	return s.opts.Config.Snapshot().Cfg.KeepChatDays()
}

func (s *Server) purgeChats(ctx context.Context, now time.Time) error {
	return s.opts.Chats.Purge(ctx, now, s.keepFrom(now))
}

// keepFrom is the oldest time still kept, zero for ever.
func (s *Server) keepFrom(now time.Time) time.Time {
	if days := s.chatDays(); days > 0 {
		return now.AddDate(0, 0, -days)
	}
	return time.Time{}
}

// viewedOnce logs a view, again only after viewLoggedOnce.
func (s *Server) viewedOnce(r *http.Request, what, jid string) error {
	key := sessionOf(r).TokenHash + what + jid
	if !s.views.firstView(key, time.Now()) {
		return nil
	}
	err := s.viewed(r, what, jid)
	if err != nil {
		s.views.forgetView(key)
	}
	return err
}

func (c *chatViews) forgetView(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.viewed, key)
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
			msg.Quote, err = s.opts.Chats.Message(r.Context(), jid, time.Now(), string(data))
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return msg, err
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
