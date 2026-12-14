// ai_diag_test.go — offline tests for the owner-only, private-only .aidiag
// text card: registry guards, honest unavailable rendering, bounded snapshot
// facts, real dispatcher denial, and failure/cancel propagation. Every
// diagnostic is a fake callback returning an in-RAM snapshot: no sockets, no
// provider call, no log/DB probe on request.
package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// diagCard is the one heading the owner card must carry; the guard-rejection
// bubble must NOT carry it.
const diagCard = "DIAGNOSTIK AI"

type diagHarness struct {
	h     *extraHarness
	snap  RuntimeDiagnostics
	calls int
}

func newDiagHarness(t *testing.T) *diagHarness {
	t.Helper()
	h := newExtraHarness(t)
	d := &diagHarness{h: h, snap: diagFullSnapshot()}
	h.deps.Diagnostics = func() RuntimeDiagnostics {
		d.calls++
		return d.snap
	}
	return d
}

// run calls the registered handler directly, so tests can inject a canceled
// context or a failing reply without going through the dispatcher.
func (d *diagHarness) run(ctx context.Context, env ingest.Envelope, reply dispatch.ReplyMessenger) error {
	d.h.t.Helper()
	env.Prefix, env.Kind = ".", ingest.KindMessage
	if env.MessageID == "" {
		env.MessageID = "diag-" + env.Command
	}
	route, ok := d.h.router.Lookup(env.Command)
	if !ok {
		d.h.t.Fatalf("command %q not registered", env.Command)
	}
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming(env.Command, observability.ChatDM),
		IsOwner:  true,
		Reply:    reply,
	}
	return route.Spec.Handler(ctx, cc)
}

func diagEnv(command string, isGroup bool) ingest.Envelope {
	env := ingest.Envelope{
		Command: command, ChatJID: ownerJID, SenderJID: ownerJID,
		Timestamp: time.Now(), IsGroup: isGroup,
	}
	if isGroup {
		env.ChatJID = groupJID
	}
	return env
}

func diagFullSnapshot() RuntimeDiagnostics {
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	toolsIn := make([]tools.ToolDiagnostic, 0, 12)
	// Hostile content sits in the FIRST rendered row so the test proves the
	// per-token sanitizer, not just the 8-row cap.
	toolsIn = append(toolsIn, tools.ToolDiagnostic{
		Name:       "search_web|SECRET_ARG|http://evil.example/token|628123@s.whatsapp.net",
		Status:     "ok|SECRET_STATUS",
		DurationMS: 5, At: at,
	})
	toolsIn = append(toolsIn,
		tools.ToolDiagnostic{Name: "search_web", Status: "ok", DurationMS: 42, At: at},
		tools.ToolDiagnostic{Name: "web_fetch", Status: "error", FetchClass: "gateway_http", HTTPStatus: 429, DurationMS: 120, Truncated: true, At: at},
	)
	for i := 3; i < 8; i++ {
		toolsIn = append(toolsIn, tools.ToolDiagnostic{
			Name: fmt.Sprintf("tool_%02d", i), Status: "ok", DurationMS: int64(i), At: at,
		})
	}
	for _, name := range []string{"tool_08", "tool_09", "tool_10", "tool_11"} {
		toolsIn = append(toolsIn, tools.ToolDiagnostic{Name: name, Status: "ok", At: at})
	}
	return RuntimeDiagnostics{
		GeneratedAt:        at,
		Version:            "v1.2.3",
		Commit:             "abc123",
		Uptime:             90 * time.Minute,
		SchedulerAvailable: true,
		AIQueued:           3, AIBusy: 2, AIDropped: 7, AIWorkers: 8, AILimit: 16,
		Tools:           toolsIn,
		ReadinessStatus: "degraded",
		ReadinessAt:     "2026-12-08T09:59:00Z",
		// The first rendered check is hostile too; the second is a real name.
		FailingChecks: []string{
			"health|SECRET_CHECK|http://evil.example|628123@s.whatsapp.net",
			"store",
		},
	}
}

