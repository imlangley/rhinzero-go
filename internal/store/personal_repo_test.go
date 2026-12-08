package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// ── helpers ────────────────────────────────────────────────────────────────

func mustCreateReminder(t *testing.T, db *DB, owner, text string, dueAt, now int64) Reminder {
	t.Helper()
	r, err := db.CreateReminder(context.Background(), CreateReminderInput{
		OwnerJID: owner, ChatJID: owner, SourceChatJID: owner, Text: text, DueAt: dueAt,
	}, now)
	if err != nil {
		t.Fatalf("create reminder: %v", err)
	}
	return r
}

// TestUpgradeFromV1SchemaAppliesPersonalTables covers the real deployment path:
// an existing app-data DB already at migration 1 must gain the personal tables
// on the next Open without disturbing the v1 rows.
func TestUpgradeFromV1SchemaAppliesPersonalTables(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "app.sqlite")

	// Build a DB with only migration 1 applied, as a live v2 deployment from
	// before this change would have (a v1 credit row proves the old data
	// survives the upgrade).
	writer, err := openSQLite(path, true)
	if err != nil {
		t.Fatal(err)
	}
	writer.SetMaxOpenConns(1)
	// Close the raw handle even if a later assertion fails; on Windows an
	// unclosed handle can block t.TempDir cleanup.
	t.Cleanup(func() { _ = writer.Close() })
	db := &DB{writer: writer, reader: writer}
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(migrations[0].sql); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL);
			INSERT INTO schema_migrations VALUES (1, 'initial normalized schema', 0)`); err != nil {
			return err
		}
		// Seed the pre-upgrade state with the v1 schema itself: the current
		// ReserveCredits writes period_credit_used (v12), which this old schema
		// does not have. A 40/day free allowance with one reserved 1-cost
		// command leaves daily 39 and no permanent credits, plus a ledger row.
		if _, err := tx.Exec(`INSERT INTO user_profiles
			(jid, credits, daily_credits, daily_window_key, created_at, updated_at)
			VALUES (?, 0, 39, '', 1000000, 1000000)`, "6281@s.whatsapp.net"); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO credit_transactions
			(tx_id, jid, command, cost, daily_used, balance_used, status, created_at, updated_at, expires_at)
			VALUES (?, ?, ?, 1, 1, 0, 'reserved', 1000000, 1000000, 9000000)`,
			"tx_v1_seed", "6281@s.whatsapp.net", "rhin")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("upgrade open: %v", err)
	}
	defer db2.Close()

	// The personal tables exist and are usable.
	r, err := db2.CreateReminder(ctx, CreateReminderInput{
		OwnerJID: "6281@s.whatsapp.net", ChatJID: "6281@s.whatsapp.net", Text: "x", DueAt: 9_000_000_000_000,
	}, 2_000_000)
	if err != nil {
		t.Fatalf("create after upgrade: %v", err)
	}
	if !ValidReminderID(r.ReminderID) {
		t.Fatalf("bad id after upgrade: %q", r.ReminderID)
	}
	// The v1 profile row survived untouched (a 1-cost reserve came off the
	// daily allowance, not permanent credits).
	var credits, daily int64
	if err := db2.QueryRow(`SELECT credits, daily_credits FROM user_profiles WHERE jid = ?`,
		"6281@s.whatsapp.net").Scan(&credits, &daily); err != nil {
		t.Fatalf("v1 profile lost: %v", err)
	}
	if credits != 0 || daily != 39 {
		t.Fatalf("profile credits=%d daily=%d, want 0/39 (40 free - 1 reserved)", credits, daily)
	}
	// The v1 ledger reservation survived the upgrade as well.
	var status string
	if err := db2.QueryRow(`SELECT status FROM credit_transactions WHERE tx_id = ?`,
		"tx_v1_seed").Scan(&status); err != nil {
		t.Fatalf("v1 ledger row lost: %v", err)
	}
	if status != "reserved" {
		t.Fatalf("v1 ledger status = %q, want reserved", status)
	}
}

