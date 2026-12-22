package commands

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const (
	ownerTargetJID = "6281234567890@s.whatsapp.net"
	otherTargetJID = "628777777777@s.whatsapp.net"
)

// ownerHarness wires the owner command family against a real temp SQLite store
// and a real frozen router. No WhatsApp socket, no mocked tables.
type ownerHarness struct {
	t      *testing.T
	db     *store.DB
	router *dispatch.Router
	deps   *Deps
	msgr   *captureMessenger
	owner  string
}

func newOwnerHarness(t *testing.T) *ownerHarness {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{
		AppDataPath: filepath.Join(t.TempDir(), "owner.sqlite"),
	})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	h := &ownerHarness{t: t, db: db, msgr: &captureMessenger{}, owner: ownerJID}
	h.deps = &Deps{Credits: credits.NewService(db), DB: db}
	reg := dispatch.NewRegistry()
	if err := RegisterOwnerCommands(reg, h.deps, func(jid, _ string) bool {
		return jid == ownerJID
	}); err != nil {
		t.Fatalf("register owner commands: %v", err)
	}
	h.router = reg.Freeze()
	return h
}

// call runs one owner command through the frozen router with a direct
// CommandContext (handler-level test: guards are exercised separately).
func (h *ownerHarness) call(env ingest.Envelope) (*dispatch.CommandContext, error) {
	h.t.Helper()
	env.Prefix, env.Kind, env.Timestamp = ".", ingest.KindMessage, time.Now()
	if env.MessageID == "" {
		env.MessageID = "owner-" + env.Command
	}
	route, ok := h.router.Lookup(env.Command)
	if !ok {
		h.t.Fatalf("command %q not registered", env.Command)
	}
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming(env.Command, observability.ChatDM),
		IsOwner:  env.SenderJID == ownerJID,
		Reply:    h.msgr,
	}
	err := route.Spec.Handler(context.Background(), cc)
	return cc, err
}

// reply runs the command and returns its last reply text.
func (h *ownerHarness) reply(env ingest.Envelope) string {
	h.t.Helper()
	h.msgr.replies = nil
	if _, err := h.call(env); err != nil {
		h.t.Fatalf("%s: %v", env.Command, err)
	}
	if len(h.msgr.replies) == 0 {
		h.t.Fatalf("%s produced no reply", env.Command)
	}
	return h.msgr.replies[len(h.msgr.replies)-1]
}

func ownerEnv(cmd string, args ...string) ingest.Envelope {
	return ingest.Envelope{
		ChatJID: userJID, SenderJID: ownerJID,
		Command: cmd, RawArgs: strings.Join(args, " "), Args: args,
	}
}

// ── registration + guard flags ─────────────────────────────────────────────

func TestOwnerCommandsRegistrationAndFlags(t *testing.T) {
	h := newOwnerHarness(t)
	private := map[string]bool{"affinitylist": true, "listuser": true}
	for _, name := range []string{
		"setplan", "addcredit", "setaffinity", "affinitylist", "resetcredit", "listuser", "banned", "unbanned",
	} {
		route, ok := h.router.Lookup(name)
		if !ok {
			t.Fatalf("%q missing from router", name)
		}
		if !route.Spec.OwnerOnly {
			t.Fatalf("%q must be OwnerOnly", name)
		}
		if private[name] && !route.Spec.PrivateOnly {
			t.Fatalf("%q must be PrivateOnly (DM-only output)", name)
		}
	}
	for alias, want := range map[string]string{
		"userplan": "setplan", "topupcredit": "addcredit", "setaff": "setaffinity",
		"afflist": "affinitylist", "resetlimit": "resetcredit", "resetrate": "resetcredit",
	} {
		route, ok := h.router.Lookup(alias)
		if !ok || route.Name() != want {
			t.Fatalf("alias %q → %v, want %q", alias, route, want)
		}
	}
	if err := RegisterOwnerCommands(dispatch.NewRegistry(), &Deps{}, nil); err == nil {
		t.Fatal("registration without a store must fail loudly")
	}
}

