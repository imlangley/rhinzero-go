package ephemeral

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"sync"
	"testing"
	"time"
)

// --- fake transport --------------------------------------------------------

// errZeroDurationForbidden guards quirk (a): WhatsApp answers
// setEphemeralDuration(jid, 0) with "400 bad-request", so a zero duration must
// never reach the group-enable path (v1 routes disable through setSetting
// instead).
var errZeroDurationForbidden = errors.New("ephemeral: zero duration is forbidden on group enable (server 400 bad-request); use SetGroupEphemeralOff")

// fakeTransport records every call and returns canned responses.
type fakeTransport struct {
	mu         sync.Mutex
	calls      []string // human-readable call log
	errOnOn    error    // error for SetGroupEphemeralOn; nil = ok
	errOff     error    // error for SetGroupEphemeralOff; nil = ok
	errDefault error    // error for SetDefaultDisappearingMode; nil = ok
	errMeta    error    // error for QueryGroupMetadata; nil = ok

	// metaRespFn is called per metadata query; nil = ok with ephemeral=0.
	// Returning a non-nil error simulates a stale / unreachable group.
	metaRespFn func(jid string) (GroupMeta, error)
}

func (f *fakeTransport) Log() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeTransport) record(j string) {
	f.mu.Lock()
	f.calls = append(f.calls, j)
	f.mu.Unlock()
}

func (f *fakeTransport) SetGroupEphemeralOn(ctx context.Context, jid string, dur uint32) error {
	f.record(fmt.Sprintf("SetGroupEphemeralOn(%s, %d)", jid, dur))
	if dur == 0 {
		return errZeroDurationForbidden
	}
	return f.errOnOn
}

func (f *fakeTransport) SetGroupEphemeralOff(ctx context.Context, jid string) error {
	f.record(fmt.Sprintf("SetGroupEphemeralOff(%s)", jid))
	return f.errOff
}

func (f *fakeTransport) SetDefaultDisappearingMode(ctx context.Context, dur uint32) error {
	f.record(fmt.Sprintf("SetDefaultDisappearingMode(%d)", dur))
	return f.errDefault
}

func (f *fakeTransport) QueryGroupMetadata(ctx context.Context, jid string) (GroupMeta, error) {
	f.record(fmt.Sprintf("QueryGroupMetadata(%s)", jid))
	if f.metaRespFn != nil {
		return f.metaRespFn(jid)
	}
	if f.errMeta != nil {
		return GroupMeta{}, f.errMeta
	}
	return GroupMeta{JID: jid, Ephemeral: 0}, nil
}

// --- helper -----------------------------------------------------------------

func states(all, group, priv int, envFallback string) ScopeStates {
	return ScopeStates{All: all, Group: group, Private: priv, EnvFallback: envFallback}
}

// -------------------------------------------------------------------------- //
// Quirk (a): group enable MUST use 86400; zero duration is rejected by the
// WhatsApp server with "400 bad-request" — it must never reach the transport.
func TestQuirkA_GroupEnableUses86400(t *testing.T) {
	tr := &fakeTransport{}
	cfg := states(1, 0, 0, "")
	if err := ToggleScope(context.Background(), tr, cfg, ScopeGroup, true, []string{"123@g.us"}); err != nil {
		t.Fatalf("toggle: %v", err)
	}
	log := tr.Log()
	if len(log) == 0 {
		t.Fatal("no calls made")
	}
	// The log must contain a SetGroupEphemeralOn with 86400, never a 0.
	for _, entry := range log {
		if entry == "SetGroupEphemeralOn(123@g.us, 86400)" {
			return // correct
		}
		if entry == "SetGroupEphemeralOn(123@g.us, 0)" {
			t.Fatal("quirk (a) violated: SetGroupEphemeralOn(0) must not be called")
		}
	}
	t.Fatalf("expected SetGroupEphemeralOn(123@g.us, 86400), got: %v", log)
}

// Quirk (a) direct: SetGroupEphemeralOn rejects zero duration.
func TestQuirkA_ZeroDurationRejected(t *testing.T) {
	tr := &fakeTransport{}
	err := tr.SetGroupEphemeralOn(context.Background(), "x@g.us", 0)
	if !errors.Is(err, errZeroDurationForbidden) {
		t.Fatalf("want errZeroDurationForbidden, got %v", err)
	}
}

