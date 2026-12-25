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

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestChatHistoryPagesFilesAndForgetting(t *testing.T) {
	c := newPanel(t, withConfig(t)).signIn()
	file, dead := []byte("\x89PNG\r\n\x1a\n"), error(nil)
	attachDeps(t, c, func(d *commands.Deps) {
		d.DownloadMedia = func(_ context.Context, env ingest.Envelope) ([]byte, string, error) {
			if env.Raw.GetImageMessage().GetDirectPath() != "/v/a" {
				t.Errorf("asked for %+v", env.Raw)
			}
			return file, "text/html", dead
		}
	})
	note, err := proto.Marshal(&waE2E.Message{ImageMessage: &waE2E.ImageMessage{DirectPath: proto.String("/v/a")}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := range chatPage + 5 {
		c.s.Heard(testJID, ChatMessage{ID: fmt.Sprint("m", i), Name: "Sari", Kind: "text", Text: fmt.Sprint("pesan ", i), At: now})
	}
	c.s.Heard(testJID, ChatMessage{ID: "pic", Name: "Sari", Kind: "image", Media: note, Quote: "m0", At: now})
	path := "/api/v1/inbox/" + c.s.auth.seal(testJID)
	var got struct {
		Messages []chatLine
		More     bool
	}
	c.call("GET", path, "", &got, nil)
	last := got.Messages[len(got.Messages)-1]
	if len(got.Messages) != chatPage || !got.More || last.ID != "pic" || !last.Media || last.Reply == nil || last.Reply.Text != "pesan 0" {
		t.Fatalf("newest page = %d, more %v, last %+v", len(got.Messages), got.More, last)
	}
	c.call("GET", fmt.Sprint(path, "?before=", got.Messages[0].Seq), "", &got, nil)
	if len(got.Messages) != 6 || got.More || got.Messages[0].ID != "m0" {
		t.Fatalf("older page = %d, more %v", len(got.Messages), got.More)
	}
	var found struct {
		List []chatView
		Days int
	}
	if c.call("GET", "/api/v1/inbox?text=pesan+12", "", &found, nil); len(found.List) != 1 || found.List[0].Last.ID != "m12" || found.Days != config.DefaultChatDays {
		t.Fatalf("search = %+v", found)
	}

	res := c.request("GET", path+"/media/pic", "", nil)
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/png" || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Content-Disposition") != "" {
		t.Fatalf("picture = %d %v", res.StatusCode, res.Header)
	}
	file = []byte("<html><script>alert(1)</script>")
	if res := c.request("GET", path+"/media/pic", "", nil); res.Header.Get("Content-Type") != "application/octet-stream" || res.Header.Get("Content-Disposition") != "attachment" {
		t.Fatalf("a page opens in the panel: %v", res.Header)
	}
	dead = commands.ErrMediaUnavailable
	for _, id := range []string{"pic", "m1", "nope"} {
		if res := c.request("GET", path+"/media/"+id, "", nil); res.StatusCode != 404 {
			t.Fatalf("%s = %d", id, res.StatusCode)
		}
	}

	c.s.Heard(testJID, ChatMessage{ID: "ancient", Kind: "text", Text: "x", At: now.AddDate(0, 0, -91)})
	if err := c.s.purgeChats(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if _, err := c.s.opts.Chats.Message(t.Context(), testJID, now, "ancient"); err == nil {
		t.Fatal("a message from 91 days ago is still kept")
	}
	if code, _ := c.call("POST", path+"/older", "", nil, nil); code != 503 {
		t.Fatalf("asked a phone that is not there: %d", code)
	}
	rt := *c.s.runtime.Load()
	rt.Older = func(ctx context.Context, chat string, before ChatMessage) error {
		if chat != testJID || before.ID != "m0" {
			t.Errorf("asked %s before %s", chat, before.ID)
		}
		_, err := c.s.HeardOlder(ctx, chat, []ChatMessage{{ID: "p1", Kind: "text", At: now.AddDate(0, 0, -1)}, {ID: "p0", Kind: "text", At: now.AddDate(0, 0, -91)}})
		return err
	}
	c.s.Attach(rt)
	if code, e := c.call("POST", path+"/older", "", nil, nil); code != 200 {
		t.Fatalf("older = %d %s", code, e)
	}
	if c.call("GET", path+"?before=1", "", &got, nil); len(got.Messages) != 1 || got.Messages[0].ID != "p1" {
		t.Fatalf("from the phone = %+v", got.Messages)
	}
	if code, e := c.call("DELETE", path, "", nil, nil); code != 200 {
		t.Fatalf("forget = %d %s", code, e)
	}
	if c.call("GET", path, "", &got, nil); len(got.Messages) != 0 {
		t.Fatalf("%d messages left", len(got.Messages))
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

	var inbox struct{ List []chatView }
	code, e := c.call("GET", "/api/v1/inbox", "", &inbox, nil)
	if chats := inbox.List; code != 200 || len(chats) != 1 || chats[0].Unread != 1 || chats[0].Last.Text != "halo bot" {
		t.Fatalf("inbox = %d %s %+v", code, e, chats)
	}
	path := "/api/v1/inbox/" + inbox.List[0].ID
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
