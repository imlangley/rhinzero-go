package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// fakeSender records what would leave for WhatsApp.
type fakeSender struct {
	commands.MediaMessenger
	mu      sync.Mutex
	sent    map[string]*waE2E.Message
	uploads int
}

func (f *fakeSender) ReplyText(context.Context, string, string, string, string) error { return nil }
func (f *fakeSender) React(context.Context, string, string, string) error             { return nil }
func (f *fakeSender) RevokeMessage(context.Context, string, string, string) error     { return nil }
func (f *fakeSender) Send(_ context.Context, chat string, msg *waE2E.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent[chat] = msg
	return nil
}

func (f *fakeSender) prepare(_ context.Context, _, mime, _ string, data []byte) (*waE2E.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads++
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: &mime, FileLength: proto.Uint64(uint64(len(data)))}}, nil
}

func withBroadcasts(t *testing.T, f *fakeSender) func(*commands.Deps) {
	return func(d *commands.Deps) {
		withWhatsApp(&fakeWhatsApp{})(d)
		d.Media, d.PrepareMedia = f, f.prepare
		if err := commands.RegisterBroadcastCommands(dispatch.NewRegistry(), d); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBroadcastFromThePanel(t *testing.T) {
	c := newPanel(t, withConfig(t)).signIn()
	f := &fakeSender{sent: map[string]*waE2E.Message{}}
	attachDeps(t, c, withBroadcasts(t, f))
	a, b := c.s.auth.seal(testGroup), c.s.auth.seal(otherGroup)

	var pic bytes.Buffer
	if err := png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	upload := func(body string, out any) int {
		form := "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"x\"\r\n\r\n" + body + "\r\n--b--\r\n"
		code, _ := c.call("POST", "/api/v1/broadcast-media", form, out, func(r *http.Request) { r.Header.Set("Content-Type", "multipart/form-data; boundary=b") })
		return code
	}
	var file struct{ ID string }
	if code := upload("<html>", nil); code != 400 {
		t.Fatalf("page as picture = %d", code)
	}
	if code := upload(pic.String(), &file); code != 200 {
		t.Fatalf("picture = %d", code)
	}
	body := func(media string, targets ...string) string {
		raw, err := json.Marshal(map[string]any{"text": "Halo @628123456789", "media": media, "targets": targets})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if code, e := c.call("POST", "/api/v1/broadcasts/preview", body(file.ID), nil, nil); code != 200 {
		t.Fatalf("preview = %d %s", code, e)
	}
	if f.sent[ownerJID] == nil || len(f.sent) != 1 {
		t.Fatalf("preview went to %v", f.sent)
	}
	for name, bad := range map[string]string{"no group": body(""), "unknown group": body("", c.s.auth.seal("120363999@g.us")), "raw id": body("", testGroup), "lost file": body("x", a)} {
		if code, _ := c.call("POST", "/api/v1/broadcasts", bad, nil, nil); code != 400 {
			t.Fatalf("%s = %d", name, code)
		}
	}
	var started struct{ ID string }
	if code, e := c.call("POST", "/api/v1/broadcasts", body(file.ID, a, b, a), &started, nil); code != 200 {
		t.Fatalf("send = %d %s", code, e)
	}
	if code, e := c.call("POST", "/api/v1/broadcasts", body("", a), nil, nil); code != 409 || e != "busy" {
		t.Fatalf("second broadcast = %d %s", code, e)
	}
	var run runView
	for deadline := time.Now().Add(15 * time.Second); run.FinishedAt == 0; time.Sleep(50 * time.Millisecond) {
		if c.call("GET", "/api/v1/broadcasts/"+started.ID, "", &run, nil); time.Now().After(deadline) {
			t.Fatalf("still running: %+v", run)
		}
	}
	if run.Status != store.BroadcastDone || run.Sent != 2 || run.Total != 2 || run.Kind != "image" || len(run.Targets) != 2 {
		t.Fatalf("run = %+v", run)
	}
	if f.uploads != 2 { // one for the preview, one for both groups
		t.Fatalf("%d uploads", f.uploads)
	}
	if ci := f.sent[testGroup].GetImageMessage().GetContextInfo(); len(ci.GetMentionedJID()) != 0 {
		t.Fatalf("a broadcast tags %v", ci.GetMentionedJID())
	}
	var page struct {
		Runs        []runView
		Used, Limit int
	}
	if c.call("GET", "/api/v1/broadcasts", "", &page, nil); page.Used != 2 || page.Limit != 80 || len(page.Runs) != 1 {
		t.Fatalf("page = %+v", page)
	}
	if code, _ := c.call("POST", "/api/v1/broadcasts/"+started.ID+"/stop", "", nil, nil); code != 404 {
		t.Fatalf("stop after the end = %d", code)
	}
	c.s.background("wait", time.Second, func(context.Context) {})
	c.s.wg.Wait()
	if left, err := os.ReadDir(filepath.Join(c.s.opts.Root, ".tmp")); err != nil || len(left) != 0 {
		t.Fatalf("left behind: %v, %v", left, err)
	}
}

type fakeSession struct {
	err  error
	code string
	qr   string
	n    int
}

func (f *fakeSession) Reconnect() error { f.n++; return f.err }
func (f *fakeSession) Pairing() (code, qr string, waiting bool) {
	return f.code, f.qr, true
}
func (f *fakeSession) PairCode(context.Context) error { return f.err }

func TestReconnectPairingAndRestart(t *testing.T) {
	ses := &fakeSession{code: "ABCD-EFGH", qr: "teks-qr-rahasia"}
	restarts := make(chan struct{}, 5)
	c := newPanel(t, func(o *Options) {
		o.Session = func() Session { return ses }
		o.Restart = func() { restarts <- struct{}{} }
	}).signIn()
	attachDeps(t, c, func(d *commands.Deps) { d.BotJID = botJID })
	var page struct {
		Number, Code string
		QR           bool
	}
	if c.call("GET", "/api/v1/whatsapp", "", &page, nil); page.Code != "ABCD-EFGH" || !page.QR || page.Number != maskID(botJID) {
		t.Fatalf("page = %+v", page)
	}
	if res := c.request("GET", "/api/v1/whatsapp/qr", "", nil); res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("qr = %d %q", res.StatusCode, res.Header.Get("Cache-Control"))
	}
	ses.qr = ""
	if res := c.request("GET", "/api/v1/whatsapp/qr", "", nil); res.StatusCode != 404 {
		t.Fatalf("no qr = %d", res.StatusCode)
	}
	for _, tt := range []struct {
		err  error
		code int
	}{{nil, 200}, {wa.ErrNotReconnectable, 409}, {context.Canceled, 502}} {
		ses.err = tt.err
		if code, _ := c.call("POST", "/api/v1/whatsapp/reconnect", "", nil, nil); code != tt.code {
			t.Fatalf("reconnect with %v = %d", tt.err, code)
		}
		if code, _ := c.call("POST", "/api/v1/whatsapp/code", "", nil, nil); code != tt.code {
			t.Fatalf("link code with %v = %d", tt.err, code)
		}
	}
	for i, want := range []int{200, 200, 409} {
		if code, _ := c.call("POST", "/api/v1/restart", "", nil, nil); code != want {
			t.Fatalf("restart %d = %d, want %d", i+1, code, want)
		}
	}
	time.Sleep(restartDelay + 300*time.Millisecond)
	if len(restarts) != 2 {
		t.Fatalf("%d restarts, want 2", len(restarts))
	}
}