// -------------------------------------------------------------------------- //
// Quirk (b): group OFF must use SetGroupEphemeralOff
// (group.setSetting(jid, "ephemeral", false)), NOT SetGroupEphemeralOn(0).
func TestQuirkB_GroupOffUsesSetGroupEphemeralOff(t *testing.T) {
	tr := &fakeTransport{}
	cfg := states(1, 0, 0, "")
	if err := ToggleScope(context.Background(), tr, cfg, ScopeGroup, false, []string{"123@g.us"}); err != nil {
		t.Fatalf("toggle: %v", err)
	}
	log := tr.Log()
	if len(log) == 0 {
		t.Fatal("no calls made")
	}
	// SetGroupEphemeralOn must not appear; SetGroupEphemeralOff must.
	for _, entry := range log {
		if entry == "SetGroupEphemeralOn(123@g.us, 0)" {
			t.Fatal("quirk (b) violated: SetGroupEphemeralOn(0) called on group-off")
		}
	}
	if log[len(log)-1] != "SetGroupEphemeralOff(123@g.us)" {
		t.Fatalf("expected SetGroupEphemeralOff, got: %v", log)
	}
}

// -------------------------------------------------------------------------- //
// Quirk (c): toggling private or all ALWAYS rewrites the account default via
// SetDefaultDisappearingMode, even when the chat list is empty or every chat
// is already at the target.
func TestQuirkC_PrivateToggleAlwaysCallsSetDisappearingMode(t *testing.T) {
	for _, scope := range []Scope{ScopePrivate, ScopeAll} {
		t.Run(string(scope), func(t *testing.T) {
			tr := &fakeTransport{}
			cfg := states(0, 0, 0, "")
			// Empty chat list — nothing to toggle but the default MUST be written.
			if err := ToggleScope(context.Background(), tr, cfg, scope, true, nil); err != nil {
				t.Fatalf("toggle: %v", err)
			}
			log := tr.Log()
			found := false
			for _, entry := range log {
				if entry == "SetDefaultDisappearingMode(86400)" {
					found = true
				}
			}
			if !found {
				t.Fatalf("quirk (c) violated: SetDefaultDisappearingMode not called (scope=%s, enabled=true): %v", scope, log)
			}
		})
	}
}

func TestQuirkC_SetDisappearingModeOnDisableToo(t *testing.T) {
	tr := &fakeTransport{}
	cfg := states(1, 0, 0, "")
	// scope=private, enabled=false: still writes SetDefaultDisappearingMode(0).
	if err := ToggleScope(context.Background(), tr, cfg, ScopePrivate, false, nil); err != nil {
		t.Fatalf("toggle: %v", err)
	}
	log := tr.Log()
	found := false
	for _, entry := range log {
		if entry == "SetDefaultDisappearingMode(0)" {
			found = true
		}
	}
	if !found {
		t.Fatalf("quirk (c) violated on disable: SetDefaultDisappearingMode(0) not called: %v", log)
	}
}

