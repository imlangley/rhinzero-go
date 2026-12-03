package dispatch

// Local dispatcher benchmarks: real guard/reserve/commit/refund pipeline over a
// temp SQLite ledger and fake outbound messenger. No network or WA client.

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

const localBenchGrant = 1_000_000

// localBenchReply is a bounded outbound sink: counters + last body only.
type localBenchReply struct {
	replies, reacts, revokes, sends int
	lastText                        string
}

func (m *localBenchReply) ReplyText(_ context.Context, _, _, _, text string) error {
	m.replies++
	m.lastText = text
	return nil
}
func (m *localBenchReply) React(context.Context, string, string, string) error {
	m.reacts++
	return nil
}
func (m *localBenchReply) RevokeMessage(context.Context, string, string, string) error {
	m.revokes++
	return nil
}
func (m *localBenchReply) Send(context.Context, string, *waE2E.Message) error { m.sends++; return nil }

type localBenchPipeline struct {
	d    *Dispatcher
	db   *store.DB
	msgr *localBenchReply
}

func newLocalBenchPipeline(tb testing.TB, dedupe bool, specs ...RouteSpec) *localBenchPipeline {
	tb.Helper()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(tb.TempDir(), "app-data.sqlite")})
	if err != nil {
		tb.Fatalf("store open: %v", err)
	}
	tb.Cleanup(func() { _ = db.Close() })
	if _, err := db.GetOrCreateProfile(context.Background(), userJID, "Tester"); err != nil {
		tb.Fatalf("profile: %v", err)
	}
	reg := NewRegistry()
	for _, spec := range specs {
		if err := reg.Register(spec); err != nil {
			tb.Fatalf("register %s: %v", spec.Name, err)
		}
	}
	p := &localBenchPipeline{db: db, msgr: &localBenchReply{}}
	p.d = &Dispatcher{
		Router:  reg.Freeze(),
		Credits: credits.NewService(db),
		DB:      db,
		Reply:   p.msgr,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Owner:   func(senderJID, _ string) bool { return strings.HasPrefix(senderJID, ownPrefix) },
		Config:  func() bool { return true },
		Groups:  &fakeGroups{banned: map[string]bool{}},
	}
	if dedupe {
		p.d.Deduper = ingest.NewDeduper(0, 0, 0)
	}
	return p
}

func (p *localBenchPipeline) grant(tb testing.TB) {
	tb.Helper()
	// Fixed seed, never b.N: a benchmark loop must not grant itself into a
	// different balance/daily-cap regime per iteration.
	if err := p.db.AddCredits(context.Background(), userJID, localBenchGrant); err != nil {
		tb.Fatalf("add credits: %v", err)
	}
	// Spend only the permanent bucket so a paid assertion observes a real debit.
	w := credits.WIBWindow(time.Now())
	if err := p.db.SetDailyCredits(context.Background(), userJID, 0, w.Key); err != nil {
		tb.Fatalf("drain daily: %v", err)
	}
}

