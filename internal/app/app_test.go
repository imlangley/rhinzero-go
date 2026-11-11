package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// testEnv builds a hermetic Env: temp auth dir, random port, pairing off-path.
func testEnv(t *testing.T) config.Env {
	t.Helper()
	env := config.LoadEnv(func(string) (string, bool) { return "", false })
	env.AuthDir = t.TempDir()
	env.WAPhoneNumber = "628123456789"
	env.HealthReadinessCacheTTL = time.Second
	return env
}

// getJSON performs one GET and decodes the body; returns the status code.
func getJSON(t *testing.T, url string, out any) int {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("decode %s: %v", url, err)
		}
	}
	return resp.StatusCode
}

// TestHermeticLifecycle boots an App headless on a random port, probes all
// three endpoints, shuts down, and asserts the exact shutdown step order.
func TestHermeticLifecycle(t *testing.T) {
	env := testEnv(t)
	a := New(Options{
		Env:          env,
		SkipWhatsApp: true,
		BindAddr:     "127.0.0.1:0",
		TempRoot:     filepath.Join(env.AuthDir, "tmp"),
	})

	bootStart := time.Now()
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	bootElapsed := time.Since(bootStart)
	t.Logf("boot-to-ready: %v", bootElapsed)
	if bootElapsed >= 3*time.Second {
		t.Fatalf("boot-to-ready %v exceeds the 3s budget (Blueprint §7b)", bootElapsed)
	}

	base := fmt.Sprintf("http://%s", a.Addr)

	// /livez — 200 immediately.
	var live map[string]any
	if code := getJSON(t, base+"/livez", &live); code != 200 {
		t.Fatalf("/livez status = %d, want 200", code)
	}
	if live["status"] != "live" {
		t.Fatalf("/livez status field = %v, want live", live["status"])
	}

	// /health?details=1 — 200 with memory + readiness blocks.
	var hp struct {
		Status    string           `json:"status"`
		Version   string           `json:"version"`
		Memory    *json.RawMessage `json:"memory"`
		Readiness *json.RawMessage `json:"readiness"`
	}
	if code := getJSON(t, base+"/health?details=1", &hp); code != 200 {
		t.Fatalf("/health?details=1 status = %d, want 200", code)
	}
	if hp.Status != "healthy" || hp.Memory == nil || hp.Readiness == nil {
		t.Fatalf("/health?details=1 body incomplete: %+v", hp)
	}

	// /readyz — 200 ready or degraded (optional deps like ffmpeg may warn).
	var ready struct {
		Status string `json:"status"`
		Ready  bool   `json:"ready"`
	}
	if code := getJSON(t, base+"/readyz", &ready); code != 200 {
		t.Fatalf("/readyz status = %d (body: %+v), want 200", code, ready)
	}
	if ready.Status != "ready" && ready.Status != "degraded" {
		t.Fatalf("/readyz status = %q, want ready|degraded", ready.Status)
	}

	// Trigger shutdown asynchronously; /readyz must flip to 503 while the
	// HTTP server is still draining.
	done := make(chan error, 1)
	go func() { done <- a.Shutdown(context.Background()) }()

	// Poll until the shutdown flag shows on /readyz (flip is immediate, but
	// don't race the goroutine start).
	shutdownSeen := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(base + "/readyz")
		if err != nil {
			break // server already gone
		}
		body := map[string]any{}
		_ = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if resp.StatusCode == 503 {
			if body["status"] == "not_ready" {
				checks, _ := body["checks"].([]any)
				for _, c := range checks {
					cm, _ := c.(map[string]any)
					if cm["code"] == "SHUTDOWN_ACTIVE" {
						shutdownSeen = true
					}
				}
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !shutdownSeen {
		t.Fatal("/readyz never reported 503 SHUTDOWN_ACTIVE during shutdown")
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
	case <-time.After(ShutdownBound + 5*time.Second):
		t.Fatal("Shutdown did not finish in time")
	}

	// Exact shutdown step order (v1: flag → timers → WA → store → HTTP).
	want := []string{"flag", "janitor_stopped", "wa_disconnected", "store_closed", "http_stopped"}
	got := a.Steps()
	if len(got) != len(want) {
		t.Fatalf("shutdown steps = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("shutdown step %d = %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}

	// After shutdown the server is closed: new connections must fail.
	if _, err := http.Get(base + "/livez"); err == nil {
		t.Fatal("expected connection error after shutdown, got none")
	}
}

// TestBootFailsOnCorruptConfig proves ErrConfigInvalidPreserved fails fast and
// the corrupt file is never clobbered.
func TestBootFailsOnCorruptConfig(t *testing.T) {
	env := testEnv(t)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	corrupt := []byte(`{"owner": [broken`)
	if err := os.WriteFile(cfgPath, corrupt, 0o600); err != nil {
		t.Fatalf("write corrupt config: %v", err)
	}

	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", ConfigPath: cfgPath})
	err := a.Boot(context.Background())
	if err == nil {
		a.shutdownQuiet()
		t.Fatal("Boot should fail on corrupt config")
	}
	if !contains(err.Error(), "invalid JSON preserved") {
		t.Fatalf("error should mention preserved corrupt config, got: %v", err)
	}
	got, readErr := os.ReadFile(cfgPath)
	if readErr != nil || string(got) != string(corrupt) {
		t.Fatalf("corrupt config was modified: %q (err %v)", got, readErr)
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (haystack == needle ||
		len(needle) == 0 || indexOf(haystack, needle) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// TestBootIdempotent asserts a second Boot is a no-op.
func TestBootIdempotent(t *testing.T) {
	env := testEnv(t)
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", TempRoot: env.AuthDir})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("first Boot: %v", err)
	}
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("second Boot: %v", err)
	}
	defer a.Shutdown(context.Background())
	if a.HTTPServer == nil || a.Store == nil || a.Janitor == nil {
		t.Fatal("boot did not wire all subsystems")
	}
	if a.Dispatcher == nil || a.Router == nil || a.Router.Len() == 0 {
		t.Fatal("boot did not wire the command dispatcher")
	}
}

// ── HandleInboundMessage e2e ───────────────────────────────────────────────

// dmEvent builds a raw 1:1 text message event through the same shape the
// whatsmeow event loop delivers.
func dmEvent(id, chat, sender, text string) *events.Message {
	chatJID, _ := types.ParseJID(chat)
	senderJID, _ := types.ParseJID(sender)
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID, IsFromMe: false},
			ID:            id,
			PushName:      "tester",
			Timestamp:     time.Unix(1700000000, 0),
		},
		Message: &waE2E.Message{Conversation: proto.String(text)},
	}
}

// captureReply is the dispatch.ReplyMessenger fake capturing replies for the
// e2e assertion.
type captureReply struct{ texts []string }

func (c *captureReply) ReplyText(_ context.Context, _, _, _, text string) error {
	c.texts = append(c.texts, text)
	return nil
}
func (c *captureReply) React(context.Context, string, string, string) error         { return nil }
func (c *captureReply) RevokeMessage(context.Context, string, string, string) error { return nil }
func (c *captureReply) Send(context.Context, string, *waE2E.Message) error          { return nil }

// e2eApp boots a headless App with a seeded config for the e2e dispatch tests.
func e2eApp(t *testing.T) (*App, *captureReply) {
	t.Helper()
	env := testEnv(t)
	cfgPath := filepath.Join(env.AuthDir, "config.json")
	fc := &config.FileConfig{BotName: "E2E Bot", Cfg: config.RuntimeCfg{Public: true}}
	if err := config.SaveFileAtomic(cfgPath, fc); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	a := New(Options{
		Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0",
		ConfigPath: cfgPath, TempRoot: filepath.Join(env.AuthDir, "tmp"),
	})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })

	if a.Dispatcher == nil || a.Router == nil || a.Router.Len() == 0 {
		t.Fatal("Boot did not wire the dispatcher/router")
	}
	if a.YTQueue == nil || a.GalleryQueue == nil {
		t.Fatal("Boot did not build the download queues")
	}
	replies := &captureReply{}
	a.Dispatcher.Reply = replies // test-only swap; single-goroutine use
	return a, replies
}