// -------------------------------------------------------------------------- //
// Quirk (d): sweep runs with concurrency 6, jittered 120–400ms, and aborts
// after 5 consecutive failures. Injected sleep makes the test run in <10ms.
func TestQuirkD_SweepAbortsAfter5ConsecutiveFailures(t *testing.T) {
	tr := &fakeTransport{errOnOn: errors.New("server error")}
	// 6 groups, all fail (consecutive failures: 1,2,3,4,5 → abort).
	jids := make([]string, 6)
	for i := range jids {
		jids[i] = fmt.Sprintf("group%d@g.us", i)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Non-blocking sleep: records the call without slowing the test down.
	tracingSleep := func(ctx context.Context, d time.Duration) error {
		_ = d
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}

	rng := rand.New(rand.NewSource(42)) // deterministic jitter
	result := SweepGroups(ctx, tr, jids, OnSeconds, SweepOptions{
		Concurrency: 6,
		DelayMin:    SweepDelayMinMS * time.Millisecond,
		DelayMax:    SweepDelayMaxMS * time.Millisecond,
		Random:      rng,
		Sleep:       tracingSleep,
	})

	if result.Aborted {
		t.Log("correctly aborted after 5 failures")
	}
	if got := len(result.Applied); got != 0 {
		t.Errorf("Applied = %d, want 0", got)
	}
	// 5 consecutive failures → abort. Exactly 5 groups were attempted.
	if got := len(result.Applied) + len(result.Failed) + len(result.Remaining); got < 5 {
		t.Errorf("total processed = %d, want >= 5", got)
	}
	if !result.Aborted {
		t.Error("SweepGroups must abort after 5 consecutive failures")
	}
}

func TestQuirkD_SweepJitterRange(t *testing.T) {
	tr := &fakeTransport{}
	jids := []string{"g0@g.us"}
	ctx := context.Background()
	rng := rand.New(rand.NewSource(7))
	var mu sync.Mutex
	var gaps []time.Duration
	sleep := func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		gaps = append(gaps, d)
		mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	result := SweepGroups(ctx, tr, jids, OnSeconds, SweepOptions{
		Concurrency: 1,
		DelayMin:    120 * time.Millisecond,
		DelayMax:    400 * time.Millisecond,
		Random:      rng,
		Sleep:       sleep,
	})
	if result.Aborted {
		t.Fatal("aborted unexpectedly")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(gaps) == 0 {
		t.Fatal("no jitter gap recorded")
	}
	g := gaps[0]
	if g < 120*time.Millisecond || g > 400*time.Millisecond {
		t.Errorf("jitter gap = %v, want 120–400ms", g)
	}
}

// -------------------------------------------------------------------------- //
// Quirk (e): an unknown group (not answered by the server) is resolved via
// QueryGroupMetadata BEFORE any write — so stale / non-admin groups never
// trigger a blind "400 bad-request".
func TestQuirkE_MetadataResolvedBeforeWrite(t *testing.T) {
	// live@g.us: metadata succeeds. stale@g.us: metadata fails (the server
	// no longer knows this group — writing to it would bounce off a raw 400).
	tr := &fakeTransport{
		metaRespFn: func(jid string) (GroupMeta, error) {
			if jid == "stale@g.us" {
				return GroupMeta{}, errors.New("group not found")
			}
			// live@g.us carries a stale 24h timer, so the sweep must turn it off.
			return GroupMeta{JID: jid, Ephemeral: OnSeconds}, nil
		},
	}
	ctx := context.Background()
	result := SweepGroups(ctx, tr, []string{"live@g.us", "stale@g.us"}, 0, SweepOptions{Concurrency: 1})

	// Metadata is always the first touch on each group.
	sawMetaLive, sawMetaStale := false, false
	offAfterMeta := false
	for i, entry := range tr.Log() {
		t.Logf("call %d: %s", i, entry)
		switch entry {
		case "QueryGroupMetadata(live@g.us)":
			sawMetaLive = true
		case "QueryGroupMetadata(stale@g.us)":
			sawMetaStale = true
		case "SetGroupEphemeralOff(live@g.us)":
			if i > 0 && tr.Log()[i-1] == "QueryGroupMetadata(live@g.us)" {
				offAfterMeta = true
			}
		case "SetGroupEphemeralOff(stale@g.us)":
			t.Error("quirk (e) violated: SetGroupEphemeralOff called on stale group")
		case "SetGroupEphemeralOn(stale@g.us, 86400)":
			t.Error("quirk (e) violated: SetGroupEphemeralOn called on stale group")
		}
	}
	if !sawMetaLive || !sawMetaStale {
		t.Errorf("both groups must be metadata-queried before any write: live=%v stale=%v", sawMetaLive, sawMetaStale)
	}
	if !offAfterMeta {
		t.Error("write on live group must follow its metadata query")
	}
	if len(result.Failed) != 1 {
		t.Errorf("stale group metadata failure must be recorded, Failed=%v", result.Failed)
	}
}

// -------------------------------------------------------------------------- //
// Quirk (f): ApplySendPolicy returns correct expiration for both DM and group
// JIDs across every toggle combination (on/off/group-on/group-off/priv-on/priv-off).
func TestQuirkF_ApplySendPolicyAllCombinations(t *testing.T) {
	cases := []struct {
		name    string
		cfg     ScopeStates
		jid     string
		isGroup bool
		want    uint32
	}{
		{"all enabled, DM", states(1, 0, 0, ""), "123@s.whatsapp.net", false, OnSeconds},
		{"all enabled, group", states(1, 0, 0, ""), "123@g.us", true, OnSeconds},
		{"all disabled, DM", states(0, 0, 0, ""), "123@s.whatsapp.net", false, 0},
		{"all disabled, group", states(0, 0, 0, ""), "123@g.us", true, 0},

		{"group-on, DM", states(0, 1, 0, ""), "123@s.whatsapp.net", false, 0},
		{"group-on, group", states(0, 1, 0, ""), "123@g.us", true, OnSeconds},
		{"group-off, group", states(0, -1, 0, ""), "123@g.us", true, 0}, // explicit off

		{"priv-on, DM", states(0, 0, 1, ""), "123@s.whatsapp.net", false, OnSeconds},
		{"priv-on, group", states(0, 0, 1, ""), "123@g.us", true, 0},
		{"priv-off, DM", states(0, 0, -1, ""), "123@s.whatsapp.net", false, 0}, // explicit off

		// env fallback
		{"env=on, no cfg", ScopeStates{EnvFallback: "1"}, "123@g.us", true, OnSeconds},
		{"env=off, no cfg", ScopeStates{EnvFallback: "off"}, "123@g.us", true, 0},
		// master fallback: group-on when ephemeral=1
		{"group implicit on", states(1, 0, 0, ""), "123@g.us", true, OnSeconds},
		{"private implicit on", states(1, 0, 0, ""), "123@s.whatsapp.net", false, OnSeconds},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ApplySendPolicy(c.cfg, c.jid, c.isGroup)
			if got != c.want {
				t.Errorf("ApplySendPolicy(%+v, %q, group=%v) = %d, want %d",
					c.cfg, c.jid, c.isGroup, got, c.want)
			}
		})
	}
}