// ── reminder IDs and owner isolation ───────────────────────────────────────

func TestReminderIDShapeAndUniqueness(t *testing.T) {
	db := newTestDB(t)
	seen := map[string]bool{}
	for i := 0; i < 32; i++ {
		r := mustCreateReminder(t, db, "6281@s.whatsapp.net", "x", 9_000_000_000_000, 1_000_000_000_000)
		if !ValidReminderID(r.ReminderID) {
			t.Fatalf("id %q not a valid reminder id", r.ReminderID)
		}
		if seen[r.ReminderID] {
			t.Fatalf("duplicate reminder id %q", r.ReminderID)
		}
		seen[r.ReminderID] = true
	}
	for _, bad := range []string{"", "rmd_", "rmd_GGGGGGGG", "rmd_1234567", "chk_12345678", "rmd_123456789"} {
		if ValidReminderID(bad) {
			t.Fatalf("ValidReminderID(%q) = true, want false", bad)
		}
	}
}

func TestReminderOwnerIsolation(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	a := mustCreateReminder(t, db, "6281@s.whatsapp.net", "a", 9_000_000_000_000, 1_000_000_000_000)

	// Another owner cannot list, complete, or cancel A's reminder.
	list, err := db.ListReminders(ctx, "6282@s.whatsapp.net", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("other owner saw %d reminders, want 0", len(list))
	}
	if err := db.MarkReminderDone(ctx, "6282@s.whatsapp.net", a.ReminderID, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign done: want ErrNotFound, got %v", err)
	}
	if err := db.CancelReminder(ctx, "6282@s.whatsapp.net", a.ReminderID, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign cancel: want ErrNotFound, got %v", err)
	}
	// Owner still sees it unchanged.
	own, err := db.ListReminders(ctx, "6281@s.whatsapp.net", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(own) != 1 || own[0].Status != ReminderPending {
		t.Fatalf("owner reminder changed: %+v", own)
	}
}

func TestReminderDoneAndCancelTransitions(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()

	done := mustCreateReminder(t, db, "6281@s.whatsapp.net", "a", 9_000_000_000_000, 1)
	if err := db.MarkReminderDone(ctx, "6281@s.whatsapp.net", done.ReminderID, 5); err != nil {
		t.Fatal(err)
	}
	// Second done is not found (already done).
	if err := db.MarkReminderDone(ctx, "6281@s.whatsapp.net", done.ReminderID, 6); !errors.Is(err, ErrNotFound) {
		t.Fatalf("double done: want ErrNotFound, got %v", err)
	}

	cancelled := mustCreateReminder(t, db, "6281@s.whatsapp.net", "b", 9_000_000_000_000, 1)
	if err := db.CancelReminder(ctx, "6281@s.whatsapp.net", cancelled.ReminderID, 5); err != nil {
		t.Fatal(err)
	}
	// A sent reminder cannot be cancelled.
	sent := mustCreateReminder(t, db, "6281@s.whatsapp.net", "c", 9_000_000_000_000, 1)
	if _, ok, err := db.ClaimReminder(ctx, sent.ReminderID, 2); err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	if err := db.MarkReminderSent(ctx, sent.ReminderID, 3); err != nil {
		t.Fatal(err)
	}
	if err := db.CancelReminder(ctx, "6281@s.whatsapp.net", sent.ReminderID, 4); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel sent: want ErrNotFound, got %v", err)
	}
}

// ── due lookup, claim, retry, stale ────────────────────────────────────────