func diagDispatcher(h *extraHarness, reply dispatch.ReplyMessenger) *dispatch.Dispatcher {
	return &dispatch.Dispatcher{
		Router:        h.router,
		Credits:       credits.NewService(h.deps.DB),
		DB:            h.deps.DB,
		Deduper:       ingest.NewDeduper(0, 0, 0),
		Reply:         reply,
		Owner:         func(senderJID, _ string) bool { return senderJID == ownerJID },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

type diagFailReply struct{ *captureMessenger }

var errDiagSend = errors.New("aidiag send down")

func (diagFailReply) ReplyText(context.Context, string, string, string, string) error {
	return errDiagSend
}

func diagRequireAll(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(got, s) {
			t.Errorf("reply missing %q\nreply: %s", s, got)
		}
	}
}

func diagRequireNone(t *testing.T, got string, banned ...string) {
	t.Helper()
	for _, s := range banned {
		if strings.Contains(got, s) {
			t.Errorf("reply leaked %q\nreply: %s", s, got)
		}
	}
}

func diagIsCard(replies []string) bool {
	for _, r := range replies {
		if strings.Contains(r, diagCard) {
			return true
		}
	}
	return false
}

// ── registration ───────────────────────────────────────────────────────────

// TestAIDiagRouteIsOwnerPrivateNoAliases pins the access contract in the
// registry: owner only, DM only, no alias that could widen or shortcut it.
func TestAIDiagRouteIsOwnerPrivateNoAliases(t *testing.T) {
	h := newExtraHarness(t)
	route, ok := h.router.Lookup("aidiag")
	if !ok {
		t.Fatal("aidiag not registered")
	}
	s := route.Spec
	if s.Name != "aidiag" || !s.OwnerOnly || !s.PrivateOnly {
		t.Fatalf("aidiag guards = %+v, want owner-only + private-only", s)
	}
	if len(s.Aliases) != 0 {
		t.Fatalf("aidiag aliases = %v, want none", s.Aliases)
	}
	if s.Category != "owner" {
		t.Fatalf("aidiag category = %q, want owner", s.Category)
	}
}

// ── honest unavailable ─────────────────────────────────────────────────────

// TestAIDiagNilDiagnosticsIsHonest proves an unwired callback never invents
// healthy/zero counters. Version/uptime may come from buildinfo/StartedAt, but
// every observed metric must say "belum diamati"/"belum tersedia".
func TestAIDiagNilDiagnosticsIsHonest(t *testing.T) {
	d := newDiagHarness(t)
	d.h.deps.Diagnostics = nil
	d.h.msgr.replies = nil
	if err := d.run(context.Background(), diagEnv("aidiag", false), d.h.msgr); err != nil {
		t.Fatalf("aidiag: %v", err)
	}
	if d.calls != 0 {
		t.Fatalf("nil callback still called %d times", d.calls)
	}
	if len(d.h.msgr.replies) != 1 {
		t.Fatalf("replies = %d, want exactly one", len(d.h.msgr.replies))
	}
	out := d.h.msgr.replies[0]
	diagRequireAll(t, out, diagCard, "belum tersedia", "belum diamati")
	diagRequireNone(t, out, "sehat", "aman", "SECRET")
}

// ── snapshot rendering ─────────────────────────────────────────────────────

// TestAIDiagSnapshotIsBoundedAndSanitized pins every rendered fact, the 8-row
// newest-first tool cap, and defense-in-depth bounds on hostile snapshot text.
func TestAIDiagSnapshotIsBoundedAndSanitized(t *testing.T) {
	d := newDiagHarness(t)
	d.h.msgr.replies = nil
	if err := d.run(context.Background(), diagEnv("aidiag", false), d.h.msgr); err != nil {
		t.Fatalf("aidiag: %v", err)
	}
	if d.calls != 1 {
		t.Fatalf("callback called %d times, want 1", d.calls)
	}
	if len(d.h.msgr.replies) != 1 {
		t.Fatalf("replies = %d, want exactly one", len(d.h.msgr.replies))
	}
	out := d.h.msgr.replies[0]

	diagRequireAll(t, out,
		diagCard, "v1.2.3", "abc123", "1h 30m",
		"Diambil: 2026-12-08 17:00:00 WIB",
		"Scheduler: aktif",
		"AI (antre/jalan/drop): 3/2/7", "Worker/limit: 8/16",
		"Readiness: degraded", "Sampel readiness: 2026-12-08 16:59:00 WIB",
		"belum diamati", // provider/rate-limit is NOT a health probe
		"store",
		"unknown", // hostile first tool name/status and first check are neutralized
		"search_web", "42ms", "web_fetch", "error", "120ms", "gateway_http", "HTTP 429", "terpotong",
		"tool_07", "8 dari 12",
	)
	diagRequireNone(t, out,
		"tool_08", "tool_09", "tool_10", "tool_11",
		"SECRET_ARG", "SECRET_RESULT", "SECRET_STATUS", "SECRET_CHECK",
		"evil.example", "628123", "@s.whatsapp.net",
		"sehat", "aman",
	)
}

// TestAIDiagUnobservedReadinessIsNotHealth pins the empty readiness case: an
// unseen cached snapshot is "belum diamati", never a healthy/ok claim.
func TestAIDiagUnobservedReadinessIsNotHealth(t *testing.T) {
	d := newDiagHarness(t)
	d.snap = RuntimeDiagnostics{GeneratedAt: time.Now(), Version: "v1", Commit: "c1"}
	d.h.msgr.replies = nil
	if err := d.run(context.Background(), diagEnv("aidiag", false), d.h.msgr); err != nil {
		t.Fatalf("aidiag: %v", err)
	}
	if len(d.h.msgr.replies) != 1 {
		t.Fatalf("replies = %d, want exactly one", len(d.h.msgr.replies))
	}
	out := d.h.msgr.replies[0]
	diagRequireAll(t, out, diagCard, "Readiness: belum diamati", "Sampel readiness: belum diamati")
	diagRequireNone(t, out, "sehat", "aman")
}

// TestAIDiagTimestampsRenderWIB pins the owner card clock: both the "Diambil"
// sample time and the cached "Sampel readiness" stamp render as WIB date+time
// with seconds and an explicit label, including UTC instants that cross the
// date line into the next WIB day. The stored RFC3339 string is never echoed.
func TestAIDiagTimestampsRenderWIB(t *testing.T) {
	d := newDiagHarness(t)
	// 2026-12-14T20:39:29Z and 20:31:58Z are 2026-12-15 03:39/03:31 WIB.
	d.snap = RuntimeDiagnostics{
		GeneratedAt:     time.Date(2026, 12, 14, 20, 39, 29, 0, time.UTC),
		Version:         "v1",
		Commit:          "c1",
		ReadinessStatus: "ok",
		ReadinessAt:     "2026-12-14T20:31:58Z",
	}
	d.h.msgr.replies = nil
	if err := d.run(context.Background(), diagEnv("aidiag", false), d.h.msgr); err != nil {
		t.Fatalf("aidiag: %v", err)
	}
	if len(d.h.msgr.replies) != 1 {
		t.Fatalf("replies = %d, want exactly one", len(d.h.msgr.replies))
	}
	out := d.h.msgr.replies[0]
	diagRequireAll(t, out,
		"Diambil: 2026-12-15 03:39:29 WIB",
		"Sampel readiness: 2026-12-15 03:31:58 WIB",
	)
	diagRequireNone(t, out, "2026-12-14T", "20:39:29Z", "20:31:58Z")
	d.snap.GeneratedAt = time.Date(2026, 12, 14, 10, 39, 29, 0, time.UTC)
	d.snap.ReadinessAt = "2026-12-14T10:31:58Z"
	diagRequireAll(t, renderAIDiag(d.snap, true, time.Time{}),
		"Diambil: 2026-12-14 17:39:29 WIB", "Sampel readiness: 2026-12-14 17:31:58 WIB")
}

// TestAIDiagReadinessTimestampFallback keeps the cached stamp safe: an empty,
// malformed or hostile ReadinessAt renders "belum diamati" and never reaches
// the card verbatim, so it cannot forge a row or fabricate a time.
func TestAIDiagReadinessTimestampFallback(t *testing.T) {
	cases := []string{"", "   ", "not-a-time", "2026-13-99T99:99:99Z", "2026-12-14T10:31:58"}
	for _, at := range cases {
		t.Run(fmt.Sprintf("%q", at), func(t *testing.T) {
			d := newDiagHarness(t)
			d.snap = RuntimeDiagnostics{GeneratedAt: time.Now(), Version: "v1", Commit: "c1", ReadinessAt: at}
			d.h.msgr.replies = nil
			if err := d.run(context.Background(), diagEnv("aidiag", false), d.h.msgr); err != nil {
				t.Fatalf("aidiag: %v", err)
			}
			if len(d.h.msgr.replies) != 1 {
				t.Fatalf("replies = %d, want exactly one", len(d.h.msgr.replies))
			}
			out := d.h.msgr.replies[0]
			diagRequireAll(t, out, "Sampel readiness: belum diamati")
			if s := strings.TrimSpace(at); s != "" {
				diagRequireNone(t, out, s)
			}
		})
	}
}

// ── dispatcher guards ──────────────────────────────────────────────────────

// TestAIDiagDispatcherGuardsDenyBeforeDiagnostics exercises the REAL dispatch
// pipeline: non-owner and owner-in-group are rejected by OwnerOnly/PrivateOnly
// BEFORE credit reserve and before the diagnostic callback. Neither denied
// frame may send a diagnostic card; the only reply is the guard hint.
func TestAIDiagDispatcherGuardsDenyBeforeDiagnostics(t *testing.T) {
	d := newDiagHarness(t)
	disp := diagDispatcher(d.h, d.h.msgr)

	cases := []struct {
		name    string
		sender  string
		isGroup bool
		message string
	}{
		{"nonowner DM", userJID, false, "aidiag-nonowner"},
		{"owner group", ownerJID, true, "aidiag-owner-group"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d.h.msgr.replies = nil
			env := diagEnv("aidiag", tc.isGroup)
			env.SenderJID, env.MessageID = tc.sender, tc.message
			if got := disp.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultGuardRejected {
				t.Fatalf("dispatch = %v, want ResultGuardRejected", got)
			}
			if d.calls != 0 {
				t.Fatalf("denied frame called diagnostics %d times", d.calls)
			}
			if len(d.h.msgr.replies) != 1 {
				t.Fatalf("replies = %d, want exactly the guard hint", len(d.h.msgr.replies))
			}
			if diagIsCard(d.h.msgr.replies) {
				t.Fatalf("denied frame sent a diagnostic card: %v", d.h.msgr.replies)
			}
		})
	}
}

