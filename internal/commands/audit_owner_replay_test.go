// audit_owner_replay_test.go — real-Dispatcher regressions for the owner
// mutations that must never run twice when the receipt fails. The deduper is
// the production one, so a missing MarkEffect shows up as a second write on the
// same message ID instead of a duplicate drop.
package commands

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// auditMessenger records successful replies and can fail a chosen attempt.
type auditMessenger struct {
	mu             sync.Mutex
	remainingFails int
	fail           func(chat, text string) error
	attempts       int
	replies        []sentText
}

func (m *auditMessenger) ReplyText(_ context.Context, chat, _, _, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.attempts++
	if m.remainingFails > 0 {
		m.remainingFails--
		return errors.New("audit: transport down")
	}
	if m.fail != nil {
		if err := m.fail(chat, text); err != nil {
			return err
		}
	}
	m.replies = append(m.replies, sentText{ChatJID: chat, Text: text})
	return nil
}

func (m *auditMessenger) React(context.Context, string, string, string) error { return nil }
func (m *auditMessenger) Send(context.Context, string, *waE2E.Message) error  { return nil }
func (m *auditMessenger) RevokeMessage(context.Context, string, string, string) error {
	return nil
}

func (m *auditMessenger) failOnce(n int) {
	m.mu.Lock()
	m.remainingFails = n
	m.mu.Unlock()
}

func (m *auditMessenger) last() sentText {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.replies) == 0 {
		return sentText{}
	}
	return m.replies[len(m.replies)-1]
}

func (m *auditMessenger) toChat(chat string) []sentText {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sentText
	for _, r := range m.replies {
		if r.ChatJID == chat {
			out = append(out, r)
		}
	}
	return out
}

type ownerReplayHarness struct {
	db   *store.DB
	d    *dispatch.Dispatcher
	msgr *auditMessenger
}

func newOwnerReplayHarness(t *testing.T) *ownerReplayHarness {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{
		AppDataPath: filepath.Join(t.TempDir(), "owner-replay.sqlite"),
	})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	deps := &Deps{Credits: credits.NewService(db), DB: db}
	reg := dispatch.NewRegistry()
	if err := RegisterOwnerCommands(reg, deps, func(jid, _ string) bool { return jid == ownerJID }); err != nil {
		t.Fatalf("register owner commands: %v", err)
	}
	msgr := &auditMessenger{}
	return &ownerReplayHarness{
		db: db,
		d: &dispatch.Dispatcher{
			Router:        reg.Freeze(),
			Credits:       deps.Credits,
			DB:            db,
			Deduper:       ingest.NewDeduper(0, 0, 0),
			Reply:         msgr,
			Owner:         func(jid, _ string) bool { return jid == ownerJID },
			AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
		},
		msgr: msgr,
	}
}

func (h *ownerReplayHarness) dispatch(env ingest.Envelope) dispatch.Result {
	env.Prefix, env.Kind, env.Timestamp = ".", ingest.KindMessage, time.Now()
	return h.d.Dispatch(context.Background(), env, time.Now())
}

// TestAuditTopupReplayAfterFailedReply proves a failed receipt cannot journal a
// replayable frame: the same message ID is dropped and the balance stays at the
// single top-up.
func TestAuditTopupReplayAfterFailedReply(t *testing.T) {
	h := newOwnerReplayHarness(t)
	h.msgr.failOnce(1)

	env := ownerEnv("addcredit", "@6281234567890", "10")
	env.MessageID = "audit-topup-replay"
	env.MentionedJIDs = []string{ownerTargetJID}

	if got := h.dispatch(env); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch = %v, want ResultFailed", got)
	}
	first, err := h.db.GetProfile(context.Background(), ownerTargetJID)
	if err != nil {
		t.Fatal(err)
	}
	if first.Credits != 10 {
		t.Fatalf("credits after failed reply = %d, want 10", first.Credits)
	}

	if got := h.dispatch(env); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate", got)
	}
	after, err := h.db.GetProfile(context.Background(), ownerTargetJID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Credits != 10 {
		t.Fatalf("redelivery wrote again: %d -> %d", first.Credits, after.Credits)
	}
}

// TestAuditBanReplayAfterFailedReply proves an extension is not stacked twice on
// redelivery after the receipt failed.
func TestAuditBanReplayAfterFailedReply(t *testing.T) {
	h := newOwnerReplayHarness(t)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, ownerTargetJID, "Target"); err != nil {
		t.Fatal(err)
	}
	h.msgr.failOnce(1)

	env := ownerEnv("banned", "@6281234567890", "2h")
	env.MessageID = "audit-ban-replay"
	env.MentionedJIDs = []string{ownerTargetJID}

	if got := h.dispatch(env); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch = %v, want ResultFailed", got)
	}
	first := bannedUntil(t, h.db)
	if got := h.dispatch(env); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate", got)
	}
	if second := bannedUntil(t, h.db); second != first {
		t.Fatalf("ban deadline extended on redelivery: %d -> %d", first, second)
	}
}

func bannedUntil(t *testing.T, db *store.DB) int64 {
	t.Helper()
	p, err := db.GetProfile(context.Background(), ownerTargetJID)
	if err != nil {
		t.Fatal(err)
	}
	var extra map[string]any
	if err := json.Unmarshal([]byte(p.ExtraJSON), &extra); err != nil {
		t.Fatal(err)
	}
	until, ok := extra["bannedUntil"].(float64)
	if !ok {
		t.Fatalf("bannedUntil missing: %s", p.ExtraJSON)
	}
	return int64(until)
}
