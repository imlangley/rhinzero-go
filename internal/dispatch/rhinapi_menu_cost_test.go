package dispatch

import (
	"context"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
)

func rhinapiMenuRoute(name string, freeArgs []string, calls *int) RouteSpec {
	return RouteSpec{
		Name: name,
		Handler: func(_ context.Context, cc *CommandContext) error {
			*calls++
			cc.MarkEffect()
			return nil
		},
		FreeMenuArgs: freeArgs,
	}
}

// TestRhinAPIFreeMenuZeroBalanceStatic proves the declarative no-fetch words on
// a static route open the handler with zero balance and no lease at all.
func TestRhinAPIFreeMenuZeroBalanceStatic(t *testing.T) {
	calls := 0
	p := newPipeline(t, rhinapiMenuRoute("rhinapi_menu", []string{"", "list", "menu"}, &calls))
	p.drainDaily(t) // 0 daily, 0 permanent

	for i, args := range [][]string{nil, {"list"}, {"menu"}} {
		env := dmEnv("free-"+string(rune('a'+i)), "rhinapi_menu", args...)
		if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
			t.Fatalf("case %d (%q): dispatch = %v, want OK", i, env.RawArgs, got)
		}
	}
	if calls != 3 {
		t.Fatalf("handler calls = %d, want 3", calls)
	}
	if got := p.txCount(t); got != 0 {
		t.Fatalf("ledger rows = %d, want 0 (no lease)", got)
	}
	if got := p.commandCount(t); got != 3 {
		t.Fatalf("command count = %d, want 3", got)
	}
	if len(p.msgr.replies) != 0 {
		t.Fatalf("free menu emitted replies: %v", p.msgr.replies)
	}
}

// TestRhinAPIFreeMenuFetchArgsNotFree proves the exemption never matches by
// prefix: a charged fetch behind "list" or "menu" still needs a balance.
func TestRhinAPIFreeMenuFetchArgsNotFree(t *testing.T) {
	calls := 0
	p := newPipeline(t, rhinapiMenuRoute("rhinapi_menu", []string{"", "list", "menu"}, &calls))
	p.drainDaily(t)

	for i, args := range [][]string{
		{"list", "--x"},
		{"menu", "extra"},
		{"list", "anime"},
	} {
		env := dmEnv("fetch-"+string(rune('a'+i)), "rhinapi_menu", args...)
		if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultInsufficientCredits {
			t.Fatalf("case %d (%q): dispatch = %v, want InsufficientCredits", i, env.RawArgs, got)
		}
	}
	if calls != 0 {
		t.Fatalf("handler calls = %d, want 0", calls)
	}
	if got := p.txCount(t); got != 0 {
		t.Fatalf("ledger rows = %d, want 0", got)
	}
	if len(p.msgr.replies) != 3 {
		t.Fatalf("insufficient replies = %d, want 3", len(p.msgr.replies))
	}
}

// TestRhinAPIFreeMenuArgsFallbackAndTrim proves the honest Args fallback when
// RawArgs is empty and the exact, case-insensitive trimmed comparison.
func TestRhinAPIFreeMenuArgsFallbackAndTrim(t *testing.T) {
	calls := 0
	p := newPipeline(t, rhinapiMenuRoute("rhinapi_menu", []string{"", "list", "menu"}, &calls))
	p.drainDaily(t)

	// RawArgs empty, Args already parsed by ingest.
	env := dmEnv("fallback-args", "rhinapi_menu", "LIST")
	env.RawArgs = ""
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("Args fallback: dispatch = %v, want OK", got)
	}
	// Case and surrounding whitespace are irrelevant; extra words are not.
	env = dmEnv("trim-case", "rhinapi_menu")
	env.RawArgs = "  MeNu  "
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("trim/case: dispatch = %v, want OK", got)
	}
	// Args fallback joins every parsed word, so a fetch cannot hide as "menu".
	env = dmEnv("fallback-extra", "rhinapi_menu", "menu", "extra")
	env.RawArgs = ""
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultInsufficientCredits {
		t.Fatalf("Args fallback with extra: dispatch = %v, want InsufficientCredits", got)
	}
	if calls != 2 {
		t.Fatalf("handler calls = %d, want 2", calls)
	}
	if got := p.txCount(t); got != 0 {
		t.Fatalf("ledger rows = %d, want 0", got)
	}
}

// TestRhinAPIFreeMenuDefaultNoOptIn proves existing routes stay paid: a nil
// FreeMenuArgs never opens the gate, even with no-fetch-shaped words.
func TestRhinAPIFreeMenuDefaultNoOptIn(t *testing.T) {
	calls := 0
	p := newPipeline(t, rhinapiMenuRoute("rhinapi_menu", nil, &calls))
	p.drainDaily(t)
	for i, args := range [][]string{nil, {"list"}, {"menu"}} {
		env := dmEnv("no-opt-"+string(rune('a'+i)), "rhinapi_menu", args...)
		if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultInsufficientCredits {
			t.Fatalf("case %d: dispatch = %v, want InsufficientCredits", i, got)
		}
	}
	if calls != 0 {
		t.Fatalf("handler calls = %d, want 0", calls)
	}
}

