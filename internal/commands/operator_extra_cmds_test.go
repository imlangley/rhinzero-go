// operator_extra_cmds_test.go - offline tests for the bounded operator/utility
// parity family (operator_extra_cmds.go). No network and no WhatsApp socket:
// the keyed fetch and the newsletter transport are injected fakes.
package commands

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// fakeNewsletter is an offline NewsletterTransport.
type fakeNewsletter struct {
	info      NewsletterInfo
	infoErr   error
	reactErr  error
	reactJID  string
	reactID   int
	reactEmo  string
	reactCall int
	infoCode  string
}

func (f *fakeNewsletter) NewsletterInfoByInvite(_ context.Context, code string) (NewsletterInfo, error) {
	f.infoCode = code
	return f.info, f.infoErr
}

func (f *fakeNewsletter) NewsletterReact(_ context.Context, jid string, id int, emoji string) error {
	f.reactCall++
	f.reactJID, f.reactID, f.reactEmo = jid, id, emoji
	return f.reactErr
}

// newsMessenger is a captureMessenger that also satisfies NewsletterTransport
// (the production waAdapter likewise satisfies both).
type newsMessenger struct {
	captureMessenger
	news *fakeNewsletter
}

func (n *newsMessenger) NewsletterInfoByInvite(ctx context.Context, code string) (NewsletterInfo, error) {
	return n.news.NewsletterInfoByInvite(ctx, code)
}

func (n *newsMessenger) NewsletterReact(ctx context.Context, jid string, id int, emoji string) error {
	return n.news.NewsletterReact(ctx, jid, id, emoji)
}

type extraHarness struct {
	t      *testing.T
	deps   *Deps
	router *dispatch.Router
	oe     *operatorExtra
	msgr   *newsMessenger
}

func newExtraHarness(t *testing.T) *extraHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "extra.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	cfgPath := filepath.Join(dir, "config.json")
	_ = config.SaveFileAtomic(cfgPath, &config.FileConfig{})
	loaded, _, _ := config.LoadFileWithRecovery(cfgPath)
	news := &fakeNewsletter{info: NewsletterInfo{
		JID: "120363000000000001@newsletter", Name: "Contoh", Subscribers: 7,
		Verified: true, InviteCode: "inviteXYZ", Handle: "contoh", ReactionCodes: "all",
		CreatedAt: time.Unix(1700000000, 0),
	}}
	msgr := &newsMessenger{news: news}
	deps := &Deps{DB: db, Config: config.NewManager(cfgPath, loaded)}
	h := &extraHarness{t: t, deps: deps, msgr: msgr}
	h.oe = newOperatorExtra(deps)
	reg := dispatch.NewRegistry()
	if err := registerOperatorExtra(reg, h.oe); err != nil {
		t.Fatalf("register: %v", err)
	}
	h.router = reg.Freeze()
	deps.Router = h.router
	return h
}

// call runs one command via the frozen route with a direct CommandContext.
func (h *extraHarness) call(env ingest.Envelope) (*dispatch.CommandContext, error) {
	h.t.Helper()
	env.Prefix, env.Kind, env.Timestamp = ".", ingest.KindMessage, time.Now()
	if env.MessageID == "" {
		env.MessageID = "extra-" + env.Command
	}
	route, ok := h.router.Lookup(env.Command)
	if !ok {
		h.t.Fatalf("command %q not registered", env.Command)
	}
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming(env.Command, observability.ChatDM),
		IsOwner:  true,
		Reply:    h.msgr,
	}
	err := route.Spec.Handler(context.Background(), cc)
	return cc, err
}

func (h *extraHarness) reply(env ingest.Envelope) string {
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

// ── .addowner / .delowner ──────────────────────────────────────────────────

// newOwnerListHarness wires the config manager with a seeded owner list and a
// captured env, so Update persists to a real temp file.
func (h *extraHarness) seedOwnerConfig(owners []string, envOwners []string) {
	h.t.Helper()
	if err := h.deps.Config.Update(func(fc *config.FileConfig) error {
		fc.Owner = owners
		return nil
	}); err != nil {
		h.t.Fatalf("seed owner: %v", err)
	}
	h.deps.Env = &config.Env{BotOwnerNumbers: envOwners}
}

func TestAddOwnerCanonicalizesPhoneAndLID(t *testing.T) {
	h := newExtraHarness(t)
	h.seedOwnerConfig([]string{"628111111111@s.whatsapp.net"}, nil)
	out := h.reply(ingest.Envelope{
		ChatJID: "c", Command: "addowner", SenderJID: "628111111111@s.whatsapp.net",
		MentionedJIDs: []string{"0812-9999-8888@s.whatsapp.net", "555000111@lid"},
	})
	if !strings.Contains(out, "udah gua tambahin") {
		t.Fatalf("addowner reply = %q", out)
	}
	got := h.deps.Config.Snapshot().Owner
	want := map[string]bool{"628111111111@s.whatsapp.net": true, "6281299998888@s.whatsapp.net": true, "555000111@lid": true}
	if len(got) != len(want) {
		t.Fatalf("owner list = %v", got)
	}
	for _, o := range got {
		if !want[o] {
			t.Errorf("unexpected owner entry %q", o)
		}
	}
	// duplicate add is a no-op usage outcome, never a fake success.
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "addowner",
		MentionedJIDs: []string{"6281299998888@s.whatsapp.net"}})
	if hint := requireUsage(t, err); !strings.Contains(hint.Message, "udah ada") {
		t.Fatalf("duplicate addowner hint = %q", hint.Message)
	}
}

func TestDelOwnerRefusesSelf(t *testing.T) {
	h := newExtraHarness(t)
	h.seedOwnerConfig([]string{"628111111111@s.whatsapp.net", "628222222222@s.whatsapp.net"}, nil)
	_, err := h.call(ingest.Envelope{
		ChatJID: "c", Command: "delowner", SenderJID: "628111111111@s.whatsapp.net",
		MentionedJIDs: []string{"628111111111@s.whatsapp.net"},
	})
	if hint := requireUsage(t, err); !strings.Contains(hint.Message, "diri sendiri") {
		t.Fatalf("self-del hint = %q", hint.Message)
	}
	if len(h.deps.Config.Snapshot().Owner) != 2 {
		t.Fatal("self-del must not mutate the owner list")
	}
}

