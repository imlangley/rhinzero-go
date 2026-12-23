package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/proto/waCommon"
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
		t.Fatalf("boot-to-ready %v exceeds the 3s budget (Blueprint ┬º7b)", bootElapsed)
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
	resp, err := http.Get(base + "/livez")
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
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
	if !strings.Contains(err.Error(), "invalid JSON preserved") {
		t.Fatalf("error should mention preserved corrupt config, got: %v", err)
	}
	got, readErr := os.ReadFile(cfgPath)
	if readErr != nil || string(got) != string(corrupt) {
		t.Fatalf("corrupt config was modified: %q (err %v)", got, readErr)
	}
	if err := a.Store.Ping(context.Background()); err == nil {
		t.Fatal("failed Boot left the store open")
	}
	if _, err := a.packCache.Stats(context.Background(), packChat); err == nil {
		t.Fatal("failed Boot left the sticker cache open")
	}
	if !a.YTQueue.Closed() || !a.GalleryQueue.Closed() {
		t.Fatal("failed Boot left download queues open")
	}
	if err := a.Boot(context.Background()); err == nil {
		t.Fatal("Boot reused a torn-down app")
	}
}

func TestBootCanceledBeforeResourcesOpen(t *testing.T) {
	env := testEnv(t)
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.Boot(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Boot error = %v, want context.Canceled", err)
	}
	if a.Store != nil || a.HTTPServer != nil || a.YTQueue != nil {
		t.Fatal("canceled Boot opened resources")
	}
}

func TestConcurrentBootAndShutdownShareResources(t *testing.T) {
	env := testEnv(t)
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", TempRoot: env.AuthDir})
	t.Cleanup(func() {
		if err := a.Shutdown(context.Background()); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- a.Boot(context.Background()) }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatalf("concurrent Boot: %v", err)
		}
	}
	if err := a.Store.Ping(context.Background()); err != nil {
		t.Fatalf("booted store: %v", err)
	}
	for range 2 {
		go func() { done <- a.Shutdown(context.Background()) }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatalf("concurrent Shutdown: %v", err)
		}
	}
	if got := strings.Join(a.Steps(), ","); got != "flag,janitor_stopped,wa_disconnected,store_closed,http_stopped" {
		t.Fatalf("concurrent shutdown repeated teardown: %s", got)
	}
	if err := a.Store.Ping(context.Background()); err == nil {
		t.Fatal("concurrent Shutdown left store open")
	}
}

func TestLifecycleGateRespectsCallerDeadline(t *testing.T) {
	a := New(Options{Env: testEnv(t)})
	a.lifecycleGate <- struct{}{} // an existing Boot/Shutdown owns the lifecycle
	defer func() { <-a.lifecycleGate }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := a.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown wait = %v", err)
	}
	if err := a.Boot(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("boot wait = %v", err)
	}
}

