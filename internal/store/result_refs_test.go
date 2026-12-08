package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func resultRefFixture(chat, user, messageID string, ordinal int) ResultRef {
	return ResultRef{
		ChatJID:      chat,
		RequesterJID: user,
		MessageID:    messageID,
		Command:      "gis",
		Kind:         "image",
		Summary:      "kucing oren lucu",
		SourceURL:    "https://example.com/p/1",
		ItemOrdinal:  ordinal,
	}
}

func countResultRefs(t *testing.T, db *DB, chat, user string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM result_refs WHERE chat_jid = ? AND requester_jid = ?`,
		chat, user).Scan(&n); err != nil {
		t.Fatalf("count refs: %v", err)
	}
	return n
}

func TestResultRefRecordLookupAndScope(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	const chat = "120363000000000041@g.us"
	const user = "628333@s.whatsapp.net"

	rec := resultRefFixture(chat, user, "m1", 2)
	rec.Summary = "  kucing   oren\n lucu "
	if err := db.AppendResultRef(ctx, rec); err != nil {
		t.Fatalf("append: %v", err)
	}
	got, err := db.ResultRefsForMessage(ctx, chat, user, "m1")
	if err != nil || len(got) != 1 {
		t.Fatalf("for message: rows=%v err=%v", got, err)
	}
	if got[0].RequesterJID != user || got[0].ItemOrdinal != 2 || got[0].Kind != "image" ||
		got[0].Summary != "kucing oren lucu" || got[0].SourceURL != "https://example.com/p/1" ||
		got[0].CreatedAt == 0 {
		t.Fatalf("row = %+v", got[0])
	}

	recent, err := db.ListResultRefs(ctx, chat, user)
	if err != nil || len(recent) != 1 || recent[0].MessageID != "m1" {
		t.Fatalf("list: rows=%v err=%v", recent, err)
	}
	if other, err := db.ListResultRefs(ctx, chat, "628999@s.whatsapp.net"); err != nil || len(other) != 0 {
		t.Fatalf("foreign requester rows = %v err=%v", other, err)
	}
	if other, err := db.ResultRefsForMessage(ctx, "other@g.us", user, "m1"); err != nil || len(other) != 0 {
		t.Fatalf("foreign chat rows = %v err=%v", other, err)
	}
	// Exact quoted lookup is requester-scoped in SQL: another speaker quoting
	// this message never resolves its summary.
	if other, err := db.ResultRefsForMessage(ctx, chat, "628999@s.whatsapp.net", "m1"); err != nil || len(other) != 0 {
		t.Fatalf("foreign requester quoted rows = %v err=%v", other, err)
	}

	// Same message id + ordinal is idempotent: a retried capture cannot duplicate
	// or rewrite the stored item.
	dup := rec
	dup.Summary = "rewritten"
	if err := db.AppendResultRef(ctx, dup); err != nil {
		t.Fatalf("duplicate append: %v", err)
	}
	got, _ = db.ResultRefsForMessage(ctx, chat, user, "m1")
	if len(got) != 1 || got[0].Summary != "kucing oren lucu" {
		t.Fatalf("duplicate append changed the row: %+v", got)
	}
}

func TestResultRefValidationAndSanitizing(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	const chat = "120363000000000042@g.us"
	const user = "628444@s.whatsapp.net"

	bad := []ResultRef{
		{ChatJID: chat, MessageID: "x", Command: "gis", Kind: "image", ItemOrdinal: 1},
		{ChatJID: chat, RequesterJID: user, Command: "gis", Kind: "image", ItemOrdinal: 1},
		{ChatJID: chat, RequesterJID: user, MessageID: "x", Kind: "image", ItemOrdinal: 1},
		{ChatJID: chat, RequesterJID: user, MessageID: "x", Command: "gis", ItemOrdinal: 1},
		{ChatJID: chat, RequesterJID: user, MessageID: "x", Command: "gis", Kind: "image"},
	}
	for i, rec := range bad {
		if err := db.AppendResultRef(ctx, rec); !errors.Is(err, ErrResultRefInvalid) {
			t.Fatalf("case %d err = %v, want ErrResultRefInvalid (missing identity or ordinal)", i, err)
		}
	}

	// A malformed provider URL is dropped, not an error: the send is already
	// accepted and must never fail because of metadata.
	rec := resultRefFixture(chat, user, "u1", 1)
	rec.SourceURL = "javascript:alert(1)"
	if err := db.AppendResultRef(ctx, rec); err != nil {
		t.Fatalf("append bad url: %v", err)
	}
	got, _ := db.ResultRefsForMessage(ctx, chat, user, "u1")
	if len(got) != 1 || got[0].SourceURL != "" {
		t.Fatalf("bad url kept: %+v", got)
	}
	rec = resultRefFixture(chat, user, "u2", 1)
	rec.SourceURL = "https://user:pass@example.com/x"
	if err := db.AppendResultRef(ctx, rec); err != nil {
		t.Fatalf("append credential url: %v", err)
	}
	got, _ = db.ResultRefsForMessage(ctx, chat, user, "u2")
	if len(got) != 1 || got[0].SourceURL != "" {
		t.Fatalf("credential url kept: %+v", got)
	}
}

// TestResultRefPersistedCapAndStableOrdinals proves the <=8 cap is enforced in
// storage (not just the prompt) and that survivors keep their original numbers.
func TestResultRefPersistedCapAndStableOrdinals(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	const chat = "120363000000000043@g.us"
	const user = "628555@s.whatsapp.net"

	for _, msg := range []string{"g1", "g2", "g3"} {
		for ord := 1; ord <= 3; ord++ {
			rec := resultRefFixture(chat, user, msg, ord)
			rec.Summary = fmt.Sprintf("%s item %d", msg, ord)
			if err := db.AppendResultRef(ctx, rec); err != nil {
				t.Fatalf("append %s/%d: %v", msg, ord, err)
			}
		}
	}
	if n := countResultRefs(t, db, chat, user); n != MaxResultRefsPerRequester {
		t.Fatalf("persisted rows = %d, want %d", n, MaxResultRefsPerRequester)
	}
	// Newest groups are kept whole first; the oldest group loses its highest
	// ordinals. No surviving row is renumbered.
	g3, err := db.ResultRefsForMessage(ctx, chat, user, "g3")
	if err != nil || len(g3) != 3 {
		t.Fatalf("g3 rows=%v err=%v, want whole newest group", g3, err)
	}
	g2, err := db.ResultRefsForMessage(ctx, chat, user, "g2")
	if err != nil || len(g2) != 3 || g2[1].ItemOrdinal != 2 || g2[1].Summary != "g2 item 2" {
		t.Fatalf("g2 rows=%v err=%v", g2, err)
	}
	g1, err := db.ResultRefsForMessage(ctx, chat, user, "g1")
	if err != nil || len(g1) != 2 || g1[0].ItemOrdinal != 1 || g1[1].ItemOrdinal != 2 {
		t.Fatalf("g1 rows=%v err=%v, want ordinals 1,2 only", g1, err)
	}

	// One oversized single result (12 items) keeps exactly the lowest 8 item
	// numbers; the rest are not persisted at all.
	const big = "big"
	for ord := 1; ord <= 12; ord++ {
		rec := resultRefFixture(chat, user, big, ord)
		rec.Summary = fmt.Sprintf("big item %d", ord)
		if err := db.AppendResultRef(ctx, rec); err != nil {
			t.Fatalf("append big/%d: %v", ord, err)
		}
	}
	rows, err := db.ResultRefsForMessage(ctx, chat, user, big)
	if err != nil || len(rows) != MaxResultRefsPerRequester {
		t.Fatalf("big rows=%d err=%v, want %d", len(rows), err, MaxResultRefsPerRequester)
	}
	for i, row := range rows {
		if row.ItemOrdinal != i+1 {
			t.Fatalf("big item %d kept ordinal %d, want %d", i, row.ItemOrdinal, i+1)
		}
	}
	if n := countResultRefs(t, db, chat, user); n != MaxResultRefsPerRequester {
		t.Fatalf("persisted rows after oversized batch = %d, want %d", n, MaxResultRefsPerRequester)
	}
	if rows, _ := db.ResultRefsForMessage(ctx, chat, user, "g2"); len(rows) != 0 {
		t.Fatalf("older result survived an oversized newer batch: %v", rows)
	}
}

func TestResultRefExpiryAndForget(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	const chat = "120363000000000044@g.us"
	const user = "628666@s.whatsapp.net"

	if err := db.AppendResultRef(ctx, resultRefFixture(chat, user, "live", 1)); err != nil {
		t.Fatalf("append live: %v", err)
	}
	if err := db.AppendResultRef(ctx, resultRefFixture(chat, "628777@s.whatsapp.net", "foreign", 1)); err != nil {
		t.Fatalf("append foreign: %v", err)
	}

	removed, err := db.DeleteResultRefs(ctx, chat, user)
	if err != nil || removed != 1 {
		t.Fatalf("delete requester: removed=%d err=%v", removed, err)
	}
	if rows, _ := db.ResultRefsForMessage(ctx, chat, user, "live"); len(rows) != 0 {
		t.Fatalf("forgotten row still present: %v", rows)
	}
	if rows, _ := db.ResultRefsForMessage(ctx, chat, "628777@s.whatsapp.net", "foreign"); len(rows) != 1 {
		t.Fatal("scoped forget removed another requester's row")
	}

	if err := db.AppendResultRef(ctx, resultRefFixture(chat, user, "old", 1)); err != nil {
		t.Fatalf("append old: %v", err)
	}
	old := nowMillis() - ResultRefTTL.Milliseconds() - 1000
	execBotAction(t, db, `UPDATE result_refs SET created_at = ? WHERE chat_jid = ? AND message_id = ?`,
		old, chat, "old")
	if rows, err := db.ResultRefsForMessage(ctx, chat, user, "old"); err != nil || len(rows) != 0 {
		t.Fatalf("expired row visible: rows=%v err=%v", rows, err)
	}
}

// TestDeleteExpiredResultRefsMultipleScopesAndCancel proves the physical purge
// reclaims old rows across every chat/requester scope while keeping live rows,
// and that a canceled context aborts without deleting anything.
func TestDeleteExpiredResultRefsMultipleScopesAndCancel(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	const chatA = "120363000000000045@g.us"
	const chatB = "120363000000000046@g.us"
	const userA = "628888@s.whatsapp.net"
	const userB = "628999@s.whatsapp.net"

	seed := func(chat, user, msg string) {
		t.Helper()
		if err := db.AppendResultRef(ctx, resultRefFixture(chat, user, msg, 1)); err != nil {
			t.Fatalf("append %s: %v", msg, err)
		}
	}
	seed(chatA, userA, "liveA")
	seed(chatB, userB, "liveB")
	seed(chatA, userA, "oldA")
	seed(chatB, userB, "oldB")
	old := nowMillis() - ResultRefTTL.Milliseconds() - 1000
	execBotAction(t, db, `UPDATE result_refs SET created_at = ? WHERE message_id IN ('oldA','oldB')`, old)

	removed, err := db.DeleteExpiredResultRefs(ctx, time.Now())
	if err != nil || removed != 2 {
		t.Fatalf("purge removed=%d err=%v, want 2", removed, err)
	}
	for _, tc := range []struct{ chat, user, msg string }{
		{chatA, userA, "liveA"}, {chatB, userB, "liveB"},
	} {
		if rows, _ := db.ResultRefsForMessage(ctx, tc.chat, tc.user, tc.msg); len(rows) != 1 {
			t.Fatalf("live row %s dropped by purge", tc.msg)
		}
	}
	for _, tc := range []struct{ chat, user, msg string }{
		{chatA, userA, "oldA"}, {chatB, userB, "oldB"},
	} {
		if rows, _ := db.ResultRefsForMessage(ctx, tc.chat, tc.user, tc.msg); len(rows) != 0 {
			t.Fatalf("old row %s survived purge", tc.msg)
		}
	}

	// Canceled context aborts the purge and deletes nothing.
	seed(chatA, userA, "oldCancel")
	execBotAction(t, db, `UPDATE result_refs SET created_at = ? WHERE message_id = 'oldCancel'`, old)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.DeleteExpiredResultRefs(cctx, time.Now()); err == nil {
		t.Fatal("canceled purge returned nil error")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM result_refs WHERE message_id = 'oldCancel'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("canceled purge deleted the row: n=%d err=%v", n, err)
	}
}