// ── .setplan ───────────────────────────────────────────────────────────────

func TestSetPlanMentionWritesPlanOnly(t *testing.T) {
	h := newOwnerHarness(t)
	if _, err := h.db.GetOrCreateProfile(context.Background(), ownerTargetJID, "Target"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.AddCredits(context.Background(), ownerTargetJID, 42); err != nil {
		t.Fatal(err)
	}
	env := ownerEnv("setplan", "@6281234567890", "pro")
	env.MentionedJIDs = []string{ownerTargetJID}
	out := h.reply(env)
	if !strings.Contains(out, "Pro") || !strings.Contains(out, "1800") {
		t.Fatalf("setplan reply = %q", out)
	}
	p, err := h.db.GetProfile(context.Background(), ownerTargetJID)
	if err != nil {
		t.Fatal(err)
	}
	if p.Plan != "pro" {
		t.Fatalf("plan = %q, want pro", p.Plan)
	}
	if p.Credits != 42 || p.PushName != "Target" {
		t.Fatalf("setplan touched unrelated fields: %+v", p)
	}
}

func TestSetPlanRejectsOwnerPlanAndInvalidPlan(t *testing.T) {
	h := newOwnerHarness(t)
	env := ownerEnv("setplan", "@6281234567890", "owner")
	env.MentionedJIDs = []string{ownerTargetJID}
	if out := h.reply(env); !strings.Contains(out, "ga bisa di-set") {
		t.Fatalf("owner plan reply = %q", out)
	}
	if _, err := h.db.GetProfile(context.Background(), ownerTargetJID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("owner plan rejection must not write a row, got %v", err)
	}

	env = ownerEnv("setplan", "@6281234567890", "platinum")
	env.MentionedJIDs = []string{ownerTargetJID}
	if out := h.reply(env); !strings.Contains(out, "plan ga valid") {
		t.Fatalf("invalid plan reply = %q", out)
	}
}

func TestSetPlanMissingTargetShowsTutorial(t *testing.T) {
	h := newOwnerHarness(t)
	out := h.reply(ownerEnv("setplan", "pro"))
	if !strings.Contains(out, "tag/reply/isi nomor") || !strings.Contains(out, ".setplan 08xxxxxxxxxx pro") {
		t.Fatalf("missing target reply = %q", out)
	}
	// Never mutates the sender as a fallback (v1 tutorial behaviour).
	if _, err := h.db.GetProfile(context.Background(), ownerJID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing target mutated the sender: %v", err)
	}
}

// ── .addcredit ─────────────────────────────────────────────────────────────

func TestAddCreditPhoneTargetKeepsAmountSeparate(t *testing.T) {
	h := newOwnerHarness(t)
	out := h.reply(ownerEnv("addcredit", "085179749266", "100"))
	if !strings.Contains(out, "+100") {
		t.Fatalf("addcredit reply = %q", out)
	}
	p, err := h.db.GetProfile(context.Background(), "6285179749266@s.whatsapp.net")
	if err != nil {
		t.Fatalf("phone target not resolved: %v", err)
	}
	if p.Credits != 100 {
		t.Fatalf("credits = %d, want 100 (amount must never become the target)", p.Credits)
	}
}

func TestAddCreditJournalsAdjustment(t *testing.T) {
	h := newOwnerHarness(t)
	env := ownerEnv("addcredit", "@6281234567890", "250")
	env.MentionedJIDs = []string{ownerTargetJID}
	h.reply(env)
	var n int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions
		WHERE jid = ? AND status = 'committed' AND cost = 250 AND reason = 'manual_topup'`,
		ownerTargetJID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("journaled adjustments = %d, want 1", n)
	}
}

func TestAddCreditRejectsMissingOrInvalidAmount(t *testing.T) {
	h := newOwnerHarness(t)
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no-amount", []string{"@6281234567890"}},
		{"zero", []string{"@6281234567890", "0"}},
		{"not-a-number", []string{"@6281234567890", "banyak"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := ownerEnv("addcredit", tc.args...)
			env.MentionedJIDs = []string{ownerTargetJID}
			out := h.reply(env)
			if !strings.Contains(out, "tag/reply/isi nomor") {
				t.Fatalf("reply = %q, want the usage tutorial", out)
			}
			if _, err := h.db.GetProfile(context.Background(), ownerTargetJID); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("invalid amount wrote a row: %v", err)
			}
		})
	}
}

func TestAddCreditRejectsOverMaxBound(t *testing.T) {
	h := newOwnerHarness(t)
	env := ownerEnv("addcredit", "@6281234567890", "1000000001")
	env.MentionedJIDs = []string{ownerTargetJID}
	if out := h.reply(env); !strings.Contains(out, "maksimal") {
		t.Fatalf("over-max reply = %q", out)
	}
	if _, err := h.db.GetProfile(context.Background(), ownerTargetJID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("over-max topup wrote a row: %v", err)
	}
}

// TestAddCreditNeverTreatsAmountAsTarget is the v1 regression the tutorial
// exists for: a bare amount with no target must not resolve to a phone.
func TestAddCreditNeverTreatsAmountAsTarget(t *testing.T) {
	h := newOwnerHarness(t)
	out := h.reply(ownerEnv("addcredit", "100"))
	if !strings.Contains(out, "tag/reply/isi nomor") {
		t.Fatalf("bare amount reply = %q", out)
	}
	total, err := h.db.CountProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 {
		t.Fatalf("bare amount created %d profiles", total)
	}
}

// ── .setaffinity ───────────────────────────────────────────────────────────

func TestSetAffinityNonOwnerCannotGetSoulbound(t *testing.T) {
	h := newOwnerHarness(t)
	env := ownerEnv("setaffinity", "@628777777777", "soulbound")
	env.MentionedJIDs = []string{otherTargetJID}
	out := h.reply(env)
	if !strings.Contains(out, "soulbound khusus owner") {
		t.Fatalf("non-owner soulbound reply = %q", out)
	}
	if _, err := h.db.GetProfile(context.Background(), otherTargetJID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("refused soulbound write still created a row: %v", err)
	}
}

func TestSetAffinityOwnerGetsSoulbound(t *testing.T) {
	h := newOwnerHarness(t)
	env := ownerEnv("setaffinity", "@628999999999", "soulbound")
	env.MentionedJIDs = []string{ownerJID}
	if out := h.reply(env); !strings.Contains(out, "Soulbound") {
		t.Fatalf("owner soulbound reply = %q", out)
	}
	p, err := h.db.GetProfile(context.Background(), ownerJID)
	if err != nil {
		t.Fatal(err)
	}
	if !p.AffinityOverride.Valid || p.AffinityOverride.String != "soulbound" {
		t.Fatalf("override = %+v", p.AffinityOverride)
	}
}

// TestSetAffinityNilVerifierFailsClosed proves an unwired verifier can never
// hand out soulbound.
func TestSetAffinityNilVerifierFailsClosed(t *testing.T) {
	h := newOwnerHarness(t)
	reg := dispatch.NewRegistry()
	deps := &Deps{Credits: credits.NewService(h.db), DB: h.db}
	if err := RegisterOwnerCommands(reg, deps, nil); err != nil {
		t.Fatal(err)
	}
	router := reg.Freeze()
	route, _ := router.Lookup("setaffinity")
	env := ingest.Envelope{
		ChatJID: userJID, SenderJID: ownerJID, Command: "setaffinity",
		Args: []string{"@628999999999", "soulbound"}, MentionedJIDs: []string{ownerJID},
	}
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("setaffinity", observability.ChatDM), Reply: h.msgr}
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatal(err)
	}
	if out := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(out, "soulbound khusus owner") {
		t.Fatalf("nil verifier reply = %q", out)
	}
}

func TestSetAffinityInvalidTierListsChoices(t *testing.T) {
	h := newOwnerHarness(t)
	env := ownerEnv("setaffinity", "@6281234567890", "bestie")
	env.MentionedJIDs = []string{ownerTargetJID}
	out := h.reply(env)
	if !strings.Contains(out, "tier ga valid") || !strings.Contains(out, "inseparable") {
		t.Fatalf("invalid tier reply = %q", out)
	}
}

// ── .affinitylist ──────────────────────────────────────────────────────────

func TestAffinityListShowsOverridesOnly(t *testing.T) {
	h := newOwnerHarness(t)
	if err := h.db.SetAffinityOverride(context.Background(), ownerTargetJID, "homie"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.GetOrCreateProfile(context.Background(), otherTargetJID, "NoOverride"); err != nil {
		t.Fatal(err)
	}
	out := h.reply(ownerEnv("affinitylist"))
	if !strings.Contains(out, "Homie") || !strings.Contains(out, "6281234567890") {
		t.Fatalf("affinitylist reply = %q", out)
	}
	if strings.Contains(out, "628777777777") {
		t.Fatalf("affinitylist listed a profile with no override: %q", out)
	}
}

func TestAffinityListEmpty(t *testing.T) {
	h := newOwnerHarness(t)
	if out := h.reply(ownerEnv("afflist")); !strings.Contains(out, "belum ada") {
		t.Fatalf("empty affinitylist reply = %q", out)
	}
}

// ── .resetcredit ───────────────────────────────────────────────────────────

func TestResetCreditRestoresAllowanceKeepsBalance(t *testing.T) {
	h := newOwnerHarness(t)
	ctx := context.Background()
	if err := h.db.SetPlan(ctx, ownerTargetJID, "lite"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.AddTopupCredit(ctx, ownerTargetJID, 640, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := h.db.CheckAndIncrementRateLimit(ctx, "rl:"+ownerTargetJID+":setplan", 5, 60_000, 0); err != nil {
		t.Fatal(err)
	}
	env := ownerEnv("resetcredit", "@6281234567890")
	env.MentionedJIDs = []string{ownerTargetJID}
	out := h.reply(env)
	if !strings.Contains(out, "ga disentuh") {
		t.Fatalf("resetcredit reply = %q", out)
	}
	p, err := h.db.GetProfile(ctx, ownerTargetJID)
	if err != nil {
		t.Fatal(err)
	}
	if p.Credits != 640 {
		t.Fatalf("permanent balance changed: %d", p.Credits)
	}
	if p.DailyCredits != 250 {
		t.Fatalf("daily allowance = %d, want 250 (lite)", p.DailyCredits)
	}
	var n int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM rate_limits WHERE scope_key LIKE ?`,
		"rl:"+ownerTargetJID+":%").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rate limit windows left behind: %d", n)
	}
}