// TestAIDiagOwnerDMRunsOnce proves the admitted owner DM calls the callback
// exactly once and sends exactly one card. Neither identity has credits seeded:
// the owner succeeds (existing owner bypass) while the non-owner above was
// refused before reserve, so no tariff behavior changed.
func TestAIDiagOwnerDMRunsOnce(t *testing.T) {
	d := newDiagHarness(t)
	d.h.msgr.replies = nil
	disp := diagDispatcher(d.h, d.h.msgr)
	env := diagEnv("aidiag", false)
	env.SenderJID, env.MessageID = ownerJID, "aidiag-owner-dm"

	if got := disp.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("owner DM dispatch = %v, want ResultOK", got)
	}
	if d.calls != 1 {
		t.Fatalf("callback called %d times, want 1", d.calls)
	}
	if len(d.h.msgr.replies) != 1 {
		t.Fatalf("replies = %d, want exactly one", len(d.h.msgr.replies))
	}
	diagRequireAll(t, d.h.msgr.replies[0], diagCard, "v1.2.3")
}

// ── failure paths ──────────────────────────────────────────────────────────

// TestAIDiagSendFailurePropagates keeps the real transport cause so the
// dispatcher refunds/report honestly instead of claiming a delivered card.
func TestAIDiagSendFailurePropagates(t *testing.T) {
	d := newDiagHarness(t)
	d.h.msgr.replies = nil
	err := d.run(context.Background(), diagEnv("aidiag", false), diagFailReply{captureMessenger: &d.h.msgr.captureMessenger})
	if !errors.Is(err, errDiagSend) {
		t.Fatalf("send error = %v, want wrapped %v", err, errDiagSend)
	}
	if d.calls != 1 {
		t.Fatalf("callback called %d times, want 1", d.calls)
	}
}

// TestAIDiagCancelledContextSkipsCallbackAndSend proves a canceled admission
// never reads diagnostics and never replies.
func TestAIDiagCancelledContextSkipsCallbackAndSend(t *testing.T) {
	d := newDiagHarness(t)
	d.h.msgr.replies = nil
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := d.run(ctx, diagEnv("aidiag", false), d.h.msgr)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled dispatch err = %v, want context.Canceled", err)
	}
	if d.calls != 0 {
		t.Fatalf("canceled context called diagnostics %d times", d.calls)
	}
	if len(d.h.msgr.replies) != 0 {
		t.Fatalf("canceled context sent replies: %v", d.h.msgr.replies)
	}
}
