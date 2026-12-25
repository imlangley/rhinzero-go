package panel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
)

func TestRecentChatsStayBounded(t *testing.T) {
	var c recentChats
	now := time.Now()
	for i := range chatsKept + 5 {
		c.add(fmt.Sprint(i, "@g.us"), ChatMessage{ID: "1", At: now.Add(time.Duration(i) * time.Second)})
	}
	if c.chats["0@g.us"] != nil || len(c.chats) != chatsKept {
		t.Fatalf("%d chats, the oldest is still there", len(c.chats))
	}
	last := fmt.Sprint(chatsKept, "@g.us")
	for i := range chatMessages + 5 {
		c.add(last, ChatMessage{ID: fmt.Sprint("m", i)})
	}
	if c.add(last, ChatMessage{ID: "m60"}) {
		t.Fatal("a repeated delivery was kept twice")
	}
	if list := c.messages(last); len(list) != chatMessages || list[0].ID != "m5" {
		t.Fatalf("%d messages from %s", len(list), list[0].ID)
	}
}

func TestChatReadAndAnswer(t *testing.T) {
	c := newPanel(t, nil).signIn()
	var sent []ChatSend
	var fail error
	attachDeps(t, c, nil)
	rt := *c.s.runtime.Load()
	rt.Send = func(_ context.Context, m ChatSend) error { sent = append(sent, m); return fail }
	c.s.Attach(rt)
	c.s.Heard(testJID, ChatMessage{ID: "A1", Sender: testJID, Name: "Sari", Kind: "text", Text: "halo bot", At: time.Now()})

	var chats []chatView
	if code, e := c.call("GET", "/api/v1/inbox", "", &chats, nil); code != 200 || len(chats) != 1 || chats[0].Unread != 1 || chats[0].Last.Text != "halo bot" {
		t.Fatalf("inbox = %d %s %+v", code, e, chats)
	}
	path := "/api/v1/inbox/" + chats[0].ID
	var got struct{ Messages []chatLine }
	for range 3 {
		c.call("GET", path, "", &got, nil)
	}
	if len(got.Messages) != 1 || got.Messages[0].Text != "halo bot" {
		t.Fatalf("chat = %+v", got)
	}
	if list, _ := c.s.opts.DB.ListAudit(t.Context(), store.AuditQuery{Action: "view.chat"}); len(list) != 1 || list[0].Target != testJID {
		t.Fatalf("views logged = %+v", list)
	}

	if list, _ := c.s.opts.DB.ListAudit(t.Context(), store.AuditQuery{Action: "view.inbox"}); len(list) != 1 {
		t.Fatalf("list views logged = %+v", list)
	}

	post := func(path string, fields ...string) (int, string) {
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		for i := 0; i < len(fields); i += 2 {
			if fields[i] == "file" {
				part, _ := form.CreateFormFile("file", "a")
				_, _ = part.Write([]byte(fields[i+1]))
				continue
			}
			_ = form.WriteField(fields[i], fields[i+1])
		}
		_ = form.Close()
		return c.call("POST", path, body.String(), nil, func(r *http.Request) { r.Header.Set("Content-Type", form.FormDataContentType()) })
	}
	if code, e := post(path, "text", " siap ", "quote", "A1"); code != 200 || len(sent) != 1 || sent[0].Text != "siap" || sent[0].Chat != testJID || sent[0].Quote == nil || sent[0].Quote.Text != "halo bot" {
		t.Fatalf("answer = %d %s %+v", code, e, sent)
	}
	if code, _ := post(path, "text", "lihat", "file", "\x89PNG\r\n\x1a\n"); code != 200 || sent[1].Mime != "image/png" {
		t.Fatalf("picture = %d %+v", code, sent)
	}
	for name, fields := range map[string][]string{"empty": {"text", "  "}, "too long": {"text", strings.Repeat("a", maxChatSend+1)}, "bad file": {"file", "MZ program"}, "no such quote": {"text", "a", "quote", "ZZ"}} {
		if code, _ := post(path, fields...); code/100 != 4 || len(sent) != 2 {
			t.Fatalf("%s = %d, %d sent", name, code, len(sent))
		}
	}
	if code, _ := post("/api/v1/inbox/"+c.s.auth.seal("status@broadcast"), "text", "a"); code != 404 {
		t.Fatalf("status chat = %d", code)
	}
	for _, tt := range []struct {
		err  error
		code string
	}{{&wa.SendAmbiguousError{Err: whatsmeow.ErrNotConnected}, "unsure"}, {whatsmeow.ErrNotConnected, "whatsapp_offline"}, {errors.New("x"), "whatsapp_refused"}} {
		fail = tt.err
		if _, code := post(path, "text", "a"); code != tt.code {
			t.Fatalf("%v = %s", tt.err, code)
		}
	}
	list, _ := c.s.opts.DB.ListAudit(t.Context(), store.AuditQuery{Action: "chat.send"})
	for _, e := range list {
		if strings.Contains(e.Before+e.After, "siap") {
			t.Fatalf("the log holds the message: %+v", e)
		}
	}
}