func TestResetCreditMissingProfile(t *testing.T) {
	h := newOwnerHarness(t)
	env := ownerEnv("resetlimit", "@6281234567890")
	env.MentionedJIDs = []string{ownerTargetJID}
	if out := h.reply(env); !strings.Contains(out, "belum punya profil") {
		t.Fatalf("missing profile reply = %q", out)
	}
}

// ── .listuser ──────────────────────────────────────────────────────────────

func TestListUserPagesAreBounded(t *testing.T) {
	h := newOwnerHarness(t)
	ctx := context.Background()
	for i := 0; i < listPageSize+3; i++ {
		jid := fmt.Sprintf("6281000%03d@s.whatsapp.net", i)
		if _, err := h.db.GetOrCreateProfile(ctx, jid, ""); err != nil {
			t.Fatal(err)
		}
	}
	// Default .listuser is the complete list (no hidden page crop).
	complete := h.reply(ownerEnv("listuser"))
	if strings.Count(complete, "@s.whatsapp.net") != 0 {
		t.Fatalf("listuser leaked raw JIDs: %q", complete)
	}
	if n := strings.Count(complete, "Plan:"); n != listPageSize+3 {
		t.Fatalf("complete rows = %d, want %d", n, listPageSize+3)
	}
	if strings.Contains(complete, ".listuser 2") {
		t.Fatalf("complete list advertised another page: %q", complete)
	}
	if !strings.HasPrefix(complete, "*Daftar User*") {
		t.Fatalf("complete list missing bold heading: %q", complete)
	}
	if strings.Contains(complete, "- 1.") || !strings.Contains(complete, "\n1. ") {
		t.Fatalf("numbering is double-bulleted or missing: %q", complete)
	}
	// Explicit page compatibility stays bounded.
	first := h.reply(ownerEnv("listuser", "1"))
	if n := strings.Count(first, "Plan:"); n != listPageSize {
		t.Fatalf("page 1 rows = %d, want %d", n, listPageSize)
	}
	if !strings.Contains(first, ".listuser 2") {
		t.Fatalf("page 1 missing next-page hint: %q", first)
	}
	second := h.reply(ownerEnv("listuser", "2"))
	if n := strings.Count(second, "Plan:"); n != 3 {
		t.Fatalf("page 2 rows = %d, want 3", n)
	}
	if strings.Contains(second, ".listuser 3") {
		t.Fatalf("last page advertised another page: %q", second)
	}
}

