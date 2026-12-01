package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

// offlineCaptureProvider is a hermetic completion seam: it records every
// request and never reaches a remote provider.
type offlineCaptureProvider struct {
	reqs  []ai.ChatRequest
	reply string
	err   error
}

func (p *offlineCaptureProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	p.reqs = append(p.reqs, req)
	if p.err != nil {
		return ai.ChatResponse{}, p.err
	}
	return ai.ChatResponse{Text: p.reply}, nil
}

type offlinePresence struct{ states []bool }

func (p *offlinePresence) SendChatState(_ context.Context, _ string, composing bool) error {
	p.states = append(p.states, composing)
	return nil
}

type offlineFailReply struct {
	captureReply
	err error
}

func (f *offlineFailReply) ReplyText(context.Context, string, string, string, string) error {
	return f.err
}

func wireOfflineProvider(t *testing.T, a *App, p *offlineCaptureProvider) {
	t.Helper()
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	if deps == nil || deps.AI == nil {
		t.Fatal("runtime did not wire the AI engine")
	}
	deps.AI.Provider = p
	// Stable repo persona dir: NewPersonaCache keeps one fd open for the
	// process, so a t.TempDir root cannot be cleaned on Windows.
	cache, err := composer.NewPersonaCache("../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	deps.AI.Prompt.Cache = cache
}

var offlineFixtureTime = time.Date(2026, 11, 25, 5, 30, 0, 0, time.UTC) // 12:30 WIB

func seedOffline(t *testing.T, a *App, max int) {
	t.Helper()
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.Offline = &config.OfflineCfg{Reason: "server maintenance", Time: offlineFixtureTime.UnixMilli(), Max: max}
		return nil
	}); err != nil {
		t.Fatalf("seed offline config: %v", err)
	}
}

func offlineSystem(p *offlineCaptureProvider) string {
	var out strings.Builder
	for _, req := range p.reqs {
		for _, msg := range req.Messages {
			if msg.Role == ai.RoleSystem {
				out.WriteString(msg.Text)
			}
		}
	}
	return out.String()
}

// TestOfflineDMResponder proves an eligible command-less DM reaches the
// offline prompt path with reason/time, history, thinking presence and no
// web-search tools, and that delivery finalizes the reply.
func TestOfflineDMResponder(t *testing.T) {
	a, replies := e2eApp(t)
	p := &offlineCaptureProvider{reply: "owner lagi off, pesan lu udah gua catat"}
	wireOfflineProvider(t, a, p)
	seedOffline(t, a, 10)
	presence := &offlinePresence{}
	a.Dispatcher.Presence = presence
	a.Dispatcher.AutoTyping = func() bool { return true }

	chat, sender := "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net"
	if got := a.HandleInboundMessage(context.Background(), dmEvent("OFF1", chat, sender, "halo bot")); got != dispatch.ResultOK {
		t.Fatalf("offline DM dispatch = %v, want OK", got)
	}
	if len(replies.texts) != 1 || replies.texts[0] != p.reply {
		t.Fatalf("offline replies = %q, want %q", replies.texts, p.reply)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(p.reqs))
	}
	if len(p.reqs[0].Tools) != 0 {
		t.Fatalf("offline turn offered %d tools, want none (no web search)", len(p.reqs[0].Tools))
	}
	sys := offlineSystem(p)
	for _, want := range []string{`"server maintenance"`, "25/11/2026 12:30:00"} {
		if !strings.Contains(sys, want) {
			t.Errorf("offline system prompt missing %q:\n%s", want, sys)
		}
	}
	if len(presence.states) == 0 || !presence.states[0] {
		t.Fatalf("thinking presence = %v, want an initial composing ping", presence.states)
	}
	rows, err := a.Store.ListAIMessages(context.Background(), chat, 0)
	if err != nil || len(rows) == 0 || rows[len(rows)-2].Content != "halo bot" {
		t.Fatalf("AI history rows = %+v (err %v), want the incoming text persisted", rows, err)
	}
}

func TestAIParityOfflineInputSanitizedBeforeProviderAndHistory(t *testing.T) {
	a, _ := e2eApp(t)
	p := &offlineCaptureProvider{reply: "jawaban"}
	wireOfflineProvider(t, a, p)
	seedOffline(t, a, 10)
	a.Env.AIInputMaxChars = 500
	chat, sender := "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net"
	text := "halo @62899999999 " + strings.Repeat("a", 501)
	if got := a.HandleInboundMessage(context.Background(), dmEvent("OFF-SANITIZED", chat, sender, text)); got != dispatch.ResultOK {
		t.Fatalf("offline dispatch=%v", got)
	}
	value := offlineUserTexts(p)
	if strings.Contains(value, "62899999999") || !strings.Contains(value, "batas 500 karakter") {
		t.Fatalf("offline provider text not sanitized/capped: %q", value)
	}
	rows, err := a.Store.ListAIMessages(context.Background(), chat, 0)
	if err != nil || len(rows) != 2 || rows[0].Content != value {
		t.Fatal("offline history did not persist the actual sanitized text")
	}
}

