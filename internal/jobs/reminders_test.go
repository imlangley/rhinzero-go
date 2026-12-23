package jobs

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// newPersonalDB opens a real temp-file store (the dispatcher needs the real
// transaction semantics, not a fake).
func newPersonalDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{
		AppDataPath: filepath.Join(t.TempDir(), "app-data.sqlite"),
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// captureSender records every send and can be told to fail.
type captureSender struct {
	mu    sync.Mutex
	sends []captureSend
	err   error
}

type captureSend struct {
	ChatJID   string
	MessageID string
	Text      string
}

func (c *captureSender) send(_ context.Context, chatJID, messageID, text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sends = append(c.sends, captureSend{ChatJID: chatJID, MessageID: messageID, Text: text})
	return c.err
}

func (c *captureSender) snapshot() []captureSend {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]captureSend(nil), c.sends...)
}

const (
	ownerA = "628111111111@s.whatsapp.net"
	ownerB = "628222222222@s.whatsapp.net"
)

func seedReminder(t *testing.T, db *store.DB, owner, text string, dueAt, now int64) store.Reminder {
	t.Helper()
	r, err := db.CreateReminder(context.Background(), store.CreateReminderInput{
		OwnerJID: owner, ChatJID: owner, SourceChatJID: owner, Text: text, DueAt: dueAt,
	}, now)
	if err != nil {
		t.Fatalf("seed reminder: %v", err)
	}
	return r
}

// ── happy path ─────────────────────────────────────────────────────────────