func TestDelOwnerRefusesLastOwner(t *testing.T) {
	h := newExtraHarness(t)
	// Sender differs from the sole configured owner so the self-check passes,
	// but removal would still leave zero owners.
	h.seedOwnerConfig([]string{"628222222222@s.whatsapp.net"}, nil)
	_, err := h.call(ingest.Envelope{
		ChatJID: "c", Command: "delowner", SenderJID: "628999999999@s.whatsapp.net",
		MentionedJIDs: []string{"628222222222@s.whatsapp.net"},
	})
	if hint := requireUsage(t, err); !strings.Contains(hint.Message, "owner terakhir") {
		t.Fatalf("last-owner hint = %q", hint.Message)
	}
	if len(h.deps.Config.Snapshot().Owner) != 1 {
		t.Fatal("last-owner removal must be refused")
	}
}

func TestDelOwnerRefusesEnvOwner(t *testing.T) {
	h := newExtraHarness(t)
	h.seedOwnerConfig([]string{"628111111111@s.whatsapp.net"}, []string{"628222222222"})
	_, err := h.call(ingest.Envelope{
		ChatJID: "c", Command: "delowner", SenderJID: "628111111111@s.whatsapp.net",
		MentionedJIDs: []string{"628222222222@s.whatsapp.net"},
	})
	hint := requireUsage(t, err)
	if !strings.Contains(hint.Message, "diatur di server") || !strings.Contains(hint.Message, "tidak bisa dihapus lewat chat") || strings.Contains(hint.Message, "BOT_OWNER_NUMBERS") {
		t.Fatalf("env-owner hint = %q", hint.Message)
	}
	if owners := h.deps.Config.Snapshot().Owner; len(owners) != 1 || owners[0] != "628111111111@s.whatsapp.net" {
		t.Fatalf("env-owner refusal changed owners: %v", owners)
	}
}

func TestDelOwnerRemovesValidTarget(t *testing.T) {
	h := newExtraHarness(t)
	h.seedOwnerConfig([]string{"628111111111@s.whatsapp.net", "628222222222@s.whatsapp.net"}, []string{"628111111111"})
	out := h.reply(ingest.Envelope{
		ChatJID: "c", Command: "delowner", SenderJID: "628111111111@s.whatsapp.net",
		MentionedJIDs: []string{"628222222222@s.whatsapp.net"},
	})
	if !strings.Contains(out, "gua hapus") {
		t.Fatalf("delowner reply = %q", out)
	}
	got := h.deps.Config.Snapshot().Owner
	if len(got) != 1 || got[0] != "628111111111@s.whatsapp.net" {
		t.Fatalf("owner list after del = %v", got)
	}
}

// TestOwnerFeedbackOmitsRawMentions proves the owner reply never prints a raw
// @handle: a phone keeps its bare number and an opaque LID is only "anggota (LID)".
func TestOwnerFeedbackOmitsRawMentions(t *testing.T) {
	h := newExtraHarness(t)
	h.seedOwnerConfig([]string{"628111111111@s.whatsapp.net"}, nil)
	out := h.reply(ingest.Envelope{
		ChatJID: "c", Command: "addowner", SenderJID: "628111111111@s.whatsapp.net",
		MentionedJIDs: []string{"6281299998888@s.whatsapp.net", "555000111@lid"},
	})
	if strings.Contains(out, "@") {
		t.Fatalf("reply still prints a raw mention: %q", out)
	}
	if !strings.Contains(out, "6281299998888") {
		t.Fatalf("phone number missing from reply: %q", out)
	}
	if strings.Contains(out, "555000111") || !strings.Contains(out, "anggota (LID)") {
		t.Fatalf("raw LID leaked or not labelled: %q", out)
	}
}

// TestDelOwnerEnvHintOmitsRawHandle proves the env-owner refusal also avoids a
// raw @handle for an opaque LID target.
func TestDelOwnerEnvHintOmitsRawHandle(t *testing.T) {
	h := newExtraHarness(t)
	h.seedOwnerConfig([]string{"628111111111@s.whatsapp.net"}, []string{"555000111@lid"})
	_, err := h.call(ingest.Envelope{
		ChatJID: "c", Command: "delowner", SenderJID: "628111111111@s.whatsapp.net",
		MentionedJIDs: []string{"555000111@lid"},
	})
	hint := requireUsage(t, err)
	if strings.Contains(hint.Message, "@") || strings.Contains(hint.Message, "555000111") {
		t.Fatalf("env hint leaked raw identity: %q", hint.Message)
	}
}

func TestAddOwnerMissingTargetUsage(t *testing.T) {
	h := newExtraHarness(t)
	h.seedOwnerConfig([]string{"628111111111@s.whatsapp.net"}, nil)
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "addowner", SenderJID: "628111111111@s.whatsapp.net"})
	hint := requireUsage(t, err)
	for _, want := range []string{"*Cara Pakai*", "`.addowner @pengguna`", "`.addowner 628xxxxxxxxxx`"} {
		if !strings.Contains(hint.Message, want) {
			t.Fatalf("addowner usage missing %q: %q", want, hint.Message)
		}
	}
	if strings.Contains(hint.Message, "config.json") {
		t.Fatalf("addowner usage leaked configuration path: %q", hint.Message)
	}
}

func TestOwnerListKeysNeverDerivePhoneFromLID(t *testing.T) {
	if got := ownerListKey("123456789012345@lid"); got != "123456789012345@lid" {
		t.Fatalf("LID key = %q", got)
	}
	if got := ownerListKey("120363000000000001@g.us"); got != "" {
		t.Fatalf("group key = %q, want empty", got)
	}
	if got := ownerListKey("6281234567890:12@s.whatsapp.net"); got != "6281234567890@s.whatsapp.net" {
		t.Fatalf("device-suffix key = %q", got)
	}
}

