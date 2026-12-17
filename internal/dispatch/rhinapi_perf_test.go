package dispatch

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
)

// RhinAPI dispatch benchmarks cover the declarative FreeMenuArgs cost guard,
// the free cached picker route and the paid fetch path. RouteOnly benchmarks
// measure lookup/cost selection without the dispatcher; FullGuarded benchmarks
// run the real guards, credit lease, handler and ledger over a bounded temp
// SQLite store, with the ledger cleared between paid iterations.

func rhinAPIBenchZeroBalance(tb testing.TB, p *localBenchPipeline) {
	tb.Helper()
	w := credits.WIBWindow(time.Now())
	if err := p.db.SetDailyCredits(context.Background(), userJID, 0, w.Key); err != nil {
		tb.Fatalf("drain daily: %v", err)
	}
	if got := p.balance(tb); got != 0 {
		tb.Fatalf("zero-balance fixture has %d credits, want 0", got)
	}
}

func rhinAPIBenchGrant(tb testing.TB, p *localBenchPipeline, amount int64) {
	tb.Helper()
	if err := p.db.AddCredits(context.Background(), userJID, amount); err != nil {
		tb.Fatalf("add credits: %v", err)
	}
	w := credits.WIBWindow(time.Now())
	if err := p.db.SetDailyCredits(context.Background(), userJID, 0, w.Key); err != nil {
		tb.Fatalf("drain daily: %v", err)
	}
}

func rhinAPIBenchMenuRoute(calls *int) RouteSpec {
	return rhinapiMenuRoute("rhinapi_menu", []string{"", "list", "menu"}, calls)
}

func rhinAPIBenchPickerRoute(calls *int) RouteSpec {
	return rhinapiMenuRoute("rhinapi_pick", nil, calls)
}

// BenchmarkRhinAPIPerfDispatchRouteOnly measures the router lookup and pure
// cost/free-menu guard selection only. It uses no store, dispatcher, handler or
// ledger and makes no full-dispatch claim.
func BenchmarkRhinAPIPerfDispatchRouteOnly(b *testing.B) {
	calls := 0
	router := buildRouter(rhinAPIBenchMenuRoute(&calls))
	route, ok := router.Lookup("rhinapi_menu")
	if !ok {
		b.Fatal("rhinapi_menu route missing")
	}

	b.Run("free_menu_cost_guard", func(b *testing.B) {
		base := routeCostSpec(&route.Spec, "rhinapi_menu")
		if !freeMenuArgsMatch(&route.Spec, "  MeNu  ", nil) {
			b.Fatal("free menu word did not match")
		}
		free := credits.CommandCost("")
		if base.Cost <= 0 || free.Cost != 0 || !free.ExemptReadOnly {
			b.Fatalf("cost fixture base=%+v free=%+v", base, free)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			found, ok := router.Lookup("rhinapi_menu")
			if !ok {
				b.Fatal("lookup missed")
			}
			spec := routeCostSpec(&found.Spec, "rhinapi_menu")
			if freeMenuArgsMatch(&found.Spec, "  MeNu  ", nil) {
				spec = credits.CommandCost("")
			}
			if spec.Cost != 0 || !spec.ExemptReadOnly {
				b.Fatalf("free menu guard produced %+v", spec)
			}
		}
	})

	b.Run("paid_fetch_cost_guard", func(b *testing.B) {
		base := routeCostSpec(&route.Spec, "rhinapi_menu")
		if base.Cost <= 0 || freeMenuArgsMatch(&route.Spec, "list anime", []string{"list", "anime"}) {
			b.Fatalf("paid fetch fixture base=%+v", base)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			found, ok := router.Lookup("rhinapi_menu")
			if !ok {
				b.Fatal("lookup missed")
			}
			spec := routeCostSpec(&found.Spec, "rhinapi_menu")
			if freeMenuArgsMatch(&found.Spec, "list anime", []string{"list", "anime"}) {
				b.Fatal("paid fetch matched the free menu guard")
			}
			if spec.Cost != base.Cost || spec.ExemptReadOnly {
				b.Fatalf("paid fetch guard produced %+v, want %+v", spec, base)
			}
		}
	})
}