func (p *localBenchPipeline) clearLedger(tb testing.TB) {
	tb.Helper()
	if err := p.db.WriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM credit_transactions`)
		return err
	}); err != nil {
		tb.Fatalf("clear ledger: %v", err)
	}
}

func (p *localBenchPipeline) balance(tb testing.TB) int64 {
	tb.Helper()
	prof, err := p.db.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		tb.Fatalf("balance: %v", err)
	}
	return prof.Credits
}

func (p *localBenchPipeline) ledger(tb testing.TB) (status string, cost, refunded int64, rows int) {
	tb.Helper()
	if err := p.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&rows); err != nil {
		tb.Fatalf("ledger rows: %v", err)
	}
	if rows == 0 {
		return "", 0, 0, 0
	}
	if err := p.db.QueryRow(`SELECT status, cost, refunded FROM credit_transactions`).Scan(&status, &cost, &refunded); err != nil {
		tb.Fatalf("ledger row: %v", err)
	}
	return status, cost, refunded, rows
}

func BenchmarkLocalDispatchNoopSuccess(b *testing.B) {
	p := newLocalBenchPipeline(b, false, RouteSpec{Name: "menu", Category: "umum", Handler: func(_ context.Context, cc *CommandContext) error { cc.MarkEffect(); return nil }})
	p.grant(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := p.d.Dispatch(context.Background(), dmEnv("noop-"+strconv.Itoa(i), "menu"), time.Now()); got != ResultOK {
			b.Fatalf("result = %v, want OK", got)
		}
	}
}

func BenchmarkLocalDispatchReserveCommit(b *testing.B) {
	cost := int64(credits.CommandCost("rhin").Cost)
	if cost <= 0 {
		b.Fatalf("CommandCost(rhin) = %d, want a real paid trigger", cost)
	}
	handler := func(ctx context.Context, cc *CommandContext) error { cc.MarkEffect(); return nil }
	p := newLocalBenchPipeline(b, false, RouteSpec{Name: "rhin", Category: "ai", Handler: handler})
	p.grant(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		p.clearLedger(b)
		before := p.balance(b)
		b.StartTimer()
		env := dmEnv("paid-"+strconv.Itoa(i), "rhin")
		if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
			b.Fatalf("result = %v, want OK", got)
		}
		b.StopTimer()
		status, gotCost, refunded, rows := p.ledger(b)
		if status != "committed" || gotCost != cost || refunded != 0 || rows != 1 {
			b.Fatalf("ledger = {%s cost:%d refunded:%d rows:%d}, want committed cost %d one row", status, gotCost, refunded, rows, cost)
		}
		if after := p.balance(b); after != before-cost {
			b.Fatalf("balance = %d, want %d (real debit)", after, before-cost)
		}
		b.StartTimer()
	}
}

func BenchmarkLocalDispatchRefundOnce(b *testing.B) {
	cost := int64(credits.CommandCost("rhin").Cost)
	if cost <= 0 {
		b.Fatalf("CommandCost(rhin) = %d, want a real paid trigger", cost)
	}
	handler := func(ctx context.Context, cc *CommandContext) error { return errors.New("synthetic handler failure") }
	p := newLocalBenchPipeline(b, false, RouteSpec{Name: "rhin", Category: "ai", Handler: handler})
	p.grant(b)
	start := p.balance(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		p.clearLedger(b)
		b.StartTimer()
		env := dmEnv("refund-"+strconv.Itoa(i), "rhin")
		if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultFailed {
			b.Fatalf("result = %v, want failed", got)
		}
		b.StopTimer()
		status, gotCost, refunded, rows := p.ledger(b)
		if status != "refunded" || gotCost != cost || refunded != cost || rows != 1 {
			b.Fatalf("ledger = {%s cost:%d refunded:%d rows:%d}, want refunded cost %d one row", status, gotCost, refunded, rows, cost)
		}
		if after := p.balance(b); after != start {
			b.Fatalf("balance = %d, want restored %d", after, start)
		}
		b.StartTimer()
	}
}

func BenchmarkLocalDispatchGuardRejected(b *testing.B) {
	p := newLocalBenchPipeline(b, false, RouteSpec{Name: "owneronly", Category: "owner", OwnerOnly: true,
		Handler: func(context.Context, *CommandContext) error { b.Fatal("handler ran for non-owner"); return nil }})
	env := dmEnv("guard", "owneronly")
	// Explicit guard benchmark: non-owner rejection is the measured behavior.
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		env.MessageID = "guard-" + strconv.Itoa(i)
		if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultGuardRejected {
			b.Fatalf("result = %v, want guard rejected", got)
		}
	}
}

// TestLocalDispatchBenchSafety is the focused paid/refund/duplicate/rate-limit
// contract the benchmarks rely on. No provider or WA is involved.
func TestLocalDispatchBenchSafety(t *testing.T) {
	cost := int64(credits.CommandCost("rhin").Cost)
	if cost <= 0 {
		t.Fatalf("CommandCost(rhin) = %d, want > 0", cost)
	}

	p := newLocalBenchPipeline(t, false, RouteSpec{Name: "rhin", Category: "ai", Handler: func(ctx context.Context, cc *CommandContext) error {
		cc.MarkEffect()
		return nil
	}})
	p.grant(t)
	start := p.balance(t)
	if got := p.d.Dispatch(context.Background(), dmEnv("paid-safe", "rhin"), time.Now()); got != ResultOK {
		t.Fatalf("paid dispatch = %v, want OK", got)
	}
	status, gotCost, refunded, rows := p.ledger(t)
	if status != "committed" || gotCost != cost || refunded != 0 || rows != 1 {
		t.Fatalf("paid ledger = {%s cost:%d refunded:%d rows:%d}", status, gotCost, refunded, rows)
	}
	if got := p.balance(t); got != start-cost {
		t.Fatalf("paid balance = %d, want %d", got, start-cost)
	}

	p2 := newLocalBenchPipeline(t, true, RouteSpec{Name: "rhin", Category: "ai", Handler: func(ctx context.Context, cc *CommandContext) error {
		cc.MarkEffect() // terminal failure: a redelivery is a duplicate, never a second refund
		return errors.New("synthetic terminal failure")
	}})
	p2.grant(t)
	start2 := p2.balance(t)
	env := dmEnv("refund-safe", "rhin")
	if got := p2.d.Dispatch(context.Background(), env, time.Now()); got != ResultFailed {
		t.Fatalf("refund dispatch = %v, want failed", got)
	}
	status2, gotCost2, refunded2, rows2 := p2.ledger(t)
	if status2 != "refunded" || gotCost2 != cost || refunded2 != cost || rows2 != 1 {
		t.Fatalf("refund ledger = {%s cost:%d refunded:%d rows:%d}", status2, gotCost2, refunded2, rows2)
	}
	if got := p2.balance(t); got != start2 {
		t.Fatalf("refund balance = %d, want %d", got, start2)
	}
	if got := p2.d.Dispatch(context.Background(), env, time.Now()); got != ResultDuplicate {
		t.Fatalf("redelivery = %v, want duplicate (no double refund)", got)
	}
	if _, _, refunded3, rows3 := p2.ledger(t); refunded3 != cost || rows3 != 1 {
		t.Fatalf("after redelivery refunded=%d rows=%d, want no double refund", refunded3, rows3)
	}

	p3 := newLocalBenchPipeline(t, false, RouteSpec{Name: "rlbench", Category: "utility", RateLimitPerMin: 1,
		Handler: func(_ context.Context, cc *CommandContext) error { cc.MarkEffect(); return nil }})
	p3.grant(t)
	if got := p3.d.Dispatch(context.Background(), dmEnv("rl-1", "rlbench"), time.Now()); got != ResultOK {
		t.Fatalf("first rate-limited dispatch = %v, want OK", got)
	}
	if got := p3.d.Dispatch(context.Background(), dmEnv("rl-2", "rlbench"), time.Now()); got != ResultGuardRejected {
		t.Fatalf("second rate-limited dispatch = %v, want guard rejected", got)
	}
}