// ── cost contract (v1 toolkit/credit/featureCosts.js:191-201) ──────────────
//
// v1 getCommandCreditCost resolves the TYPED trigger, never the canonical
// route: ZERO_COST_COMMANDS → 0, COMMAND_COSTS → its value, otherwise the
// fallback 1. A missing alias entry therefore costs 1 even when a sibling
// alias is free — this file registers no cost table of its own, so the
// existing credits.CommandCost lookup must produce exactly these numbers.
// A UsageError branch refunds in full regardless (dispatcher-owned), which is
// why a 1-cost command still costs the user nothing on bad input.
func TestOperatorExtraCostContract(t *testing.T) {
	cases := []struct {
		trigger string
		cost    int
		why     string
	}{
		// ZERO_COST_COMMANDS (v1 featureCosts.js:7,10).
		{"statistic", 0, "stats is zero-cost"},
		{"stats", 0, "stats alias is zero-cost"},
		{"cekapikey", 0, "cekapikey is zero-cost"},
		{"reloadevents", 0, "reloadevents is zero-cost"},
		{"offline", 0, "offline is zero-cost"},
		{"online", 0, "online is zero-cost"},
		{"getchid", 0, "getchid is zero-cost"},
		{"getchannelid", 0, "getchannelid alias is zero-cost"},
		{"getsaluranid", 0, "getsaluranid alias is zero-cost"},
		{"getidsaluran", 0, "getidsaluran alias is zero-cost"},
		// No table entry and not zero-cost ⇒ v1 fallback 1.
		{"getcmd", 1, "getcmd is NOT zero-cost (fallback 1)"},
		{"getevents", 1, "getevents alias falls back to 1"},
		{"addowner", 1, "addowner falls back to 1"},
		{"delowner", 1, "delowner falls back to 1"},
		{"addlinkgc", 1, "addlinkgc falls back to 1"},
		{"dellinkgc", 1, "dellinkgc falls back to 1"},
		{"listlinkgc", 1, "listlinkgc falls back to 1"},
		{"masuk", 1, "masuk falls back to 1"},
		{"join", 1, "join falls back to 1"},
		{"update", 1, "update falls back to 1"},
		{"reaction", 1, "reaction falls back to 1"},
		{"menureaction", 1, "menureaction falls back to 1"},
		{"reactionmenu", 1, "reactionmenu falls back to 1"},
		{"hextorgba", 1, "hextorgba falls back to 1"},
		{"rgbatohex", 1, "rgbatohex falls back to 1"},
		{"change", 1, "change falls back to 1"},
		{"rch", 1, "rch falls back to 1"},
		// New Go owner-only diagnostic (not a v1 feature): no cost-table entry,
		// so the fallback is 1. Owner bypass makes the real charge zero and
		// non-owners are denied before credit reserve.
		{"aidiag", 1, "aidiag (new Go owner-only diagnostic) has no table entry; fallback 1, owner bypass => no actual charge"},
		{"setpp", 1, "owner.js:1257 canonical; no cost entry in featureCosts.js:1-191, fallback 1 (:193-199)"},
	}
	for _, tc := range cases {
		if got := credits.CommandCost(tc.trigger).Cost; got != tc.cost {
			t.Errorf("CommandCost(%q).Cost = %d, want %d (%s)", tc.trigger, got, tc.cost, tc.why)
		}
	}
	// Every alias this file registers must be classified; an alias added later
	// without a cost decision fails here instead of silently costing 1.
	h := newExtraHarness(t)
	for _, route := range h.router.Routes() {
		for _, key := range append([]string{route.Spec.Name}, route.Spec.Aliases...) {
			found := false
			for _, tc := range cases {
				if tc.trigger == key {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("alias %q has no pinned cost expectation", key)
			}
		}
	}
}

// ── registration / alias contract ──────────────────────────────────────────

func TestOperatorExtraRouteAliases(t *testing.T) {
	h := newExtraHarness(t)
	for _, want := range []string{
		"cekapikey", "update", "reloadevents", "getcmd", "getevents",
		"addowner", "delowner",
		"statistic", "stats", "offline", "online",
		"addlinkgc", "dellinkgc", "listlinkgc", "masuk", "join",
		"reaction", "menureaction", "reactionmenu",
		"hextorgba", "rgbatohex", "change",
		"getchid", "getchannelid", "getsaluranid", "getidsaluran", "rch",
	} {
		if _, ok := h.router.Lookup(want); !ok {
			t.Errorf("alias/command %q not registered", want)
		}
	}
	// owner-only flags.
	for _, owner := range []string{
		"cekapikey", "update", "reloadevents", "getcmd", "addowner", "delowner",
		"offline", "online", "addlinkgc", "dellinkgc", "listlinkgc", "masuk", "join",
	} {
		r, _ := h.router.Lookup(owner)
		if !r.Spec.OwnerOnly {
			t.Errorf("%q must be OwnerOnly", owner)
		}
	}
}

// ── owner enforcement (authorization before transport) ─────────────────────

// TestOperatorExtraOwnerDeniedSideEffectZero proves every sensitive handler
// refuses a non-owner before touching a transport, and nothing reaches the
// newsletter fake.
func TestOperatorExtraOwnerDeniedSideEffectZero(t *testing.T) {
	h := newExtraHarness(t)
	env := ingest.Envelope{ChatJID: "c", Command: "update", SenderJID: "6281@s.whatsapp.net"}
	cc := &dispatch.CommandContext{Envelope: env, Reply: h.msgr}
	if hint := requireUsage(t, h.oe.updateCmd()(context.Background(), cc)); !strings.Contains(hint.Message, "khusus owner") {
		t.Fatalf("update non-owner hint = %q", hint.Message)
	}
	cc = &dispatch.CommandContext{Envelope: env, Reply: h.msgr}
	if hint := requireUsage(t, h.oe.reloadEventsCmd()(context.Background(), cc)); !strings.Contains(hint.Message, "khusus owner") {
		t.Fatalf("reloadevents non-owner hint = %q", hint.Message)
	}
	cc = &dispatch.CommandContext{Envelope: env, Reply: h.msgr}
	_ = requireUsage(t, h.oe.apiKeyCmd()(context.Background(), cc))
	cc = &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", RawArgs: "menu"}, Reply: h.msgr}
	_ = requireUsage(t, h.oe.getCmdCmd()(context.Background(), cc))
	if len(h.msgr.replies) != 0 {
		t.Fatalf("non-owner produced replies: %v", h.msgr.replies)
	}
	if h.msgr.news.reactCall != 0 || h.msgr.news.infoCode != "" {
		t.Fatal("non-owner reached the newsletter transport")
	}
}

// ── .update / .reloadevents honesty ────────────────────────────────────────

func TestUpdatePermanentlyDisabledNeverFetches(t *testing.T) {
	h := newExtraHarness(t)
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "update", RawArgs: "https://evil.example/pkg"})
	hint := requireUsage(t, err)
	if !strings.Contains(hint.Message, "dimatiin permanen") {
		t.Fatalf("update hint = %q", hint.Message)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("update must not reply on the usage path: %v", h.msgr.replies)
	}
}

func TestReloadEventsNoFakeReload(t *testing.T) {
	h := newExtraHarness(t)
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "reloadevents"})
	hint := requireUsage(t, err)
	if !strings.Contains(hint.Message, "hot-reload") || !strings.Contains(hint.Message, "restart") || strings.Contains(hint.Message, "success") {
		t.Fatalf("reloadevents hint = %q", hint.Message)
	}
}