// TestListUserTraceableIdentity proves the owner list keeps the full PN, keeps
// an unresolved LID opaque and traceable (full raw LID JID labelled), and never
// falls back to the old indistinguishable "anggota (LID)" label.
func TestListUserTraceableIdentity(t *testing.T) {
	h := newOwnerHarness(t)
	ctx := context.Background()
	pn := "628111000001@s.whatsapp.net"
	lid := "30168034869324@lid"
	for _, jid := range []string{pn, lid} {
		if _, err := h.db.GetOrCreateProfile(ctx, jid, ""); err != nil {
			t.Fatal(err)
		}
	}
	out := h.reply(ownerEnv("listuser"))
	if !strings.Contains(out, "628111000001") {
		t.Fatalf("full phone number not shown: %q", out)
	}
	if strings.Contains(out, "@s.whatsapp.net") {
		t.Fatalf("raw PN JID leaked: %q", out)
	}
	if !strings.Contains(out, "ID WhatsApp (LID): `30168034869324@lid`") {
		t.Fatalf("unresolved LID not traceable with full raw JID: %q", out)
	}
	if strings.Contains(out, "anggota (LID)") {
		t.Fatalf("old indistinguishable LID label returned: %q", out)
	}
}

func TestListUserRejectsBadPage(t *testing.T) {
	h := newOwnerHarness(t)
	for _, arg := range []string{"0", "-2", "abc"} {
		if out := h.reply(ownerEnv("listuser", arg)); !strings.Contains(out, "nomor halaman") {
			t.Fatalf("page %q reply = %q", arg, out)
		}
	}
	if out := h.reply(ownerEnv("listuser", "9999")); !strings.Contains(out, "halaman kegedean") {
		t.Fatalf("huge page reply = %q", out)
	}
}