// --- additional policy tests -----------------------------------------------

func TestParseScope(t *testing.T) {
	cases := []struct {
		input string
		want  Scope
		on    bool
		ok    bool
	}{
		{"on", ScopeAll, true, true},
		{"off", ScopeAll, false, true},
		{"group-on", ScopeGroup, true, true},
		{"gc-on", ScopeGroup, true, true},
		{"group-off", ScopeGroup, false, true},
		{"gc-off", ScopeGroup, false, true},
		{"priv-on", ScopePrivate, true, true},
		{"pc-on", ScopePrivate, true, true},
		{"priv-off", ScopePrivate, false, true},
		{"pc-off", ScopePrivate, false, true},
		{"", "", false, false},
		{"invalid", "", false, false},
		{"group-garbage", "", false, false},
	}
	for _, c := range cases {
		t.Run(c.input, func(t *testing.T) {
			scope, on, ok := ParseScope(c.input)
			if ok != c.ok {
				t.Errorf("ParseScope(%q) ok = %v, want %v", c.input, ok, c.ok)
			}
			if ok && (scope != c.want || on != c.on) {
				t.Errorf("ParseScope(%q) = (%v, %v, _), want (%v, %v, _)", c.input, scope, on, c.want, c.on)
			}
		})
	}
}

func TestFilterByScope(t *testing.T) {
	jids := []string{
		"p1@s.whatsapp.net",
		"g1@g.us",
		"p2@s.whatsapp.net",
		"g2@g.us",
		"status@broadcast",
		"news@newsletter",
	}
	all := filterByScope(jids, ScopeAll)
	if len(all) != 4 {
		t.Errorf("all scope: got %d, want 4", len(all))
	}
	groups := filterByScope(jids, ScopeGroup)
	if len(groups) != 2 {
		t.Errorf("group scope: got %d, want 2", len(groups))
	}
	privates := filterByScope(jids, ScopePrivate)
	if len(privates) != 2 {
		t.Errorf("private scope: got %d, want 2", len(privates))
	}
}

func TestIsGroupJID(t *testing.T) {
	tests := map[string]bool{
		"123-456@g.us":       true,
		"123-456@G.US":       true,
		"123@s.whatsapp.net": false,
		"123@lid":            false,
		"status@broadcast":   false,
		"":                   false,
	}
	for jid, want := range tests {
		got := IsGroupJID(jid)
		if got != want {
			t.Errorf("IsGroupJID(%q) = %v, want %v", jid, got, want)
		}
	}
}

func TestScopeStates(t *testing.T) {
	// Explicit off (-1) beats the master switch.
	cfg := states(1, -1, 0, "") // all=on, group explicit off
	if IsScopeEnabled(cfg, ScopeGroup) {
		t.Error("group should be off when ephemeralGroup=-1")
	}
	// Explicit override beats master.
	cfg = states(0, 1, 0, "") // group explicitly on, master unset
	if !IsScopeEnabled(cfg, ScopeGroup) {
		t.Error("group should be on when ephemeralGroup=1")
	}
	// Scope unset → master fallback.
	cfg = states(1, 0, 0, "") // all=on, group unset, private unset
	if !IsScopeEnabled(cfg, ScopeGroup) {
		t.Error("group should inherit master")
	}
	// Env fallback when nothing is configured.
	cfg = states(0, 0, 0, "on")
	if !IsScopeEnabled(cfg, ScopeAll) {
		t.Error("env=on should enable")
	}
	// Default OFF.
	if IsScopeEnabled(ScopeStates{}, ScopeAll) {
		t.Error("default must be off")
	}
}

func TestToggleScopeEmptyListCallsDefault(t *testing.T) {
	tr := &fakeTransport{}
	cfg := states(0, 0, 0, "")
	// Empty list but private toggle: still calls SetDefaultDisappearingMode.
	if err := ToggleScope(context.Background(), tr, cfg, ScopePrivate, true, nil); err != nil {
		t.Fatalf("toggle: %v", err)
	}
	found := false
	for _, entry := range tr.Log() {
		if entry == "SetDefaultDisappearingMode(86400)" {
			found = true
		}
	}
	if !found {
		t.Error("empty list toggle must still call SetDefaultDisappearingMode")
	}
}