// ── .cekapikey ─────────────────────────────────────────────────────────────

// TestApiKeyRedactedUsageReport: the reply carries canonical key-status metrics
// but never the key or provider names, and a typed key overrides the header key.
func TestApiKeyRedactedUsageReport(t *testing.T) {
	h := newExtraHarness(t)
	var seenPath, seenAuth string
	body := `{"data":{"id":"primary","valid":true,"enabled":true,"created_at":"2026-01-01T00:00:00Z",` +
		`"recorded_since":"2026-12-18T16:46:58Z","last_used_at":"2026-12-19T01:00:00Z",` +
		`"requests":{"total":12,"success":11,"failed":1,"success_rate":0.9167,"failure_rate":0.0833},` +
		`"capabilities":[{"capability":"search.web","requests":5,"success":4,"failed":1},` +
		`{"capability":"auth.key-status","requests":7,"success":7,"failed":0}],` +
		`"providers":[{"provider":"jere","attempts":3,"success":3,"failed":0}],` +
		`"rate_limit":{"client_per_minute":120,"profile_per_minute":10,"max_concurrent":64,"window_requests":12,"window_resets_at":"2026-12-19T01:01:00Z"}},` +
		`"meta":{"request_id":"req-leak","provider":"jere"}}`
	h.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		seenPath = r.URL.Path
		seenAuth = r.Header.Get("Authorization")
		return rhinAPIJSONResponse(r, http.StatusOK, body), nil
	}))
	out := h.reply(ingest.Envelope{ChatJID: "c", Command: "cekapikey", RawArgs: "typed-key"})
	if seenPath != "/v1/auth/key-status" || seenAuth != "Bearer typed-key" {
		t.Fatalf("key-status request path=%q auth=%q", seenPath, seenAuth)
	}
	for _, want := range []string{
		"*Status*: Aktif", "*Mulai dicatat*: 18 Desember 2026 · 23.46 WIB", "*Terakhir dipakai*: 19 Desember 2026 · 08.00 WIB",
		"*Total panggilan*: 12", "*Berhasil*: 11", "*Belum berhasil*: 1", "*Tingkat keberhasilan*: 91,7%",
		"*Per menit*: 120 panggilan", "*Profil per menit*: 10 panggilan", "*Bersamaan*: 64 panggilan",
		"*Auth key status*: 7 panggilan, 0 gagal", "*Search web*: 5 panggilan, 1 gagal",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report missing %q: %q", want, out)
		}
	}
	for _, leak := range []string{"synthetic-rhinapi-key", "typed-key", "primary", "jere", "req-leak", "provider"} {
		if strings.Contains(out, leak) {
			t.Errorf("report leaked %q: %q", leak, out)
		}
	}
}

// TestApiKeyFetchErrorPreservesCauseAndHidesKey: a transport failure keeps the
// wrapped cause (errors.Is) and neither the key nor the URL reaches the error.
func TestApiKeyFetchErrorPreservesCauseAndHidesKey(t *testing.T) {
	h := newExtraHarness(t)
	sentinel := errors.New("boom")
	h.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, sentinel
	}))
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "cekapikey"})
	requireNotUsage(t, err)
	if !errors.Is(err, sentinel) {
		t.Fatalf("cause not preserved: %v", err)
	}
	if strings.Contains(err.Error(), "synthetic-rhinapi-key") || strings.Contains(err.Error(), "key=") {
		t.Fatalf("error leaked the key: %v", err)
	}
}

// TestApiKeyCancelledContextPropagates: ctx cancellation is returned directly,
// not masked as a not-found usage.
func TestApiKeyCancelledContextPropagates(t *testing.T) {
	h := newExtraHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	route, _ := h.router.Lookup("cekapikey")
	cc := &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: "c", Command: "cekapikey"},
		IsOwner:  true, Reply: h.msgr,
	}
	if err := route.Spec.Handler(ctx, cc); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ctx err = %v, want context.Canceled", err)
	}
}

// TestApiKeyUnauthorizedAndUnconfiguredAreHonest: a rejected key is a usage
// hint, and a missing RhinAPI client never pretends to check anything.
func TestApiKeyUnauthorizedAndUnconfiguredAreHonest(t *testing.T) {
	h := newExtraHarness(t)
	if hint := requireUsage(t, h.oe.apiKeyCmd()(context.Background(), ownerCC(h, "cekapikey"))); !strings.Contains(hint.Message, "belum nyala") {
		t.Fatalf("unconfigured hint = %q", hint.Message)
	}
	h.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusUnauthorized, `{"error":{"code":"unauthorized","message":"bad key","retryable":false,"outcome_unknown":false},"meta":{"request_id":"req-unauth"}}`), nil
	}))
	hint := requireUsage(t, h.oe.apiKeyCmd()(context.Background(), ownerCC(h, "cekapikey")))
	if !strings.Contains(hint.Message, "ditolak") || strings.Contains(hint.Message, "bad key") {
		t.Fatalf("unauthorized hint = %q", hint.Message)
	}
}

func ownerCC(h *extraHarness, command string) *dispatch.CommandContext {
	return &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: "c", Command: command},
		IsOwner:  true, Reply: h.msgr,
	}
}

// ── .getcmd / .getevents ───────────────────────────────────────────────────

func TestGetCmdReturnsRegistryMetadata(t *testing.T) {
	h := newExtraHarness(t)
	out := h.reply(ingest.Envelope{ChatJID: "c", Command: "getevents", RawArgs: "statistic"})
	if !strings.Contains(out, "*Perintah*: `.statistic`") || !strings.Contains(out, "*Pengguna*: Semua orang") || strings.Contains(out, "registry") {
		t.Fatalf("getcmd output = %q", out)
	}
	if strings.Contains(out, "ev.on(") {
		t.Fatalf("must not dump v1 source: %q", out)
	}
	// A miss is a usage outcome, never a fake success.
	h.msgr.replies = nil
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "getcmd", RawArgs: "nope-not-real"})
	if hint := requireUsage(t, err); !strings.Contains(hint.Message, "ga ada nih. cek daftarnya lewat menu") {
		t.Fatalf("unknown getcmd hint = %q", hint.Message)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("unknown getcmd must not reply on the usage path: %v", h.msgr.replies)
	}
}

// ── .statistic / .stats ────────────────────────────────────────────────────