func TestShutdownQueueTimeoutKeepsResourcesOpen(t *testing.T) {
	a, _ := e2eApp(t)
	started, release := make(chan struct{}), make(chan struct{})
	if err := a.YTQueue.SubmitPriority(context.Background(), "https://example.com/f", download.PriorityNormal, func(context.Context) error {
		close(started)
		<-release
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := a.Shutdown(ctx)
	close(release)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown queue timeout = %v", err)
	}
	if err := a.Store.Ping(context.Background()); err != nil {
		t.Fatalf("closed store under live queue: %v", err)
	}
	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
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
	t.Cleanup(func() {
		if err := a.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	if a.HTTPServer == nil || a.Store == nil || a.Janitor == nil {
		t.Fatal("boot did not wire all subsystems")
	}
	if a.Dispatcher == nil || a.Router == nil || len(a.Router.Routes()) == 0 {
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
type captureReply struct {
	sent    []*waE2E.Message
	texts   []string
	revokes []string
}

func (c *captureReply) ReplyText(_ context.Context, _, _, _, text string) error {
	c.texts = append(c.texts, text)
	return nil
}
func (c *captureReply) React(context.Context, string, string, string) error { return nil }
func (c *captureReply) RevokeMessage(_ context.Context, _, sender, id string) error {
	c.revokes = append(c.revokes, sender+"/"+id)
	return nil
}
func (c *captureReply) Send(_ context.Context, _ string, msg *waE2E.Message) error {
	c.sent = append(c.sent, msg)
	return nil
}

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

	if a.Dispatcher == nil || a.Router == nil || len(a.Router.Routes()) == 0 {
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

// reactionKeyEvent builds a raw reaction frame. The key describes the TARGET
// (author in Participant, FromMe for the bot's own message), while Info.Sender
// is the REACTOR — they are intentionally independent.
func reactionKeyEvent(id, chat, reactor, target, emoji, keyRemote, keyParticipant string, fromMe bool) *events.Message {
	chatJID, _ := types.ParseJID(chat)
	reactorJID, _ := types.ParseJID(reactor)
	key := &waCommon.MessageKey{
		ID: proto.String(target), RemoteJID: proto.String(keyRemote), FromMe: proto.Bool(fromMe),
	}
	if keyParticipant != "" {
		key.Participant = proto.String(keyParticipant)
	}
	return &events.Message{Info: types.MessageInfo{
		MessageSource: types.MessageSource{Chat: chatJID, Sender: reactorJID, IsGroup: chatJID.Server == types.GroupServer},
		ID:            id, Timestamp: time.Unix(1700000000, 0),
	}, Message: &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
		Text: proto.String(emoji), Key: key,
	}}}
}

func reactionEvent(id, chat, reactor, target, emoji string) *events.Message {
	return reactionKeyEvent(id, chat, reactor, target, emoji, chat, "", false)
}

func ownEvent(id, chat, text string) *events.Message {
	chatJID, _ := types.ParseJID(chat)
	botJID, _ := types.ParseJID("628123456789@s.whatsapp.net")
	return &events.Message{Info: types.MessageInfo{
		MessageSource: types.MessageSource{Chat: chatJID, Sender: botJID, IsFromMe: true},
		ID:            id, Timestamp: time.Unix(1700000000, 0),
	}, Message: &waE2E.Message{Conversation: proto.String(text)}}
}

func TestHandleInboundMessageReactionUsesTargetAndDispatchesNormally(t *testing.T) {
	a, replies := e2eApp(t)
	ctx := context.Background()
	chat, author := "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net"
	reactor := "6281999999999@s.whatsapp.net"

	if got := a.HandleInboundMessage(ctx, dmEvent("target-1", chat, author, "menu")); got != dispatch.ResultOK {
		t.Fatalf("target admission = %v", got)
	}

	// Reactor is a different user than the target author: still routes through
	// the real dispatcher, credits and reply transport.
	if got := a.HandleInboundMessage(ctx, reactionEvent("react-1", chat, reactor, "target-1", "📋")); got != dispatch.ResultOK {
		t.Fatalf("reaction dispatch = %v, want ResultOK", got)
	}
	if len(replies.texts) == 0 || !strings.Contains(replies.texts[len(replies.texts)-1], "perintah") {
		t.Fatalf("reaction result = %q, want menu reply", replies.texts)
	}

	cases := []struct {
		name, id string
		evt      *events.Message
	}{
		{"missing_target", "react-2", reactionEvent("react-2", chat, reactor, "missing", "📋")},
		{"unsupported_emoji", "react-3", reactionEvent("react-3", chat, reactor, "target-1", "🙂")},
		{"foreign_key_chat", "react-4", reactionKeyEvent("react-4", chat, reactor, "target-1", "📋", "6282999999999@s.whatsapp.net", "", false)},
		{"mismatched_participant", "react-5", reactionKeyEvent("react-5", chat, reactor, "target-1", "📋", chat, "6281777777777@s.whatsapp.net", false)},
		{"wrong_fromme", "react-6", reactionKeyEvent("react-6", chat, reactor, "target-1", "📋", chat, "", true)},
	}
	for _, tc := range cases {
		before := len(replies.texts)
		if got := a.HandleInboundMessage(ctx, tc.evt); got != dispatch.ResultOK {
			t.Fatalf("%s: %v, want ignored", tc.name, got)
		}
		if len(replies.texts) != before {
			t.Fatalf("%s dispatched: %q", tc.name, replies.texts[before:])
		}
	}

	// Bot-authored target: FromMe=true and no participant is a valid target key.
	if got := a.HandleInboundMessage(ctx, ownEvent("own-1", chat, ".menu")); got != dispatch.ResultOK {
		t.Fatalf("own target admission = %v", got)
	}
	before := len(replies.texts)
	if got := a.HandleInboundMessage(ctx, reactionKeyEvent("react-7", chat, author, "own-1", "📋", chat, "", true)); got != dispatch.ResultOK {
		t.Fatalf("fromMe target reaction = %v, want ResultOK", got)
	}
	if len(replies.texts) <= before {
		t.Fatal("fromMe target reaction produced no reply")
	}
}

// TestReactionDeleteUsesReactorForGuards proves the reaction command inherits
// the REACTOR's owner/admin rights, not the target author's. The target is a
// third party's message in both cases.
func TestReactionDeleteUsesReactorForGuards(t *testing.T) {
	a, replies := e2eApp(t)
	ctx := context.Background()
	chat := "6282223334444@s.whatsapp.net"
	author := "6281111111111@s.whatsapp.net"
	reactor := "6281999999999@s.whatsapp.net"

	if got := a.HandleInboundMessage(ctx, dmEvent("del-target", chat, author, "pesan orang lain")); got != dispatch.ResultOK {
		t.Fatalf("target admission = %v", got)
	}

	// Non-owner reactor: shared usage guard denies, no revoke of the target.
	beforeTexts, beforeRevokes := len(replies.texts), len(replies.revokes)
	if got := a.HandleInboundMessage(ctx, reactionEvent("del-nonowner", chat, reactor, "del-target", "❌")); got != dispatch.ResultOK {
		t.Fatalf("non-owner delete reaction = %v, want ResultOK (usage handled)", got)
	}
	if len(replies.revokes) != beforeRevokes {
		t.Fatalf("non-owner reactor revoked target: %v", replies.revokes[beforeRevokes:])
	}
	if len(replies.texts) <= beforeTexts || !strings.Contains(replies.texts[len(replies.texts)-1], "admin grup") {
		t.Fatalf("non-owner reactor reply = %q, want guard rejection", replies.texts[beforeTexts:])
	}

	// Owner reactor: owner guard authorizes the same target delete.
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Owner = []string{reactor}
		return nil
	}); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	if got := a.HandleInboundMessage(ctx, reactionEvent("del-owner", chat, reactor, "del-target", "🗑")); got != dispatch.ResultOK {
		t.Fatalf("owner delete reaction = %v, want ResultOK", got)
	}
	if len(replies.revokes) != beforeRevokes+1 || replies.revokes[beforeRevokes] != author+"/del-target" {
		t.Fatalf("owner revoke = %v, want one revoke of %s/del-target", replies.revokes, author)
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
	if !a.ResolveAutoAI(context.Background(), env) {
		t.Fatal("ResolveAutoAI should be true for private DM with ai_interactive.private on")
	}
	env.IsGroup = true
	if a.ResolveAutoAI(context.Background(), env) {
		t.Fatal("ResolveAutoAI must be false for groups")
	}
	env.IsGroup = false
	env.Command = "menu"
	if a.ResolveAutoAI(context.Background(), env) {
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