// TestHandleInboundMessageE2E drives HandleInboundMessage from a raw
// *events.Message through ingest.Normalize → dispatch.Dispatcher → reply
// capture for .menu and .about, plus dedupe, noise-drop and unknown-command
// paths (the v1 commandSmoke e2e shape).
func TestHandleInboundMessageE2E(t *testing.T) {
	a, replies := e2eApp(t)
	chat := "6282223334444@s.whatsapp.net"
	sender := "6281111111111@s.whatsapp.net"

	// 1) .menu — full pipeline answers with the bot's menu card.
	if got := a.HandleInboundMessage(context.Background(), dmEvent("E2E1", chat, sender, ".menu")); got != dispatch.ResultOK {
		t.Fatalf(".menu dispatch = %v, want ResultOK", got)
	}
	if len(replies.texts) == 0 || !strings.Contains(replies.texts[0], "E2E Bot") {
		t.Fatalf(".menu reply = %q, want header containing bot name", replies.texts)
	}

	// 2) .about — version/uptime card.
	before := len(replies.texts)
	if got := a.HandleInboundMessage(context.Background(), dmEvent("E2E2", chat, sender, ".about")); got != dispatch.ResultOK {
		t.Fatalf(".about dispatch = %v, want OK", got)
	}
	if len(replies.texts) <= before {
		t.Fatal(".about produced no reply")
	}

	// 3) Dedupe: the same message ID never dispatches twice.
	if got := a.HandleInboundMessage(context.Background(), dmEvent("E2E2", chat, sender, ".about")); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivered .about = %v, want Duplicate", got)
	}

	// 4) Prefix-less text: no command and auto-AI off → skipped, no reply.
	before = len(replies.texts)
	if got := a.HandleInboundMessage(context.Background(), dmEvent("E2E3", chat, sender, "halo bro kabs")); got != dispatch.ResultOK {
		t.Fatalf("plain text dispatch = %v, want OK (skipped)", got)
	}
	if len(replies.texts) != before {
		t.Fatal("prefix-less text triggered a reply (auto-AI should be off by default)")
	}

	// 5) Unknown command → unknown, no crash.
	if got := a.HandleInboundMessage(context.Background(), dmEvent("E2E4", chat, sender, ".bukancommand")); got != dispatch.ResultUnknownCommand {
		t.Fatalf("unknown command = %v, want ResultUnknownCommand", got)
	}
}