func TestStatsDeterministicMemoryNonEmpty(t *testing.T) {
	h := newExtraHarness(t)
	h.deps.StartedAt = time.Now().Add(-90 * time.Minute)
	out := h.reply(ingest.Envelope{ChatJID: "c", Command: "stats"})
	for _, want := range []string{"*Statistik Bot*", "*Prosesor*:", "*Tugas aktif*:", "*Lama aktif*:", "*Memori Proses*", "*Alokasi aktif*:", "*Ruang alokasi*:", "*Memori tumpukan*:", "*Total dari sistem*:", "*Pembersihan memori*:", "1 jam"} {
		if !strings.Contains(out, want) {
			t.Errorf("stats missing %q: %q", want, out)
		}
	}
	// No system secrets leak: no path/env values.
	for _, bad := range []string{"/opt/", "XTERM", "secret"} {
		if strings.Contains(out, bad) {
			t.Errorf("stats leaked %q", bad)
		}
	}
	if len(out) > 4000 {
		t.Fatalf("stats reply too large: %d bytes", len(out))
	}
}

func TestFormatStatBytes(t *testing.T) {
	cases := map[uint64]string{
		512:             "< 0,01 MB",
		2048:            "< 0,01 MB",
		5 * 1024 * 1024: "5,24 MB",
		3 << 30:         "3.221,23 MB",
	}
	for in, want := range cases {
		if got := formatStatBytes(in); got != want {
			t.Errorf("formatStatBytes(%d) = %q, want %q", in, got, want)
		}
	}
}

// ── .reaction family ───────────────────────────────────────────────────────

func TestReactionMenuStaticText(t *testing.T) {
	h := newExtraHarness(t)
	out := h.reply(ingest.Envelope{ChatJID: "c", Command: "reactionmenu"})
	if out != reactionMenuText {
		t.Fatalf("reaction menu mismatch:\n got %q\nwant %q", out, reactionMenuText)
	}
	for _, alias := range []string{"reaction", "menureaction"} {
		if got := h.reply(ingest.Envelope{ChatJID: "c", Command: alias}); got != reactionMenuText {
			t.Fatalf("%s menu mismatch", alias)
		}
	}
}

// ── hex conversions ────────────────────────────────────────────────────────

func TestHexToRgba(t *testing.T) {
	valid := map[string]string{
		"#ff5733":     "rgba(255, 87, 51, 1.00)",
		"ff5733":      "rgba(255, 87, 51, 1.00)",
		"#ff573380":   "rgba(255, 87, 51, 0.50)",
		"#FF5733":     "rgba(255, 87, 51, 1.00)",
		"XX#00ff00YY": "rgba(0, 255, 0, 1.00)", // noise stripped
	}
	for in, want := range valid {
		got, err := hexToRgba(in)
		if err != nil || got != want {
			t.Errorf("hexToRgba(%q) = %q,%v want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"#fff", "", "#ff5733aa00", "zzzz"} {
		if _, err := hexToRgba(bad); err == nil {
			t.Errorf("hexToRgba(%q) expected error", bad)
		}
	}
}

func TestRgbaToHex(t *testing.T) {
	valid := map[string]string{
		"rgba(255,87,51,1)":   "#ff5733",
		"rgba(255,87,51,0.5)": "#ff573380",
		"rgb(0,255,0)":        "#00ff00",
		"rgba(0, 0, 0, 1)":    "#000000",
	}
	for in, want := range valid {
		got, err := rgbaToHex(in)
		if err != nil || got != want {
			t.Errorf("rgbaToHex(%q) = %q,%v want %q", in, got, err, want)
		}
	}
	bad := []string{
		"255,87,51",       // no parens
		"rgba(300,0,0,1)", // out of range
		"rgba(1,2,3,9)",   // alpha out of range
		"rgba(1,2)",       // too few
		"rgba(a,b,c,1)",   // non-numeric
	}
	for _, in := range bad {
		if _, err := rgbaToHex(in); err == nil {
			t.Errorf("rgbaToHex(%q) expected error", in)
		}
	}
}

// TestHexColorRouteDispatch: the "rgb" substring routes to rgba→hex; a bare
// hex routes to hex→rgba. A missing arg is a usage error.
func TestHexColorRouteDispatch(t *testing.T) {
	h := newExtraHarness(t)
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "hextorgba"})
	_ = requireUsage(t, err)
	if got := h.reply(ingest.Envelope{ChatJID: "c", Command: "change", RawArgs: "#ff5733"}); got != "rgba(255, 87, 51, 1.00)" {
		t.Fatalf("change hex = %q", got)
	}
	if got := h.reply(ingest.Envelope{ChatJID: "c", Command: "rgbatohex", RawArgs: "rgba(255,87,51,1)"}); got != "#ff5733" {
		t.Fatalf("rgbatohex = %q", got)
	}
}

// ── .getchid family ────────────────────────────────────────────────────────

func TestParseChannelURLValidation(t *testing.T) {
	ok := []string{
		"https://whatsapp.com/channel/ABC123_-x",
		"https://www.whatsapp.com/channel/0029Abc/12345",
	}
	for _, in := range ok {
		if _, valid := parseChannelURL(in); !valid {
			t.Errorf("parseChannelURL(%q) rejected a valid link", in)
		}
	}
	bad := []string{
		"http://whatsapp.com/channel/abc",  // not https
		"https://evil.example/channel/abc", // wrong host
		"https://whatsapp.com.evil.io/channel/abc",
		"https://whatsapp.com/status/abc", // not a channel path
		"https://whatsapp.com/channel/",   // empty invite
	}
	for _, in := range bad {
		if _, valid := parseChannelURL(in); valid {
			t.Errorf("parseChannelURL(%q) accepted an invalid link", in)
		}
	}
}

func TestGetChidRendersInfo(t *testing.T) {
	h := newExtraHarness(t)
	out := h.reply(ingest.Envelope{
		ChatJID: "c", Command: "getchid",
		URLs: []string{"https://whatsapp.com/channel/ABC123"},
	})
	for _, want := range []string{"*ID*:", "Contoh", "Terverifikasi", "Pengikut", "inviteXYZ"} {
		if !strings.Contains(out, want) {
			t.Errorf("info missing %q: %q", want, out)
		}
	}
	if h.msgr.news.infoCode != "ABC123" {
		t.Fatalf("invite code = %q", h.msgr.news.infoCode)
	}
}