func TestDueRemindersOrderingAndBackoff(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	_ = mustCreateReminder(t, db, "6281@s.whatsapp.net", "late", 3_000, 1)
	_ = mustCreateReminder(t, db, "6281@s.whatsapp.net", "early", 1_000, 1)
	_ = mustCreateReminder(t, db, "6281@s.whatsapp.net", "future", 10_000, 1)

	due, err := db.DueReminders(ctx, 5_000, 25)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 2 || due[0].Text != "early" || due[1].Text != "late" {
		t.Fatalf("due order wrong: %+v", due)
	}

	// A pending row whose next_attempt_at is in the future is skipped.
	r := mustCreateReminder(t, db, "6281@s.whatsapp.net", "backoff", 2_000, 1)
	if _, ok, err := db.ClaimReminder(ctx, r.ReminderID, 2_000); err != nil || !ok {
		t.Fatalf("claim backoff: ok=%v err=%v", ok, err)
	}
	if err := db.ReleaseReminderFailure(ctx, r.ReminderID, "blocked", 9_000, 2_100); err != nil {
		t.Fatal(err)
	}
	due, err = db.DueReminders(ctx, 5_000, 25)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range due {
		if d.ReminderID == r.ReminderID {
			t.Fatalf("backoff reminder surfaced before next_attempt_at")
		}
	}
	// After the backoff window it reappears with attempts=1.
	due, err = db.DueReminders(ctx, 9_500, 25)
	if err != nil {
		t.Fatal(err)
	}
	var found *Reminder
	for i := range due {
		if due[i].ReminderID == r.ReminderID {
			found = &due[i]
		}
	}
	if found == nil || found.Attempts != 1 || found.Status != ReminderPending {
		t.Fatalf("backoff reminder not retried correctly: %+v", found)
	}
}

func TestClaimIsExclusive(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	r := mustCreateReminder(t, db, "6281@s.whatsapp.net", "a", 1_000, 1)

	if _, ok, err := db.ClaimReminder(ctx, r.ReminderID, 2); err != nil || !ok {
		t.Fatalf("first claim: ok=%v err=%v", ok, err)
	}
	if _, ok, err := db.ClaimReminder(ctx, r.ReminderID, 2); err != nil || ok {
		t.Fatalf("second claim should fail: ok=%v err=%v", ok, err)
	}
}

func TestConcurrentClaimOnlyOneWins(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	r := mustCreateReminder(t, db, "6281@s.whatsapp.net", "a", 1_000, 1)

	const workers = 12
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			_, ok, err := db.ClaimReminder(ctx, r.ReminderID, 2)
			if err != nil {
				t.Errorf("claim: %v", err)
				return
			}
			if ok {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("claim wins = %d, want exactly 1", wins)
	}
}