// BenchmarkRhinAPIPerfDispatchFullGuarded runs the real Dispatch pipeline
// (guards, credit reserve/commit, handler, ledger) against a fresh bounded temp
// store per subbenchmark. Free menu and free picker cases run at zero balance
// and assert no ledger row; the paid fetch case clears the ledger between
// iterations so the temp DB stays bounded.
func BenchmarkRhinAPIPerfDispatchFullGuarded(b *testing.B) {
	freeCases := []struct {
		name        string
		cmd         string
		args        []string
		rawOverride string
		overrideRaw bool
	}{
		{name: "free_menu_empty_no_balance", cmd: "rhinapi_menu"},
		{name: "free_menu_list_no_balance", cmd: "rhinapi_menu", args: []string{"list"}},
		{name: "free_menu_menu_no_balance", cmd: "rhinapi_menu", args: []string{"menu"}},
		{name: "free_menu_args_fallback_no_balance", cmd: "rhinapi_menu", args: []string{"LIST"}, overrideRaw: true},
		{name: "free_menu_trim_case_no_balance", cmd: "rhinapi_menu", rawOverride: "  MeNu  ", overrideRaw: true},
		{name: "free_picker_no_balance", cmd: "rhinapi_pick"},
	}
	for _, tc := range freeCases {
		tc := tc
		b.Run(tc.name, func(b *testing.B) {
			var menuCalls, pickCalls int
			p := newLocalBenchPipeline(b, false, rhinAPIBenchMenuRoute(&menuCalls), rhinAPIBenchPickerRoute(&pickCalls))
			rhinAPIBenchZeroBalance(b, p)
			env := dmEnv("", tc.cmd, tc.args...)
			if tc.overrideRaw {
				env.RawArgs = tc.rawOverride
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				env.MessageID = "rhinapi-free-" + tc.name + "-" + strconv.Itoa(i)
				if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
					b.Fatalf("dispatch = %v, want OK", got)
				}
			}
			b.StopTimer()
			calls := menuCalls + pickCalls
			if calls != b.N {
				b.Fatalf("handler calls = %d, want %d", calls, b.N)
			}
			if tc.cmd == "rhinapi_menu" && menuCalls != b.N || tc.cmd == "rhinapi_pick" && pickCalls != b.N {
				b.Fatalf("wrong route handler calls: menu=%d pick=%d", menuCalls, pickCalls)
			}
			if _, _, _, rows := p.ledger(b); rows != 0 {
				b.Fatalf("free dispatch wrote %d ledger rows, want 0", rows)
			}
			if got := p.balance(b); got != 0 {
				b.Fatalf("free dispatch changed balance to %d, want 0", got)
			}
			if p.msgr.replies != 0 {
				b.Fatalf("free dispatch emitted %d replies, want 0", p.msgr.replies)
			}
		})
	}

	b.Run("paid_fetch_list_anime_balance", func(b *testing.B) {
		var calls int
		p := newLocalBenchPipeline(b, false, rhinAPIBenchMenuRoute(&calls))
		rhinAPIBenchGrant(b, p, 1<<40)
		wantCost := credits.CommandCost("rhinapi_menu").Cost
		if wantCost <= 0 {
			b.Fatalf("rhinapi_menu cost = %d, want a real paid trigger", wantCost)
		}
		start := p.balance(b)
		env := dmEnv("", "rhinapi_menu", "list", "anime")
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			p.clearLedger(b)
			b.StartTimer()
			env.MessageID = "rhinapi-paid-" + strconv.Itoa(i)
			if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
				b.Fatalf("dispatch = %v, want OK", got)
			}
			b.StopTimer()
			if calls != i+1 {
				b.Fatalf("handler calls = %d, want %d", calls, i+1)
			}
			status, gotCost, refunded, rows := p.ledger(b)
			if status != "committed" || gotCost != int64(wantCost) || refunded != 0 || rows != 1 {
				b.Fatalf("ledger = {%s cost:%d refunded:%d rows:%d}, want committed cost %d one row", status, gotCost, refunded, rows, wantCost)
			}
			b.StartTimer()
		}
		b.StopTimer()
		if got := p.balance(b); got != start-int64(wantCost)*int64(b.N) {
			b.Fatalf("balance = %d, want %d", got, start-int64(wantCost)*int64(b.N))
		}
		if p.msgr.replies != 0 {
			b.Fatalf("paid fetch emitted %d replies, want 0", p.msgr.replies)
		}
	})
}