// TestRenderNewsletterInfoClampsWholeCard: a description already at the per-field
// ceiling plus the other lines must not exceed waTextCapRunes once assembled.
func TestRenderNewsletterInfoClampsWholeCard(t *testing.T) {
	info := NewsletterInfo{
		JID:         "120363000000000001@newsletter",
		Name:        "Contoh",
		Description: strings.Repeat("d", waTextCapRunes),
	}
	out := renderNewsletterInfo(info)
	if n := len([]rune(out)); n > waTextCapRunes {
		t.Fatalf("card runes = %d, want <= %d", n, waTextCapRunes)
	}
}

func TestGetChidMissingLinkUsage(t *testing.T) {
	h := newExtraHarness(t)
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "getsaluranid"})
	_ = requireUsage(t, err)
	if h.msgr.news.infoCode != "" {
		t.Fatal("no transport call on the usage path")
	}
}

func TestGetChidNoTransportTruthfulError(t *testing.T) {
	h := newExtraHarness(t)
	route, _ := h.router.Lookup("getchid")
	cc := &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: "c", Command: "getchid", URLs: []string{"https://whatsapp.com/channel/ABC"}},
		IsOwner:  true, Reply: &captureMessenger{},
	}
	hint := requireUsage(t, route.Spec.Handler(context.Background(), cc))
	if !strings.Contains(hint.Message, "belum siap") {
		t.Fatalf("no-transport hint = %q", hint.Message)
	}
}

// ── .rch ───────────────────────────────────────────────────────────────────

func TestRchReactsAndUsesNewsletterJID(t *testing.T) {
	h := newExtraHarness(t)
	out := h.reply(ingest.Envelope{
		ChatJID: "c", Command: "rch", RawArgs: "🔥 fire",
		URLs: []string{"https://whatsapp.com/channel/ABC123/456"},
	})
	if !strings.Contains(out, "udah react") || !strings.Contains(out, "🔥") {
		t.Fatalf("rch reply = %q", out)
	}
	if h.msgr.news.reactJID != "120363000000000001@newsletter" {
		t.Fatalf("react jid = %q", h.msgr.news.reactJID)
	}
	if h.msgr.news.reactID != 456 {
		t.Fatalf("react server id = %d", h.msgr.news.reactID)
	}
	if h.msgr.news.reactEmo != "🔥" {
		t.Fatalf("react emoji = %q", h.msgr.news.reactEmo)
	}
}

func TestRchNeedsMessageLinkAndEmoji(t *testing.T) {
	h := newExtraHarness(t)
	// missing message id segment
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "rch", RawArgs: "🔥", URLs: []string{"https://whatsapp.com/channel/ABC"}})
	_ = requireUsage(t, err)
	// non-numeric server id
	_, err = h.call(ingest.Envelope{ChatJID: "c", Command: "rch", RawArgs: "🔥", URLs: []string{"https://whatsapp.com/channel/ABC/notnum"}})
	_ = requireUsage(t, err)
	if h.msgr.news.reactCall != 0 {
		t.Fatal("no transport call on usage paths")
	}
}

func TestRchRejectsNonNewsletterJID(t *testing.T) {
	h := newExtraHarness(t)
	h.msgr.news.info = NewsletterInfo{JID: "12345@s.whatsapp.net"} // wrong namespace
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "rch", RawArgs: "🔥", URLs: []string{"https://whatsapp.com/channel/ABC/456"}})
	_ = requireUsage(t, err)
	if h.msgr.news.reactCall != 0 {
		t.Fatal("react must not run for a non-newsletter JID")
	}
}

func TestRchTransportErrorPreserved(t *testing.T) {
	h := newExtraHarness(t)
	sentinel := errors.New("reaction rejected")
	h.msgr.news.reactErr = sentinel
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "rch", RawArgs: "🔥", URLs: []string{"https://whatsapp.com/channel/ABC/456"}})
	requireNotUsage(t, err)
	if !errors.Is(err, sentinel) {
		t.Fatalf("transport cause not preserved: %v", err)
	}
}

// ── firstEmoji ─────────────────────────────────────────────────────────────

func TestFirstEmoji(t *testing.T) {
	if got := firstEmoji("fire 🔥 now"); got != "🔥" {
		t.Errorf("firstEmoji = %q", got)
	}
	if got := firstEmoji("no emoji here"); got != "" {
		t.Errorf("firstEmoji(plain) = %q", got)
	}
	if got := firstEmoji("❤️ halo"); got != "❤" {
		t.Errorf("firstEmoji(heart) = %q", got)
	}
}

// ── owner provenance / malformed identity review corrections ───────────────

// TestOwnerListTargetsSingleQuotedProvenance: with no mentions, only ONE quoted
// target is chosen (paired PN alt preferred, else the raw participant) - never
// PN + LID + arg simultaneously.
func TestOwnerListTargetsSingleQuotedProvenance(t *testing.T) {
	env := ingest.Envelope{
		QuotedParticipantAlt: "6281234567890@s.whatsapp.net",
		Quoted:               &ingest.QuotedMessage{Participant: "555000111@lid"},
		Args:                 []string{"6289999999999"},
	}
	got := ownerListTargets(env)
	if len(got) != 1 || got[0].Key != "6281234567890@s.whatsapp.net" {
		t.Fatalf("paired-PN provenance = %+v, want single PN alt", got)
	}
	// Without a phone alt, the raw quoted participant (opaque LID) is used alone.
	env2 := ingest.Envelope{
		Quoted: &ingest.QuotedMessage{Participant: "555000111@lid"},
		Args:   []string{"6289999999999"},
	}
	got2 := ownerListTargets(env2)
	if len(got2) != 1 || got2[0].Key != "555000111@lid" {
		t.Fatalf("raw-LID provenance = %+v, want single LID", got2)
	}
	// With neither, the typed phone number is the single target.
	got3 := ownerListTargets(ingest.Envelope{Args: []string{"6289999999999"}})
	if len(got3) != 1 || got3[0].Key != "6289999999999@s.whatsapp.net" {
		t.Fatalf("typed-phone provenance = %+v", got3)
	}
	// Explicit mentions may carry several (v1 isMention), still no digit-LID mixing.
	got4 := ownerListTargets(ingest.Envelope{
		MentionedJIDs: []string{"6281111111111@s.whatsapp.net", "555000222@lid"},
	})
	if len(got4) != 2 {
		t.Fatalf("mention provenance = %+v, want 2", got4)
	}
}