// ── .banned / .unbanned ────────────────────────────────────────────────────

func TestBannedSetsDeadlineAndPreservesExtraJSON(t *testing.T) {
	h := newOwnerHarness(t)
	ctx := context.Background()
	if _, err := h.db.GetOrCreateProfile(ctx, ownerTargetJID, "Target"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.SetAffinityOverride(ctx, ownerTargetJID, "homie"); err != nil {
		t.Fatal(err)
	}
	env := ownerEnv("banned", "@6281234567890", "2h")
	env.MentionedJIDs = []string{ownerTargetJID}
	out := h.reply(env)
	if !strings.Contains(out, "dibanned") || !strings.Contains(out, "2h") {
		t.Fatalf("banned reply = %q", out)
	}
	p, err := h.db.GetProfile(ctx, ownerTargetJID)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Banned {
		t.Fatal("banned flag not set")
	}
	if !strings.Contains(p.ExtraJSON, "bannedUntil") {
		t.Fatalf("expiry not preserved in extra_json: %s", p.ExtraJSON)
	}
	if !p.AffinityOverride.Valid || p.AffinityOverride.String != "homie" {
		t.Fatalf("unrelated field lost: %+v", p.AffinityOverride)
	}

	h.msgr.replies = nil
	if out := h.reply(ownerEnv("unbanned", "@6281234567890")); !strings.Contains(out, "dicabut") {
		t.Fatalf("unbanned reply = %q", out)
	}
	p, err = h.db.GetProfile(ctx, ownerTargetJID)
	if err != nil {
		t.Fatal(err)
	}
	if p.Banned {
		t.Fatal("ban not lifted")
	}
	if strings.Contains(p.ExtraJSON, "bannedUntil") {
		t.Fatalf("deadline left in extra_json: %s", p.ExtraJSON)
	}
}

func TestBannedRequiresValidDuration(t *testing.T) {
	h := newOwnerHarness(t)
	for _, arg := range []string{"lama", "0d", "5x"} {
		env := ownerEnv("banned", "@6281234567890", arg)
		env.MentionedJIDs = []string{ownerTargetJID}
		if out := h.reply(env); !strings.Contains(out, "tag/reply/isi nomor") {
			t.Fatalf("duration %q reply = %q", arg, out)
		}
	}
}

func TestUnbannedMissingProfile(t *testing.T) {
	h := newOwnerHarness(t)
	env := ownerEnv("unbanned", "@6281234567890")
	env.MentionedJIDs = []string{ownerTargetJID}
	if out := h.reply(env); !strings.Contains(out, "belum punya profil") {
		t.Fatalf("unbanned missing reply = %q", out)
	}
}

// ── target parsers ─────────────────────────────────────────────────────────

func TestResolveOwnerTargetSources(t *testing.T) {
	quoted := &ingest.QuotedMessage{Participant: "628111111111@s.whatsapp.net"}
	cases := []struct {
		name   string
		env    ingest.Envelope
		want   string
		source string
	}{
		{"mention-wins", ingest.Envelope{
			MentionedJIDs: []string{ownerTargetJID}, Args: []string{"081234567890", "pro"},
			Quoted: quoted,
		}, ownerTargetJID, "mention"},
		{"quoted-falls-back", ingest.Envelope{
			Quoted: quoted, Args: []string{"pro"},
		}, "628111111111@s.whatsapp.net", "quoted"},
		{"quoted-alt-phone", ingest.Envelope{
			Quoted:               &ingest.QuotedMessage{Participant: "123456789012345@lid"},
			QuotedParticipantAlt: otherTargetJID,
		}, otherTargetJID, "quoted"},
		{"phone-arg-zero-prefix", ingest.Envelope{
			Args: []string{"085179749266", "100"},
		}, "6285179749266@s.whatsapp.net", "phone"},
		{"phone-arg-62-prefix", ingest.Envelope{
			Args: []string{"6285179749266", "100"},
		}, "6285179749266@s.whatsapp.net", "phone"},
		{"device-suffix-stripped", ingest.Envelope{
			MentionedJIDs: []string{"6281234567890:12@s.whatsapp.net"},
		}, ownerTargetJID, "mention"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveOwnerTarget(tc.env)
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if got.JID != tc.want || got.Source != tc.source {
				t.Fatalf("got %+v, want {%s %s}", got, tc.want, tc.source)
			}
		})
	}
}