// TestOfflineSkipsOwnerAndGroup keeps v1's !is.owner && !is.group eligibility.
func TestOfflineSkipsOwnerAndGroup(t *testing.T) {
	a, replies := e2eApp(t)
	p := &offlineCaptureProvider{reply: "must not be sent"}
	wireOfflineProvider(t, a, p)
	seedOffline(t, a, 10)
	owner := "6289999999999@s.whatsapp.net"
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Owner = []string{owner}
		return nil
	}); err != nil {
		t.Fatalf("seed owner: %v", err)
	}

	if got := a.HandleInboundMessage(context.Background(), dmEvent("OFF-OWNER", owner, owner, "halo owner")); got != dispatch.ResultOK {
		t.Fatalf("owner DM dispatch = %v, want OK (silent)", got)
	}
	if got := a.HandleInboundMessage(context.Background(), groupEvent("OFF-GROUP", "120363000000000001@g.us", "6281111111111@s.whatsapp.net", "halo grup")); got != dispatch.ResultOK {
		t.Fatalf("group dispatch = %v, want OK (silent)", got)
	}
	if len(p.reqs) != 0 || len(replies.texts) != 0 {
		t.Fatalf("owner/group reached provider/reply: reqs=%d replies=%q", len(p.reqs), replies.texts)
	}
}

// TestOfflineCapResetAndOnline proves the per-sender max, silent messages
// after it, and the counter reset caused by a new offline/online config.
func TestOfflineCapResetAndOnline(t *testing.T) {
	a, replies := e2eApp(t)
	p := &offlineCaptureProvider{reply: "oke"}
	wireOfflineProvider(t, a, p)
	seedOffline(t, a, 1)
	chat, sender := "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net"

	if got := a.HandleInboundMessage(context.Background(), dmEvent("CAP1", chat, sender, "satu")); got != dispatch.ResultOK {
		t.Fatalf("first offline DM = %v, want OK", got)
	}
	capped := dmEvent("CAP2", chat, sender, "dua")
	if got := a.HandleInboundMessage(context.Background(), capped); got != dispatch.ResultOK {
		t.Fatalf("capped offline DM = %v, want OK (silent)", got)
	}
	if len(p.reqs) != 1 || len(replies.texts) != 1 {
		t.Fatalf("after cap: provider=%d replies=%q, want 1/1", len(p.reqs), replies.texts)
	}
	if got := a.HandleInboundMessage(context.Background(), capped); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivered capped frame = %v, want Duplicate", got)
	}

	seedOffline(t, a, 1) // owner .offline writes a fresh OfflineCfg pointer
	if got := a.HandleInboundMessage(context.Background(), dmEvent("CAP3", chat, sender, "tiga")); got != dispatch.ResultOK {
		t.Fatalf("after re-offline = %v, want OK", got)
	}
	if len(p.reqs) != 2 {
		t.Fatalf("provider calls after reset = %d, want 2", len(p.reqs))
	}

	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.Offline = nil // owner .online
		return nil
	}); err != nil {
		t.Fatalf("online: %v", err)
	}
	if got := a.HandleInboundMessage(context.Background(), dmEvent("CAP4", chat, sender, "empat")); got != dispatch.ResultOK {
		t.Fatalf("online DM = %v, want OK (silent)", got)
	}
	if len(p.reqs) != 2 {
		t.Fatalf("provider calls while online = %d, want 2", len(p.reqs))
	}

	seedOffline(t, a, 1) // a later .offline must reset again
	if got := a.HandleInboundMessage(context.Background(), dmEvent("CAP5", chat, sender, "lima")); got != dispatch.ResultOK {
		t.Fatalf("after second offline = %v, want OK", got)
	}
	if len(p.reqs) != 3 {
		t.Fatalf("provider calls after second reset = %d, want 3", len(p.reqs))
	}
}

// TestOfflineFailedSendDoesNotCommit keeps the refund/effect contract: a
// provider turn may be generated, but only an accepted reply counts as work.
func TestOfflineFailedSendDoesNotCommit(t *testing.T) {
	a, _ := e2eApp(t)
	p := &offlineCaptureProvider{reply: "reply yang gagal"}
	wireOfflineProvider(t, a, p)
	seedOffline(t, a, 10)
	failing := &offlineFailReply{err: errors.New("send unavailable")}
	a.Dispatcher.Reply = failing

	chat, sender := "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net"
	if got := a.HandleInboundMessage(context.Background(), dmEvent("OFF-FAIL", chat, sender, "halo")); got != dispatch.ResultFailed {
		t.Fatalf("failed offline send = %v, want Failed", got)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(p.reqs))
	}
	var committed, refunded int
	if err := a.Store.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE status = 'committed' AND cost = 1`).Scan(&committed); err != nil {
		t.Fatalf("committed query: %v", err)
	}
	if err := a.Store.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE status = 'refunded' AND cost = 1 AND refunded = 1`).Scan(&refunded); err != nil {
		t.Fatalf("refunded query: %v", err)
	}
	if committed != 0 || refunded != 1 {
		t.Fatalf("committed/refunded = %d/%d, want 0/1", committed, refunded)
	}
	var usage int
	if err := a.Store.QueryRow(`SELECT ai_usage_count FROM user_profiles WHERE jid = ?`, credits.CanonicalUserJID(sender)).Scan(&usage); err != nil {
		t.Fatalf("AI usage query: %v", err)
	}
	if usage != 0 {
		t.Fatalf("AI usage = %d, want 0 after failed delivery", usage)
	}
}

// offlineFailReply must still satisfy the rest of ReplyMessenger via embedding.
var _ dispatch.ReplyMessenger = (*offlineFailReply)(nil)