// TestRhinAPIFreeMenuVoiceAliasUnchanged proves the existing isVoiceAlias
// price is untouched when no exact menu word is opted in, and that an opted-in
// exact word on the same route is free even when typed through the alias.
func TestRhinAPIFreeMenuVoiceAliasUnchanged(t *testing.T) {
	calls := 0
	spec := rhinapiMenuRoute("voice", []string{"menu"}, &calls)
	spec.Aliases = []string{"tts"}
	p := newPipeline(t, spec)
	p.grantCredits(t, 100)

	// Catalog alias with no args keeps the elevenlabs alias price.
	env := dmEnv("voice-alias", "tts")
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("voice alias dispatch = %v, want OK", got)
	}
	if got := p.txCost(t); got != 8 {
		t.Fatalf("voice alias cost = %d, want 8 (isVoiceAlias)", got)
	}

	// The declared exact menu word is free through the same alias, with no balance.
	p2calls := 0
	spec2 := rhinapiMenuRoute("voice", []string{"menu"}, &p2calls)
	spec2.Aliases = []string{"tts"}
	p2 := newPipeline(t, spec2)
	p2.drainDaily(t)
	env = dmEnv("voice-menu", "tts", "menu")
	if got := p2.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("voice menu dispatch = %v, want OK", got)
	}
	if got := p2.txCount(t); got != 0 {
		t.Fatalf("voice menu ledger rows = %d, want 0", got)
	}
	if calls+p2calls != 2 {
		t.Fatalf("handler calls = %d, want 2", calls+p2calls)
	}
}

// TestRhinAPIFreeMenuNestedPaidChildUnchanged proves a free parent action does
// not make the nested paid operation free: only the child's own spec decides.
func TestRhinAPIFreeMenuNestedPaidChildUnchanged(t *testing.T) {
	parentCalls := 0
	childCalls := 0
	var p *pipeline
	parent := rhinapiMenuRoute("rhinapi_menu", []string{""}, &parentCalls)
	parent.Handler = func(ctx context.Context, cc *CommandContext) error {
		parentCalls++
		res := p.d.ExecuteNested(ctx, NestedInvocation{Command: "paid", RawArgs: "fetch"}, time.Now())
		if res.Err != nil {
			return res.Err
		}
		cc.MarkEffect()
		return nil
	}
	child := rhinapiMenuRoute("paid", nil, &childCalls)
	p = newPipeline(t, parent, child)
	p.grantCredits(t, 10)

	env := dmEnv("nested-parent", "rhinapi_menu")
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("parent dispatch = %v, want OK", got)
	}
	if parentCalls != 1 || childCalls != 1 {
		t.Fatalf("calls parent=%d child=%d, want 1/1", parentCalls, childCalls)
	}
	if got := p.txCount(t); got != 1 {
		t.Fatalf("ledger rows = %d, want 1 (child only)", got)
	}
	if got := p.txCost(t); got != 1 {
		t.Fatalf("child ledger cost = %d, want 1", got)
	}
}

// TestRhinAPIFreeMenuCostOverrideWins proves the existing caller-supplied cost
// override still takes precedence over the declarative exemption.
func TestRhinAPIFreeMenuCostOverrideWins(t *testing.T) {
	calls := 0
	p := newPipeline(t, rhinapiMenuRoute("rhin", []string{""}, &calls))
	p.drainDaily(t)
	admission := Admission{CostSpec: &credits.CostSpec{Cost: 5, Category: "ai"}}
	env := dmEnv("override-zero", "rhin")
	if got := p.d.DispatchAdmittedWith(context.Background(), env, time.Now(), admission); got != ResultInsufficientCredits {
		t.Fatalf("override with zero balance = %v, want InsufficientCredits", got)
	}
	if calls != 0 {
		t.Fatalf("handler calls with insufficient override = %d, want 0", calls)
	}

	calls2 := 0
	p2 := newPipeline(t, rhinapiMenuRoute("rhin", []string{""}, &calls2))
	p2.grantCredits(t, 10)
	if got := p2.d.DispatchAdmittedWith(context.Background(), dmEnv("override-paid", "rhin"), time.Now(), admission); got != ResultOK {
		t.Fatalf("override with balance = %v, want OK", got)
	}
	if got := p2.txCost(t); got != 5 {
		t.Fatalf("override ledger cost = %d, want 5", got)
	}
	if calls2 != 1 {
		t.Fatalf("handler calls = %d, want 1", calls2)
	}
}

// TestRhinAPIFreeMenuRouteSpecDefaults keeps the field's zero value explicit.
func TestRhinAPIFreeMenuRouteSpecDefaults(t *testing.T) {
	var spec RouteSpec
	if spec.FreeMenuArgs != nil {
		t.Fatalf("zero RouteSpec FreeMenuArgs = %v, want nil", spec.FreeMenuArgs)
	}
	if freeMenuArgsMatch(&spec, "", nil) {
		t.Fatal("nil FreeMenuArgs matched an empty trigger")
	}
	if freeMenuArgsMatch(&spec, "menu", []string{"menu"}) {
		t.Fatal("nil FreeMenuArgs matched 'menu'")
	}
	withArgs := &RouteSpec{FreeMenuArgs: []string{"", "list"}}
	if !freeMenuArgsMatch(withArgs, "", nil) {
		t.Fatal("declared empty word did not match")
	}
	if !freeMenuArgsMatch(withArgs, " LIST ", []string{"LIST"}) {
		t.Fatal("declared 'list' did not match trimmed case-insensitive input")
	}
	if freeMenuArgsMatch(withArgs, "list --x", []string{"list", "--x"}) {
		t.Fatal("declared 'list' matched a fetch with extra args")
	}
}