// TestHandleInboundMessageAutoAI proves the private auto-AI lane: with
// cfg.ai_interactive.private on, a prefix-less DM dispatches the AI command
// (offline provider ⇒ refund path, no panic); in a group it stays silent.
func TestHandleInboundMessageAutoAI(t *testing.T) {
	a, replies := e2eApp(t)
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.AIInteractive.Private = true
		return nil
	}); err != nil {
		t.Fatalf("enable auto-AI: %v", err)
	}
	chat := "6282223334444@s.whatsapp.net"
	sender := "6281111111111@s.whatsapp.net"

	env := ingest.Envelope{ChatJID: chat, SenderJID: sender}
	if !a.ResolveAutoAI(env) {
		t.Fatal("ResolveAutoAI should be true for private DM with ai_interactive.private on")
	}
	env.IsGroup = true
	if a.ResolveAutoAI(env) {
		t.Fatal("ResolveAutoAI must be false for groups")
	}
	env.IsGroup = false
	env.Command = "menu"
	if a.ResolveAutoAI(env) {
		t.Fatal("ResolveAutoAI must be false for explicit commands")
	}

	// Prefix-less DM with auto-AI on: runs the AI handler. The provider is
	// unreachable in tests, so the turn fails → handler error → ResultFailed
	// with a full refund and no panic. Zero-cost reply hint is acceptable too
	// (AI offline path); both outcomes prove the lane routes, never silently.
	got := a.HandleInboundMessage(context.Background(), dmEvent("AI1", chat, sender, "pagi bot"))
	if got != dispatch.ResultFailed && got != dispatch.ResultOK {
		t.Fatalf("auto-AI dispatch = %v, want Failed or OK", got)
	}
	_ = replies

	// The user's words must reach the AI turn: the prefix-less frame has no
	// RawArgs from resolveCommand, so the promote step must carry RawText.
	rows, err := a.Store.ListAIMessages(context.Background(), chat, 0)
	if err != nil {
		t.Fatalf("ListAIMessages: %v", err)
	}
	if len(rows) == 0 || rows[len(rows)-1].Content != "pagi bot" {
		t.Fatalf("AI user turn = %+v, want last row content %q", rows, "pagi bot")
	}
}