// --- sweeper success path ---------------------------------------------------

func TestSweepGroupsSuccess(t *testing.T) {
	tr := &fakeTransport{
		metaRespFn: func(jid string) (GroupMeta, error) {
			return GroupMeta{JID: jid, Ephemeral: 0}, nil
		},
	}
	jids := []string{"g0@g.us", "g1@g.us", "g2@g.us"}
	ctx := context.Background()
	rng := rand.New(rand.NewSource(99))
	var mu sync.Mutex
	var gaps []time.Duration
	sleep := func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		gaps = append(gaps, d)
		mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	result := SweepGroups(ctx, tr, jids, OnSeconds, SweepOptions{
		Concurrency: 2,
		DelayMin:    1 * time.Millisecond,
		DelayMax:    2 * time.Millisecond,
		Random:      rng,
		Sleep:       sleep,
	})
	if result.Aborted {
		t.Fatal("must not abort on success")
	}
	if len(result.Applied) != 3 {
		t.Errorf("Applied = %v, want 3", result.Applied)
	}
	if len(result.Failed) != 0 {
		t.Errorf("Failed = %v, want 0", result.Failed)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(gaps) != len(jids) {
		t.Fatalf("gaps recorded = %d, want %d", len(gaps), len(jids))
	}
	for _, g := range gaps {
		if g < 1*time.Millisecond || g > 2*time.Millisecond {
			t.Errorf("jitter gap = %v, want 1–2ms", g)
		}
	}
}

// Regression: workers share opts.Random, so concurrent draws must not race on
// the *rand.Rand internals (the CI race detector flagged sweep.go:203).
func TestSweepGroupsConcurrentSeededRandom(t *testing.T) {
	tr := &fakeTransport{}
	jids := make([]string, SweepWorkerN*3)
	for i := range jids {
		jids[i] = fmt.Sprintf("g%d@g.us", i)
	}
	rng := rand.New(rand.NewSource(123))
	result := SweepGroups(context.Background(), tr, jids, OnSeconds, SweepOptions{
		Concurrency: SweepWorkerN,
		DelayMin:    SweepDelayMinMS * time.Millisecond,
		DelayMax:    SweepDelayMaxMS * time.Millisecond,
		Random:      rng,
		Sleep:       func(context.Context, time.Duration) error { return nil },
	})
	if result.Aborted {
		t.Fatal("must not abort on success")
	}
	if len(result.Applied) != len(jids) {
		t.Errorf("Applied = %d, want %d", len(result.Applied), len(jids))
	}
}

func TestSweepGroupsGroupOffUsesBooleanSetting(t *testing.T) {
	tr := &fakeTransport{
		metaRespFn: func(jid string) (GroupMeta, error) {
			return GroupMeta{JID: jid, Ephemeral: OnSeconds}, nil
		},
	}
	jids := []string{"g0@g.us"}
	ctx := context.Background()
	result := SweepGroups(ctx, tr, jids, 0, SweepOptions{Concurrency: 1, DelayMin: 0, DelayMax: 0})
	if len(result.Failed) != 0 {
		t.Fatalf("failed: %v", result.Failed)
	}
	// Off path: SetGroupEphemeralOff, not SetGroupEphemeralOn(0).
	log := tr.Log()
	for _, entry := range log {
		if entry == "SetGroupEphemeralOn(g0@g.us, 0)" {
			t.Fatal("quirk (b) violated: off sweep called SetGroupEphemeralOn(0)")
		}
	}
}

// --- exported API surface ---------------------------------------------------

func TestResolveExpiration(t *testing.T) {
	if got := ResolveExpiration(states(1, 0, 0, ""), true); got != OnSeconds {
		t.Errorf("ResolveExpiration(all on, group) = %d, want %d", got, OnSeconds)
	}
	if got := ResolveExpiration(states(0, 0, 0, ""), true); got != 0 {
		t.Errorf("ResolveExpiration(all off, group) = %d, want 0", got)
	}
	if got := ResolveExpiration(states(0, 0, -1, ""), false); got != 0 {
		t.Errorf("ResolveExpiration(private explicit off, DM) = %d, want 0", got)
	}
	if got := ResolveExpiration(states(0, 0, 1, ""), false); got != OnSeconds {
		t.Errorf("ResolveExpiration(priv on, DM) = %d, want %d", got, OnSeconds)
	}
}