// TestOwnerListKeyRejectsMalformed: a mixed-letter phone, an unknown server and
// a separator-laden LID are rejected rather than digit-stripped into a different
// identity.
func TestOwnerListKeyRejectsMalformed(t *testing.T) {
	bad := []string{
		"62abc8123456789",      // mixed letters in a phone
		"123456789012345@g.us", // wrong server
		"12345@broadcast",      // wrong server
		"55 5000 111@lid",      // LID with separator junk
		"555@lid",              // too short to be meaningful but non-empty user is kept? -> accepted
	}
	// First four must reject; the last is a plain short LID and is accepted.
	for _, in := range bad[:4] {
		if got := ownerListKey(in); got != "" {
			t.Errorf("ownerListKey(%q) = %q, want empty", in, got)
		}
	}
	if got := ownerListKey("555@lid"); got != "555@lid" {
		t.Errorf("ownerListKey short LID = %q", got)
	}
}

// TestAddOwnerCapRefused: adding beyond the cap is refused, never silently cut.
func TestAddOwnerCapRefused(t *testing.T) {
	h := newExtraHarness(t)
	full := make([]string, 0, maxOwnerListEntries)
	for i := 0; i < maxOwnerListEntries; i++ {
		full = append(full, "6281"+strconv.Itoa(1000000000+i)+"@s.whatsapp.net")
	}
	h.seedOwnerConfig(full, nil)
	_, err := h.call(ingest.Envelope{
		ChatJID: "c", Command: "addowner", SenderJID: "6281@s.whatsapp.net",
		MentionedJIDs: []string{"6289999999999@s.whatsapp.net"},
	})
	if hint := requireUsage(t, err); !strings.Contains(hint.Message, "mentok") {
		t.Fatalf("cap hint = %q", hint.Message)
	}
	if len(h.deps.Config.Snapshot().Owner) != maxOwnerListEntries {
		t.Fatal("cap refusal must not mutate the list")
	}
}

// TestDelOwnerCountsEffectiveOwners: a file list holding only unmodeled junk
// plus one valid owner still counts as one EFFECTIVE owner, so removing it is
// the last-owner refusal (the junk is not an owner).
func TestDelOwnerCountsEffectiveOwners(t *testing.T) {
	h := newExtraHarness(t)
	h.seedOwnerConfig([]string{"weird@custom.server", "628222222222@s.whatsapp.net"}, nil)
	_, err := h.call(ingest.Envelope{
		ChatJID: "c", Command: "delowner", SenderJID: "628999999999@s.whatsapp.net",
		MentionedJIDs: []string{"628222222222@s.whatsapp.net"},
	})
	if hint := requireUsage(t, err); !strings.Contains(hint.Message, "owner terakhir") {
		t.Fatalf("effective-owner hint = %q", hint.Message)
	}
}

// ── .offline / .online ─────────────────────────────────────────────────────

func TestOfflineOnlineSetsAndClearsConfig(t *testing.T) {
	h := newExtraHarness(t)
	out := h.reply(ingest.Envelope{ChatJID: "c", Command: "offline", RawArgs: "istirahat sebentar"})
	if !strings.Contains(out, "*Offline*") || !strings.Contains(out, "istirahat sebentar") {
		t.Fatalf("offline reply = %q", out)
	}
	off := h.deps.Config.Snapshot().Cfg.Offline
	if off == nil || off.Reason != "istirahat sebentar" || off.Max != 10 || off.Time <= 0 {
		t.Fatalf("offline config = %+v", off)
	}
	if got := h.reply(ingest.Envelope{ChatJID: "c", Command: "online"}); !strings.Contains(got, "online") {
		t.Fatalf("online reply = %q", got)
	}
	if h.deps.Config.Snapshot().Cfg.Offline != nil {
		t.Fatal("online must clear cfg.offline")
	}
}

func TestOfflineReasonTooLongRefused(t *testing.T) {
	h := newExtraHarness(t)
	long := strings.Repeat("x", maxOfflineReasonBytes+1)
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "offline", RawArgs: long})
	if hint := requireUsage(t, err); !strings.Contains(hint.Message, "kepanjangan") {
		t.Fatalf("long-reason hint = %q", hint.Message)
	}
	if h.deps.Config.Snapshot().Cfg.Offline != nil {
		t.Fatal("refused offline must not write config")
	}
}

// ── .addlinkgc / .dellinkgc / .listlinkgc ──────────────────────────────────

func TestLinkGCAddDeleteList(t *testing.T) {
	h := newExtraHarness(t)
	out := h.reply(ingest.Envelope{ChatJID: "c", Command: "addlinkgc",
		URLs: []string{"https://chat.whatsapp.com/AAA111", "https://chat.whatsapp.com/AAA111"}})
	if !strings.Contains(out, "1 tautan grup") || strings.Contains(out, "AAA111") {
		t.Fatalf("addlinkgc reply = %q", out)
	}
	got := h.deps.Config.Snapshot().Cfg.GCURLs
	if len(got) != 1 || got[0] != "https://chat.whatsapp.com/AAA111" {
		t.Fatalf("gcurl = %v", got)
	}
	// list shows the link
	if _, err := h.call(ingest.Envelope{ChatJID: "c", Command: "listlinkgc"}); err != nil || len(h.msgr.sent) != 1 {
		t.Fatalf("listlinkgc: %v", err)
	}
	assertResultCTA(t, h.msgr.sent[0], "Buka Undangan", got[0])
	// delete removes it
	del := h.reply(ingest.Envelope{ChatJID: "c", Command: "dellinkgc",
		URLs: []string{"https://chat.whatsapp.com/AAA111"}})
	if !strings.Contains(del, "gua hapus") {
		t.Fatalf("dellinkgc reply = %q", del)
	}
	if len(h.deps.Config.Snapshot().Cfg.GCURLs) != 0 {
		t.Fatal("dellinkgc must remove the link")
	}
}

func TestLinkGCRejectsNonWhatsAppURL(t *testing.T) {
	h := newExtraHarness(t)
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "addlinkgc",
		URLs: []string{"https://evil.example/AAA111"}})
	if hint := requireUsage(t, err); !strings.Contains(hint.Message, "chat.whatsapp.com") {
		t.Fatalf("bad-link hint = %q", hint.Message)
	}
	if len(h.deps.Config.Snapshot().Cfg.GCURLs) != 0 {
		t.Fatal("rejected link must not be stored")
	}
}

func TestLinkGCDeleteMissingIsUsage(t *testing.T) {
	h := newExtraHarness(t)
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "dellinkgc",
		URLs: []string{"https://chat.whatsapp.com/NOPE"}})
	if hint := requireUsage(t, err); !strings.Contains(hint.Message, "ga ada") {
		t.Fatalf("missing-delete hint = %q", hint.Message)
	}
}