func TestFailureExhaustionMarksFailed(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	r := mustCreateReminder(t, db, "6281@s.whatsapp.net", "a", 1_000, 1)
	for i := 1; i <= MaxReminderSendAttempts; i++ {
		if _, ok, err := db.ClaimReminder(ctx, r.ReminderID, int64(2*i)); err != nil || !ok {
			t.Fatalf("claim %d: ok=%v err=%v", i, ok, err)
		}
		if err := db.ReleaseReminderFailure(ctx, r.ReminderID, "blocked", int64(2*i+1), int64(2*i)); err != nil {
			t.Fatal(err)
		}
	}
	// After the final attempt the row is failed and no longer due.
	due, err := db.DueReminders(ctx, 1_000_000, 25)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 0 {
		t.Fatalf("failed reminder still due: %+v", due)
	}
	list, err := db.ListReminders(ctx, "6281@s.whatsapp.net", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Status != ReminderFailed || list[0].Attempts != MaxReminderSendAttempts {
		t.Fatalf("failed state wrong: %+v", list)
	}
}

func TestCancelDuringSendDoesNotResurrect(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()

	// Owner cancels while a send is in flight (row already 'sending'): the
	// post-send mark/release must not flip it back to sent or pending.
	r := mustCreateReminder(t, db, "6281@s.whatsapp.net", "a", 1_000, 1)
	if _, ok, err := db.ClaimReminder(ctx, r.ReminderID, 2); err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	if err := db.CancelReminder(ctx, "6281@s.whatsapp.net", r.ReminderID, 3); err != nil {
		t.Fatalf("cancel sending: %v", err)
	}
	// Both finalizers are no-ops on the cancelled row.
	if err := db.MarkReminderSent(ctx, r.ReminderID, 4); err != nil {
		t.Fatal(err)
	}
	if err := db.ReleaseReminderFailure(ctx, r.ReminderID, "blocked", 5, 4); err != nil {
		t.Fatal(err)
	}
	if due, err := db.DueReminders(ctx, 1_000_000, 25); err != nil || len(due) != 0 {
		t.Fatalf("cancelled row became due: %+v err=%v", due, err)
	}
	// The cancelled row is not resurrected into the pending list.
	list, err := db.ListReminders(ctx, "6281@s.whatsapp.net", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("cancelled row resurrected by late finalizer: %+v", list)
	}
	// A repeat cancel is now a no-op (already cancelled), not a resurrection.
	if err := db.CancelReminder(ctx, "6281@s.whatsapp.net", r.ReminderID, 6); !errors.Is(err, ErrNotFound) {
		t.Fatalf("repeat cancel: want ErrNotFound, got %v", err)
	}
}

func TestReminderPersistsParityFields(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	r := mustCreateReminder(t, db, "6281@s.whatsapp.net", "a", 1_000, 1)
	if r.TimeZone != "Asia/Jakarta" {
		t.Fatalf("default timezone = %q, want Asia/Jakarta (v1 parity)", r.TimeZone)
	}
	// sent_at/time_zone round-trip through the row (v1 stored both).
	if _, ok, err := db.ClaimReminder(ctx, r.ReminderID, 2); err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	if err := db.MarkReminderSent(ctx, r.ReminderID, 42); err != nil {
		t.Fatal(err)
	}
	var sentAt int64
	var tz string
	if err := db.QueryRow(`SELECT sent_at, time_zone FROM personal_reminders WHERE reminder_id = ?`,
		r.ReminderID).Scan(&sentAt, &tz); err != nil {
		t.Fatal(err)
	}
	if sentAt != 42 || tz != "Asia/Jakarta" {
		t.Fatalf("sent_at=%d time_zone=%q, want 42/Asia/Jakarta", sentAt, tz)
	}
}

func TestCreateRejectsEmptyOwner(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()

	// An empty owner/chat key would make the row readable by any caller passing
	// "" — v1 rejected it, and so must the store trust boundary.
	if _, err := db.CreateReminder(ctx, CreateReminderInput{
		OwnerJID: "", ChatJID: "x@s.whatsapp.net", Text: "a", DueAt: 9_000_000_000_000,
	}, 1); !errors.Is(err, ErrInvalidOwner) {
		t.Fatalf("empty owner reminder: want ErrInvalidOwner, got %v", err)
	}
	if _, err := db.CreateReminder(ctx, CreateReminderInput{
		OwnerJID: "x@s.whatsapp.net", ChatJID: "", Text: "a", DueAt: 9_000_000_000_000,
	}, 1); !errors.Is(err, ErrInvalidOwner) {
		t.Fatalf("empty chat reminder: want ErrInvalidOwner, got %v", err)
	}
	if _, err := db.CreateChecklist(ctx, "", "Belanja", []string{"x"}, 1); !errors.Is(err, ErrInvalidOwner) {
		t.Fatalf("empty owner checklist: want ErrInvalidOwner, got %v", err)
	}

	// Nothing was persisted under the empty key.
	list, err := db.ListReminders(ctx, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("empty-owner reminders persisted: %+v", list)
	}
	if lists, err := db.ListChecklists(ctx, "", 10); err != nil || len(lists) != 0 {
		t.Fatalf("empty-owner checklists persisted: %+v err=%v", lists, err)
	}
}

func TestRecoverStaleClaims(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	r := mustCreateReminder(t, db, "6281@s.whatsapp.net", "a", 1_000, 1)

	// Claimed long ago → recovered.
	if _, ok, err := db.ClaimReminder(ctx, r.ReminderID, 1_000); err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	n, err := db.RecoverStaleReminders(ctx, 1_000+ReminderStaleClaimAfterMS, 5_000)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("recovered = %d, want 1", n)
	}
	due, err := db.DueReminders(ctx, 5_000, 25)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 {
		t.Fatalf("recovered reminder not due again: %+v", due)
	}

	// A freshly claimed row is not recovered.
	r2 := mustCreateReminder(t, db, "6281@s.whatsapp.net", "b", 1_000, 1)
	if _, ok, err := db.ClaimReminder(ctx, r2.ReminderID, 9_000); err != nil || !ok {
		t.Fatalf("claim2: ok=%v err=%v", ok, err)
	}
	n, err = db.RecoverStaleReminders(ctx, 9_001-ReminderStaleClaimAfterMS, 9_001)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("recovered fresh row = %d, want 0", n)
	}
}