func TestResolveOwnerTargetFailures(t *testing.T) {
	cases := []struct {
		name string
		env  ingest.Envelope
		want error
	}{
		{"missing", ingest.Envelope{Args: []string{"pro"}}, errTargetMissing},
		{"amount-not-phone", ingest.Envelope{Args: []string{"100"}}, errTargetMissing},
		{"short-number", ingest.Envelope{Args: []string{"081234"}}, errTargetMissing},
		{"group-jid", ingest.Envelope{Args: []string{"120363021212121212@g.us"}}, errTargetMissing},
		{"opaque-lid-mention", ingest.Envelope{
			MentionedJIDs: []string{"123456789012345@lid"},
		}, errTargetOpaqueLID},
		{"opaque-lid-quote", ingest.Envelope{
			Quoted: &ingest.QuotedMessage{Participant: "123456789012345@lid"},
		}, errTargetOpaqueLID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := resolveOwnerTarget(tc.env); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestOpaqueLIDReplyIsHonest(t *testing.T) {
	h := newOwnerHarness(t)
	env := ownerEnv("addcredit", "@123456789012345", "100")
	env.MentionedJIDs = []string{"123456789012345@lid"}
	out := h.reply(env)
	if !strings.Contains(out, "LID") {
		t.Fatalf("opaque LID reply = %q", out)
	}
	total, err := h.db.CountProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 {
		t.Fatalf("LID target created %d rows", total)
	}
}

func TestParseBanDuration(t *testing.T) {
	cases := []struct {
		args []string
		want time.Duration
		ok   bool
	}{
		{[]string{"30m"}, 30 * time.Minute, true},
		{[]string{"12h"}, 12 * time.Hour, true},
		{[]string{"7d"}, 7 * 24 * time.Hour, true},
		{[]string{"1d", "2h"}, 26 * time.Hour, true},
		{[]string{"2w"}, 14 * 24 * time.Hour, true},
		{[]string{"45s"}, 45 * time.Second, true},
		{[]string{}, 0, false},
		{[]string{"lama"}, 0, false},
		{[]string{"d"}, 0, false},
		{[]string{"0d"}, 0, false},
		{[]string{"-1d"}, 0, false},
		{[]string{"5x"}, 0, false},
		{[]string{"999999999999999999999d"}, 0, false},
	}
	for _, tc := range cases {
		got, ok := parseBanDuration(tc.args)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("parseBanDuration(%v) = %v,%v want %v,%v", tc.args, got, ok, tc.want, tc.ok)
		}
	}
}

func TestArgsWithoutTargetStripsEveryTargetForm(t *testing.T) {
	env := ingest.Envelope{Args: []string{"@6285179749266", "6285179749266", "085179749266", "100"}}
	got := argsWithoutTarget(env, "6285179749266@s.whatsapp.net")
	if len(got) != 1 || got[0] != "100" {
		t.Fatalf("argsWithoutTarget = %v, want [100]", got)
	}
}

// TestOwnerCommandsCoexistWithRegisterAll proves the parent's one-line wiring
// (RegisterAll then RegisterOwnerCommands) cannot fail on a duplicate name or
// alias, and that the owner routes resolve on the frozen router.
func TestOwnerCommandsCoexistWithRegisterAll(t *testing.T) {
	db, err := store.Open(context.Background(), store.Options{
		AppDataPath: filepath.Join(t.TempDir(), "coexist.sqlite"),
	})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	deps := &Deps{Credits: credits.NewService(db), DB: db}
	reg := dispatch.NewRegistry()
	if err := RegisterAll(reg, deps); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	if err := RegisterOwnerCommands(reg, deps, func(jid, _ string) bool { return jid == ownerJID }); err != nil {
		t.Fatalf("owner registration collides with RegisterAll: %v", err)
	}
	router := reg.Freeze()
	for _, name := range []string{"setplan", "addcredit", "setaffinity", "affinitylist", "resetcredit", "listuser", "banned", "unbanned"} {
		if _, ok := router.Lookup(name); !ok {
			t.Fatalf("%q missing after combined registration", name)
		}
	}
}

// ── dispatcher guards ──────────────────────────────────────────────────────

// ownerDispatch runs one envelope through the real Dispatcher so OwnerOnly and
// PrivateOnly are enforced exactly like production.
func (h *ownerHarness) ownerDispatch(env ingest.Envelope) dispatch.Result {
	h.t.Helper()
	env.Prefix, env.Kind, env.Timestamp = ".", ingest.KindMessage, time.Now()
	d := &dispatch.Dispatcher{
		Router: h.router, Credits: h.deps.Credits, DB: h.db,
		Deduper:       ingest.NewDeduper(0, 0, 0),
		Reply:         h.msgr,
		Owner:         func(jid, _ string) bool { return jid == ownerJID },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	return d.Dispatch(context.Background(), env, time.Now())
}

// TestOwnerCommandsRejectGroupAdminNonOwner proves a group admin who is not
// the owner is refused by the OwnerOnly guard.
func TestOwnerCommandsRejectGroupAdminNonOwner(t *testing.T) {
	h := newOwnerHarness(t)
	for _, cmd := range []string{"setplan", "addcredit", "setaffinity", "affinitylist", "resetcredit", "listuser", "banned", "unbanned"} {
		env := ingest.Envelope{
			MessageID: "guard-" + cmd, ChatJID: "120363021212121212@g.us", SenderJID: userJID,
			IsGroup: true, Command: cmd, Args: []string{"@6281234567890", "100"},
			MentionedJIDs: []string{ownerTargetJID},
		}
		if got := h.ownerDispatch(env); got != dispatch.ResultGuardRejected {
			t.Fatalf(".%s as group admin non-owner = %v, want GuardRejected", cmd, got)
		}
	}
	total, err := h.db.CountProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 {
		t.Fatalf("guard-rejected commands wrote %d rows", total)
	}
}

// TestPrivateOnlyListsRejectedInGroup proves the per-user listings never run in
// a group room, even for the owner.
func TestPrivateOnlyListsRejectedInGroup(t *testing.T) {
	h := newOwnerHarness(t)
	for _, cmd := range []string{"affinitylist", "listuser"} {
		env := ingest.Envelope{
			MessageID: "priv-" + cmd, ChatJID: "120363021212121212@g.us", SenderJID: ownerJID,
			IsGroup: true, Command: cmd,
		}
		if got := h.ownerDispatch(env); got != dispatch.ResultGuardRejected {
			t.Fatalf(".%s in group = %v, want GuardRejected", cmd, got)
		}
	}
	// Same commands are allowed in DM.
	if got := h.ownerDispatch(ingest.Envelope{
		MessageID: "priv-dm", ChatJID: userJID, SenderJID: ownerJID, Command: "listuser",
	}); got != dispatch.ResultOK {
		t.Fatalf(".listuser in DM = %v, want OK", got)
	}
}

// TestOwnerDispatchHappyPath proves the guarded path still writes.
func TestOwnerDispatchHappyPath(t *testing.T) {
	h := newOwnerHarness(t)
	env := ingest.Envelope{
		MessageID: "owner-ok", ChatJID: userJID, SenderJID: ownerJID,
		Command: "addcredit", Args: []string{"@6281234567890", "75"},
		MentionedJIDs: []string{ownerTargetJID},
	}
	if got := h.ownerDispatch(env); got != dispatch.ResultOK {
		t.Fatalf("owner .addcredit = %v, want OK", got)
	}
	p, err := h.db.GetProfile(context.Background(), ownerTargetJID)
	if err != nil {
		t.Fatal(err)
	}
	if p.Credits != 75 {
		t.Fatalf("credits = %d, want 75", p.Credits)
	}
}

// ── concurrency ────────────────────────────────────────────────────────────

// TestConcurrentTopupsStayExact proves N concurrent adjustments land exactly,
// with one journal row each and no lost update.
func TestConcurrentTopupsStayExact(t *testing.T) {
	h := newOwnerHarness(t)
	const workers, each = 12, 25
	var wg sync.WaitGroup
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = h.db.AddTopupCredit(context.Background(), ownerTargetJID, each, "manual_topup")
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
	}
	p, err := h.db.GetProfile(context.Background(), ownerTargetJID)
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(workers * each); p.Credits != want {
		t.Fatalf("balance = %d, want %d", p.Credits, want)
	}
	var n int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE jid = ? AND status = 'committed'`,
		ownerTargetJID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != workers {
		t.Fatalf("journal rows = %d, want %d", n, workers)
	}
}