func TestLinkGCListEmpty(t *testing.T) {
	h := newExtraHarness(t)
	out := h.reply(ingest.Envelope{ChatJID: "c", Command: "listlinkgc"})
	if !strings.Contains(out, "belum ada link grup") {
		t.Fatalf("empty list = %q", out)
	}
}

// ── .masuk / .join ─────────────────────────────────────────────────────────

// fakeJoiner is an offline GroupJoiner on the GroupLister field.
type fakeJoiner struct {
	fakeLister // embed to also satisfy GroupLister
	code       string
	jid        string
	err        error
	calls      int
}

func (f *fakeJoiner) JoinGroupByInvite(_ context.Context, code string) (string, error) {
	f.calls++
	f.code = code
	return f.jid, f.err
}

func TestJoinGroupByInviteSeam(t *testing.T) {
	h := newExtraHarness(t)
	joiner := &fakeJoiner{jid: "120363000000000099@g.us"}
	h.deps.GroupLister = joiner
	out := h.reply(ingest.Envelope{ChatJID: "c", Command: "masuk",
		URLs: []string{"https://chat.whatsapp.com/INVITE123"}})
	if !strings.Contains(out, "undangan grupnya udah diterima ya.") {
		t.Fatalf("join reply = %q", out)
	}
	if joiner.calls != 1 || joiner.code != "INVITE123" {
		t.Fatalf("join calls=%d code=%q", joiner.calls, joiner.code)
	}
}

func TestJoinRejectsNonWhatsAppLink(t *testing.T) {
	h := newExtraHarness(t)
	joiner := &fakeJoiner{}
	h.deps.GroupLister = joiner
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "join",
		URLs: []string{"https://evil.example/x"}})
	_ = requireUsage(t, err)
	if joiner.calls != 0 {
		t.Fatal("invalid link must not reach the joiner")
	}
}

func TestJoinNoTransportTruthfulError(t *testing.T) {
	h := newExtraHarness(t)
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "masuk",
		URLs: []string{"https://chat.whatsapp.com/INVITE123"}})
	if hint := requireUsage(t, err); !strings.Contains(hint.Message, "belum siap") {
		t.Fatalf("no-joiner hint = %q", hint.Message)
	}
}

// ── .cekapikey redaction hardening ─────────────────────────────────────────

// TestApiKeyRedactsEscapedKeyAndBoundsCapabilities: a hostile service that
// echoes the owner-typed key through string fields, and returns more
// capabilities than the cap, cannot leak the key or blow up the reply.
func TestApiKeyRedactsEscapedKeyAndBoundsCapabilities(t *testing.T) {
	h := newExtraHarness(t)
	secret := "a b/c+d"
	caps := make([]string, 0, maxKeyCheckerFeatures+20)
	for i := 0; i < maxKeyCheckerFeatures+20; i++ {
		caps = append(caps, `{"capability":"feat`+strconv.Itoa(i)+`","requests":1,"success":1,"failed":0}`)
	}
	esc := url.QueryEscape(secret)
	body := `{"data":{"id":"` + secret + `","valid":true,"enabled":true,` +
		`"recorded_since":"` + esc + `","requests":{"total":1,"success":1,"failed":0},` +
		`"capabilities":[` + strings.Join(caps, ",") + `]},` +
		`"meta":{"request_id":"req-secret"}}`
	h.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK, body), nil
	}))
	out := h.reply(ingest.Envelope{ChatJID: "c", Command: "cekapikey", RawArgs: secret})
	if strings.Contains(out, secret) || strings.Contains(out, esc) {
		t.Fatalf("report leaked the key: %q", out)
	}
	if n := strings.Count(out, "\n- feat"); n > maxKeyCheckerFeatures {
		t.Fatalf("rendered %d feature rows, want <= %d", n, maxKeyCheckerFeatures)
	}
}

// TestApiKeyMalformedJSONGenericError: a payload with no usable metric is an
// empty-data usage reply, and no raw provider body reaches it.
func TestApiKeyMalformedJSONGenericError(t *testing.T) {
	h := newExtraHarness(t)
	h.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"limit":"not-a-number","echo":"k-secret"}}`), nil
	}))
	_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "cekapikey"})
	if err == nil || !strings.Contains(err.Error(), "kosong") {
		t.Fatalf("want empty-data usage error, got %v", err)
	}
	if strings.Contains(err.Error(), "k-secret") || strings.Contains(err.Error(), "echo") {
		t.Fatalf("error leaked provider body: %v", err)
	}
}

// ── hex NaN hardening ──────────────────────────────────────────────────────

func TestRgbaToHexRejectsNonFiniteAlpha(t *testing.T) {
	for _, in := range []string{"rgba(1,2,3,NaN)", "rgba(1,2,3,Inf)", "rgba(1,2,3,-Inf)"} {
		if _, err := rgbaToHex(in); err == nil {
			t.Errorf("rgbaToHex(%q) accepted a non-finite alpha", in)
		}
	}
}

// ── parseChannelURL hardening ──────────────────────────────────────────────

func TestParseChannelURLRejectsCredentialsPortsAndExtraSegments(t *testing.T) {
	bad := []string{
		"https://user:pass@whatsapp.com/channel/abc", // credentials
		"https://whatsapp.com:8443/channel/abc",      // explicit port
		"https://whatsapp.com/channel/a/b/c",         // 4 empty path segments (channel/a/b/c)
		"https://whatsapp.com/channel",               // no invite
	}
	for _, in := range bad {
		if _, ok := parseChannelURL(in); ok {
			t.Errorf("parseChannelURL(%q) accepted an unsafe link", in)
		}
	}
	// A query is discarded, never echoed.
	parts, ok := parseChannelURL("https://whatsapp.com/channel/abc012?x=secret")
	if !ok || parts[1] != "abc012" {
		t.Fatalf("query link = %v,%v", parts, ok)
	}
}

func TestApiKeyShowsDisabledStatus(t *testing.T) {
	h := newExtraHarness(t)
	h.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"id":"primary","valid":true,"enabled":false,"requests":{"total":0,"success":0,"failed":0},"rate_limit":{"client_per_minute":120,"profile_per_minute":10,"max_concurrent":64}}}`), nil
	}))
	out := h.reply(ingest.Envelope{ChatJID: "c", Command: "cekapikey"})
	if strings.Contains(out, "primary") {
		t.Fatalf("disabled report leaked key ID: %q", out)
	}
	for _, want := range []string{"*Status*: Nonaktif", "*Total panggilan*: 0", "*Per menit*: 120 panggilan"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %q", want, out)
		}
	}
}