func TestDispatchSendsDueReminderToOwnerDM(t *testing.T) {
	db := newPersonalDB(t)
	now := time.UnixMilli(1_000_000)
	r := seedReminder(t, db, ownerA, "minum obat", now.UnixMilli()-1_000, now.UnixMilli()-10_000)

	sender := &captureSender{}
	rep, err := DispatchDueReminders(context.Background(), db, sender.send, now)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if rep.Checked != 1 || rep.Sent != 1 || rep.Failed != 0 {
		t.Fatalf("report = %+v, want checked/sent 1", rep)
	}
	sends := sender.snapshot()
	if len(sends) != 1 {
		t.Fatalf("sends = %d, want 1", len(sends))
	}
	if sends[0].ChatJID != ownerA {
		t.Fatalf("delivered to %q, want owner DM %q", sends[0].ChatJID, ownerA)
	}
	if sends[0].Text != ReminderMessagePrefix+"minum obat" {
		t.Fatalf("text = %q", sends[0].Text)
	}
	if sends[0].MessageID == "" {
		t.Fatal("empty stable message id")
	}

	// Row is now sent: not due, not pending.
	due, err := db.DueReminders(context.Background(), now.UnixMilli(), 25)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 0 {
		t.Fatalf("sent reminder still due: %+v", due)
	}

	// A second pass sends nothing (no duplicate on a healthy run).
	rep, err = DispatchDueReminders(context.Background(), db, sender.send, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Sent != 0 || len(sender.snapshot()) != 1 {
		t.Fatalf("second pass re-sent: report=%+v sends=%d", rep, len(sender.snapshot()))
	}
	_ = r
}

func TestDispatchSkipsFutureAndOtherOwners(t *testing.T) {
	db := newPersonalDB(t)
	now := time.UnixMilli(1_000_000)
	seedReminder(t, db, ownerA, "future", now.UnixMilli()+60_000, now.UnixMilli()-10_000)
	seedReminder(t, db, ownerB, "due-b", now.UnixMilli()-1_000, now.UnixMilli()-10_000)

	sender := &captureSender{}
	rep, err := DispatchDueReminders(context.Background(), db, sender.send, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Sent != 1 || rep.Checked != 1 {
		t.Fatalf("report = %+v, want exactly the due row", rep)
	}
	sends := sender.snapshot()
	if len(sends) != 1 || sends[0].ChatJID != ownerB {
		t.Fatalf("wrong delivery: %+v", sends)
	}
}

// ── failure and retry ──────────────────────────────────────────────────────

func TestDispatchFailureRecordsAttemptAndBackoff(t *testing.T) {
	db := newPersonalDB(t)
	now := time.UnixMilli(1_000_000)
	r := seedReminder(t, db, ownerA, "minum", now.UnixMilli()-1_000, now.UnixMilli()-10_000)

	sender := &captureSender{err: errors.New("blocked")}
	rep, err := DispatchDueReminders(context.Background(), db, sender.send, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Sent != 0 || rep.Failed != 1 {
		t.Fatalf("report = %+v, want 1 failed", rep)
	}

	// Same instant: retry delay keeps it out of the next pass.
	rep, err = DispatchDueReminders(context.Background(), db, sender.send, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Checked != 0 || len(sender.snapshot()) != 1 {
		t.Fatalf("tight-loop resend: report=%+v sends=%d", rep, len(sender.snapshot()))
	}

	// After the backoff the reminder is retried (attempts=1 recorded).
	rep, err = DispatchDueReminders(context.Background(), db, sender.send,
		now.Add(time.Duration(store.ReminderRetryDelayMS+1)*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Failed != 1 {
		t.Fatalf("expected retry after backoff, report=%+v", rep)
	}
	list, err := db.ListReminders(context.Background(), ownerA, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Attempts != 2 || list[0].LastError != "blocked" {
		t.Fatalf("attempt bookkeeping wrong: %+v", list)
	}
	_ = r
}

func TestDispatchExhaustsAttemptsThenStops(t *testing.T) {
	db := newPersonalDB(t)
	now := time.UnixMilli(1_000_000)
	seedReminder(t, db, ownerA, "minum", now.UnixMilli()-1_000, now.UnixMilli()-10_000)
	sender := &captureSender{err: errors.New("blocked")}

	step := time.Duration(store.ReminderRetryDelayMS+1) * time.Millisecond
	at := now
	for i := 0; i < store.MaxReminderSendAttempts; i++ {
		if _, err := DispatchDueReminders(context.Background(), db, sender.send, at); err != nil {
			t.Fatal(err)
		}
		at = at.Add(step)
	}
	if got := len(sender.snapshot()); got != store.MaxReminderSendAttempts {
		t.Fatalf("send attempts = %d, want %d", got, store.MaxReminderSendAttempts)
	}
	// The reminder is now failed: further passes never send it again.
	rep, err := DispatchDueReminders(context.Background(), db, sender.send, at.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Checked != 0 {
		t.Fatalf("failed reminder still checked: %+v", rep)
	}
	if got := len(sender.snapshot()); got != store.MaxReminderSendAttempts {
		t.Fatalf("post-exhaustion send count = %d", got)
	}
}

// ── crash recovery ─────────────────────────────────────────────────────────

func TestDispatchRecoversStaleSendingRow(t *testing.T) {
	db := newPersonalDB(t)
	now := time.UnixMilli(10_000_000)
	r := seedReminder(t, db, ownerA, "minum", now.UnixMilli()-60_000, now.UnixMilli()-120_000)

	// Simulate a crash after the claim: the row is stuck in 'sending' with an
	// old claimed_at, as if the process died before MarkReminderSent.
	claimed, ok, err := db.ClaimReminder(context.Background(), r.ReminderID, now.UnixMilli()-store.ReminderStaleClaimAfterMS-1)
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	if claimed.Status != store.ReminderSending {
		t.Fatalf("status = %q, want sending", claimed.Status)
	}

	sender := &captureSender{}
	rep, err := DispatchDueReminders(context.Background(), db, sender.send, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Recovered != 1 || rep.Sent != 1 {
		t.Fatalf("report = %+v, want 1 recovered + 1 sent", rep)
	}
	// The recovery resend reuses the same stable message id (documented
	// at-least-once boundary: a transport honoring it dedupes the duplicate).
	sends := sender.snapshot()
	if len(sends) != 1 || sends[0].MessageID != "RMD"+r.ReminderID {
		t.Fatalf("resend id not stable: %+v", sends)
	}
}

func TestDispatchFreshSendingRowIsNotDoubleSent(t *testing.T) {
	db := newPersonalDB(t)
	now := time.UnixMilli(10_000_000)
	r := seedReminder(t, db, ownerA, "minum", now.UnixMilli()-60_000, now.UnixMilli()-120_000)
	if _, ok, err := db.ClaimReminder(context.Background(), r.ReminderID, now.UnixMilli()-1_000); err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}

	sender := &captureSender{}
	rep, err := DispatchDueReminders(context.Background(), db, sender.send, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Recovered != 0 || rep.Sent != 0 || len(sender.snapshot()) != 0 {
		t.Fatalf("in-flight row double-sent: report=%+v sends=%d", rep, len(sender.snapshot()))
	}
}

// ── bounds and concurrency ─────────────────────────────────────────────────

func TestDispatchRespectsBatchLimit(t *testing.T) {
	db := newPersonalDB(t)
	now := time.UnixMilli(1_000_000)
	for i := 0; i < store.ReminderBatchLimit+10; i++ {
		seedReminder(t, db, ownerA, "r", now.UnixMilli()-1_000, now.UnixMilli()-10_000)
	}
	sender := &captureSender{}
	rep, err := DispatchDueReminders(context.Background(), db, sender.send, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Checked != store.ReminderBatchLimit || rep.Sent != store.ReminderBatchLimit {
		t.Fatalf("batch = %d/%d, want %d", rep.Checked, rep.Sent, store.ReminderBatchLimit)
	}
	if got := len(sender.snapshot()); got != store.ReminderBatchLimit {
		t.Fatalf("sends = %d, want %d", got, store.ReminderBatchLimit)
	}
}

func TestConcurrentDispatchPassesDoNotDoubleSend(t *testing.T) {
	db := newPersonalDB(t)
	now := time.UnixMilli(1_000_000)
	for i := 0; i < 5; i++ {
		seedReminder(t, db, ownerA, "r", now.UnixMilli()-1_000, now.UnixMilli()-10_000)
	}

	sender := &captureSender{}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := DispatchDueReminders(context.Background(), db, sender.send, now); err != nil {
				t.Errorf("dispatch: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := len(sender.snapshot()); got != 5 {
		t.Fatalf("sends = %d, want 5 (one per reminder, no duplicates)", got)
	}
}

func TestDispatchHonoursContextCancellation(t *testing.T) {
	db := newPersonalDB(t)
	now := time.UnixMilli(1_000_000)
	seedReminder(t, db, ownerA, "r", now.UnixMilli()-1_000, now.UnixMilli()-10_000)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sender := &captureSender{}
	if _, err := DispatchDueReminders(ctx, db, sender.send, now); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if len(sender.snapshot()) != 0 {
		t.Fatal("sent after cancellation")
	}
}

func TestDispatchNilStoreIsAnError(t *testing.T) {
	if _, err := DispatchDueReminders(context.Background(), nil, nil, time.Now()); err == nil {
		t.Fatal("nil store should error, not panic")
	}
}

// TestDispatchPassCarriesDeadline proves the exported pass bounds the send
// context at DeliveryPassBudget instead of leaving it open-ended.
func TestDispatchPassCarriesDeadline(t *testing.T) {
	db := newPersonalDB(t)
	now := time.UnixMilli(1_000_000)
	seedReminder(t, db, ownerA, "bounded", now.UnixMilli()-1_000, now.UnixMilli()-10_000)

	var deadline time.Time
	send := func(ctx context.Context, _, _, _ string) error {
		d, ok := ctx.Deadline()
		if !ok {
			return errors.New("send ctx has no deadline")
		}
		deadline = d
		return nil
	}
	rep, err := DispatchDueReminders(context.Background(), db, send, now)
	if err != nil || rep.Sent != 1 {
		t.Fatalf("report = %+v err = %v", rep, err)
	}
	if rem := time.Until(deadline); rem <= 0 || rem > DeliveryPassBudget {
		t.Fatalf("send deadline %v out of budget (remaining %v)", deadline, rem)
	}
}

// TestDispatchPassBudgetCancelsBlockedSend documents the cutoff: the fake send
// observes ctx cancellation, the claim stays 'sending', and the existing stale
// recovery path still returns it to pending.
func TestDispatchPassBudgetCancelsBlockedSend(t *testing.T) {
	db := newPersonalDB(t)
	now := time.UnixMilli(1_000_000)
	seedReminder(t, db, ownerA, "blocked", now.UnixMilli()-1_000, now.UnixMilli()-10_000)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	send := func(sctx context.Context, _, _, _ string) error {
		cancel() // stand in for the pass budget expiring mid-send
		<-sctx.Done()
		return sctx.Err()
	}
	if _, err := dispatchDueReminders(ctx, db, send, now); !errors.Is(err, context.Canceled) {
		t.Fatalf("dispatch err = %v, want context.Canceled", err)
	}

	list, err := db.ListReminders(context.Background(), ownerA, 20)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v err = %v", list, err)
	}
	if list[0].Status != store.ReminderSending {
		t.Fatalf("cut send row status = %q, want sending until recovery", list[0].Status)
	}

	recovered, err := db.RecoverStaleReminders(context.Background(), now.UnixMilli(), now.UnixMilli()+1)
	if err != nil || recovered != 1 {
		t.Fatalf("stale recovery = %d, %v; want 1", recovered, err)
	}
	list, err = db.ListReminders(context.Background(), ownerA, 20)
	if err != nil || len(list) != 1 || list[0].Status != store.ReminderPending {
		t.Fatalf("post-recovery list = %+v err = %v", list, err)
	}
}

func TestDispatchNilSenderClaimsNothing(t *testing.T) {
	db := newPersonalDB(t)
	now := time.UnixMilli(1_000_000)
	r := seedReminder(t, db, ownerA, "r", now.UnixMilli()-1_000, now.UnixMilli()-10_000)

	// With no sender (WA offline), the row must stay pending, not get stranded
	// in 'sending'.
	rep, err := DispatchDueReminders(context.Background(), db, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Sent != 0 || rep.Checked != 1 {
		t.Fatalf("report = %+v", rep)
	}
	list, err := db.ListReminders(context.Background(), ownerA, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Status != store.ReminderPending || list[0].ReminderID != r.ReminderID {
		t.Fatalf("row not left pending: %+v", list)
	}
}

// SendFunc is the plain-text sender most tests here use.
type SendFunc func(ctx context.Context, chatJID, messageID, text string) error

// DispatchDueReminders runs one budgeted pass with a plain-text sender.
func DispatchDueReminders(ctx context.Context, db *store.DB, send SendFunc, now time.Time) (DispatchReport, error) {
	pctx, cancel := context.WithTimeout(ctx, DeliveryPassBudget)
	defer cancel()
	return dispatchDueReminders(pctx, db, send, now)
}

// dispatchDueReminders adapts the legacy SendFunc API onto the shared pass so
// the existing tests and callers keep their behavior unchanged.
func dispatchDueReminders(ctx context.Context, db *store.DB, send SendFunc, now time.Time) (DispatchReport, error) {
	var occ OccurrenceSendFunc
	if send != nil {
		occ = func(ctx context.Context, d ReminderDelivery) error {
			return send(ctx, d.Reminder.ChatJID, d.MessageID, d.Text)
		}
	}
	return dispatchOccurrences(ctx, db, occ, now)
}