// ── cap enforcement ────────────────────────────────────────────────────────

func TestReminderCapEnforced(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	for i := 0; i < MaxActiveReminders; i++ {
		mustCreateReminder(t, db, "6281@s.whatsapp.net", fmt.Sprintf("r%d", i), 9_000_000_000_000, 1)
	}
	_, err := db.CreateReminder(ctx, CreateReminderInput{
		OwnerJID: "6281@s.whatsapp.net", ChatJID: "6281@s.whatsapp.net", Text: "over", DueAt: 9_000_000_000_000,
	}, 1)
	if !errors.Is(err, ErrPersonalCapReached) {
		t.Fatalf("cap: want ErrPersonalCapReached, got %v", err)
	}
	// Another owner is unaffected by the cap.
	if _, err := db.CreateReminder(ctx, CreateReminderInput{
		OwnerJID: "6282@s.whatsapp.net", ChatJID: "6282@s.whatsapp.net", Text: "ok", DueAt: 9_000_000_000_000,
	}, 1); err != nil {
		t.Fatalf("other owner create: %v", err)
	}
	// Completing one frees a slot.
	list, err := db.ListReminders(ctx, "6281@s.whatsapp.net", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.MarkReminderDone(ctx, "6281@s.whatsapp.net", list[0].ReminderID, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateReminder(ctx, CreateReminderInput{
		OwnerJID: "6281@s.whatsapp.net", ChatJID: "6281@s.whatsapp.net", Text: "after", DueAt: 9_000_000_000_000,
	}, 3); err != nil {
		t.Fatalf("create after freeing slot: %v", err)
	}
}

func TestConcurrentReminderCreateRespectsCap(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	// One slot left; many concurrent creates must not all land.
	for i := 0; i < MaxActiveReminders-1; i++ {
		mustCreateReminder(t, db, "6281@s.whatsapp.net", fmt.Sprintf("r%d", i), 9_000_000_000_000, 1)
	}

	const workers = 10
	var wg sync.WaitGroup
	var mu sync.Mutex
	created := 0
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			_, err := db.CreateReminder(ctx, CreateReminderInput{
				OwnerJID: "6281@s.whatsapp.net", ChatJID: "6281@s.whatsapp.net", Text: "x", DueAt: 9_000_000_000_000,
			}, 1)
			if err == nil {
				mu.Lock()
				created++
				mu.Unlock()
				return
			}
			if !errors.Is(err, ErrPersonalCapReached) {
				t.Errorf("unexpected create error: %v", err)
			}
		}()
	}
	wg.Wait()
	if created != 1 {
		t.Fatalf("created = %d, want exactly 1 (cap respected under concurrency)", created)
	}
}

// ── checklist ──────────────────────────────────────────────────────────────

func TestChecklistCreateListAndOwnership(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	c, err := db.CreateChecklist(ctx, "6281@s.whatsapp.net", "Belanja", []string{"beras", "telur"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !ValidChecklistID(c.ChecklistID) {
		t.Fatalf("bad checklist id %q", c.ChecklistID)
	}
	if len(c.Items) != 2 || c.Items[0].Position != 1 || c.Items[1].Text != "telur" {
		t.Fatalf("items wrong: %+v", c.Items)
	}

	// Foreign owner sees nothing and cannot tick or archive.
	if got, err := db.ListChecklists(ctx, "6282@s.whatsapp.net", 10); err != nil || len(got) != 0 {
		t.Fatalf("foreign list = %+v err=%v", got, err)
	}
	if _, err := db.MarkChecklistItemDone(ctx, "6282@s.whatsapp.net", c.ChecklistID, 1, 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign tick: want ErrNotFound, got %v", err)
	}
	if err := db.ArchiveChecklist(ctx, "6282@s.whatsapp.net", c.ChecklistID, 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign archive: want ErrNotFound, got %v", err)
	}
}

func TestChecklistItemDoneAndCompletion(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	c, err := db.CreateChecklist(ctx, "6281@s.whatsapp.net", "Belanja", []string{"a", "b"}, 1)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := db.MarkChecklistItemDone(ctx, "6281@s.whatsapp.net", c.ChecklistID, 5, 2); !errors.Is(err, ErrItemOutOfRange) {
		t.Fatalf("out of range: want ErrItemOutOfRange, got %v", err)
	}
	got, err := db.MarkChecklistItemDone(ctx, "6281@s.whatsapp.net", c.ChecklistID, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Items[0].Done || got.Items[1].Done || got.Status != ChecklistActive {
		t.Fatalf("partial tick wrong: %+v", got)
	}
	got, err = db.MarkChecklistItemDone(ctx, "6281@s.whatsapp.net", c.ChecklistID, 2, 4)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != ChecklistDone {
		t.Fatalf("all done status = %q, want done", got.Status)
	}
	// A done checklist drops out of the active list.
	list, err := db.ListChecklists(ctx, "6281@s.whatsapp.net", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("done checklist still active: %+v", list)
	}
	// Archive accepts a done checklist.
	if err := db.ArchiveChecklist(ctx, "6281@s.whatsapp.net", c.ChecklistID, 5); err != nil {
		t.Fatalf("archive done: %v", err)
	}
}

func TestChecklistCapEnforced(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	for i := 0; i < MaxActiveChecklists; i++ {
		if _, err := db.CreateChecklist(ctx, "6281@s.whatsapp.net", fmt.Sprintf("c%d", i), []string{"x"}, 1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.CreateChecklist(ctx, "6281@s.whatsapp.net", "over", []string{"x"}, 1); !errors.Is(err, ErrPersonalCapReached) {
		t.Fatalf("cap: want ErrPersonalCapReached, got %v", err)
	}
	if _, err := db.CreateChecklist(ctx, "6282@s.whatsapp.net", "ok", []string{"x"}, 1); err != nil {
		t.Fatalf("other owner: %v", err)
	}
}

// ── restart / persistence ──────────────────────────────────────────────────

func TestPersonalDataSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.sqlite")
	ctx := context.Background()

	db1, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatal(err)
	}
	rem := mustCreateReminder(t, db1, "6281@s.whatsapp.net", "minum obat", 9_000_000_000_000, 1)
	chk, err := db1.CreateChecklist(ctx, "6281@s.whatsapp.net", "Belanja", []string{"beras", "telur"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := db1.Close(); err != nil {
		t.Fatal(err)
	}

	db2, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()

	list, err := db2.ListReminders(ctx, "6281@s.whatsapp.net", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ReminderID != rem.ReminderID || list[0].Text != "minum obat" {
		t.Fatalf("reminder lost across reopen: %+v", list)
	}
	lists, err := db2.ListChecklists(ctx, "6281@s.whatsapp.net", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(lists) != 1 || lists[0].ChecklistID != chk.ChecklistID || len(lists[0].Items) != 2 {
		t.Fatalf("checklist lost across reopen: %+v", lists)
	}

	// The migration is idempotent: still exactly one row per migration.
	var versions int
	if err := db2.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if versions != len(migrations) {
		t.Fatalf("migration rows = %d, want %d", versions, len(migrations))
	}
}

func TestPersonalSchemaIndexesPresent(t *testing.T) {
	db := newTestDB(t)
	rows, err := db.QueryContext(context.Background(),
		`SELECT name FROM sqlite_master WHERE type='index' AND name LIKE 'idx_personal_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	joined := strings.Join(names, ",")
	for _, want := range []string{
		"idx_personal_reminders_owner", "idx_personal_reminders_due",
		"idx_personal_reminders_stale", "idx_personal_checklists_owner",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing index %q (have %s)", want, joined)
		}
	}
}

// TestListRemindersPageCoversEveryRow proves the offset page is the reachability
// fix for failed reminders: the active cap never counts them, so a widened LIMIT
// could strand rows past it. Identical due_at/created_at rows also exercise the
// reminder_id tie-break so pages cannot overlap or skip a row.
func TestListRemindersPageCoversEveryRow(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	const owner = "6281@s.whatsapp.net"

	for i := 0; i < 4; i++ {
		mustCreateReminder(t, db, owner, fmt.Sprintf("tie-%d", i), 1_000, 1)
	}
	for i := 0; i < 2; i++ {
		mustCreateReminder(t, db, owner, fmt.Sprintf("later-%d", i), 2_000, 1)
	}
	// Drive one row to 'failed' through the real claim/release path.
	failed := mustCreateReminder(t, db, owner, "failed", 3_000, 1)
	for i := 1; i <= MaxReminderSendAttempts; i++ {
		if _, ok, err := db.ClaimReminder(ctx, failed.ReminderID, int64(10*i)); err != nil || !ok {
			t.Fatalf("claim %d: ok=%v err=%v", i, ok, err)
		}
		if err := db.ReleaseReminderFailure(ctx, failed.ReminderID, "blocked", int64(10*i+1), int64(10*i)); err != nil {
			t.Fatalf("release %d: %v", i, err)
		}
	}

	full, err := db.ListReminders(ctx, owner, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(full) != 7 {
		t.Fatalf("full list = %d rows, want 7", len(full))
	}
	if full[len(full)-1].Status != ReminderFailed {
		t.Fatalf("last row status = %q, want failed", full[len(full)-1].Status)
	}

	var paged []string
	for offset := 0; offset <= len(full); offset += 3 {
		page, err := db.ListRemindersPage(ctx, owner, 3, offset)
		if err != nil {
			t.Fatalf("page offset %d: %v", offset, err)
		}
		for _, r := range page {
			paged = append(paged, r.ReminderID)
		}
	}
	want := make([]string, len(full))
	for i, r := range full {
		want[i] = r.ReminderID
	}
	if strings.Join(paged, ",") != strings.Join(want, ",") {
		t.Fatalf("paged order = %v, want %v", paged, want)
	}

	// Backward compatibility: ListReminders is the zero-offset page.
	head, err := db.ListReminders(ctx, owner, 3)
	if err != nil || len(head) != 3 || head[0].ReminderID != want[0] || head[2].ReminderID != want[2] {
		t.Fatalf("ListReminders head mismatch: %+v err=%v", head, err)
	}
	// An offset past the end is an empty page, not a repeated one.
	if page, err := db.ListRemindersPage(ctx, owner, 3, len(full)); err != nil || len(page) != 0 {
		t.Fatalf("offset past end: %d rows, err=%v", len(page), err)
	}
	// Non-positive bounds fall back to the same defaults ListReminders uses.
	if def, err := db.ListRemindersPage(ctx, owner, 0, 0); err != nil || len(def) != len(full) {
		t.Fatalf("default limit page = %d rows, err=%v", len(def), err)
	}
	if neg, err := db.ListRemindersPage(ctx, owner, 3, -5); err != nil || len(neg) != 3 || neg[0].ReminderID != want[0] {
		t.Fatalf("negative offset not clamped: %+v err=%v", neg, err)
	}
}
