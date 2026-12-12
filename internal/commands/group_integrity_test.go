// group_integrity_test.go — command-layer integrity for the group family:
// `.on/.off` pairing + no-ghost-toggle refusal, `.schedule` add/list/delete
// persistence, `.afk` validation, and `.setwelcome`. Real store + frozen router;
// no WhatsApp socket.
package commands

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

const groupJID = "120363021212121212@g.us"

// giGroups adds the GroupInspector half the on/off handler resolves live
// (liveGroupAdmin); the route is no longer AdminOnly at the spec level.
type giGroups struct {
	*fakeGroups
	admin bool
}

func (g *giGroups) IsGroupAdmin(context.Context, string, string) (bool, bool, error) {
	return g.admin, true, nil
}

func (g *giGroups) IsCommandBanned(context.Context, string, string) (bool, error) {
	return false, nil
}

// giHarness wires the group family against a real temp store + frozen router.
type giHarness struct {
	t      *testing.T
	db     *store.DB
	router *dispatch.Router
	deps   *Deps
	msgr   *captureMessenger
	groups *giGroups
	lister *fakeLister
}

func newGIHarness(t *testing.T) *giHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "gi.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	cfgPath := filepath.Join(dir, "config.json")
	if err := config.SaveFileAtomic(cfgPath, &config.FileConfig{BotName: "GI"}); err != nil {
		t.Fatalf("cfg: %v", err)
	}
	loaded, _, err := config.LoadFileWithRecovery(cfgPath)
	if err != nil {
		t.Fatalf("load cfg: %v", err)
	}
	h := &giHarness{t: t, db: db, msgr: &captureMessenger{}, groups: &giGroups{fakeGroups: &fakeGroups{}, admin: true}}
	h.lister = &fakeLister{}
	h.deps = &Deps{
		Credits:         credits.NewService(db),
		DB:              db,
		Config:          config.NewManager(cfgPath, loaded),
		GroupsTransport: h.groups,
		GroupLister:     h.lister,
	}
	reg := dispatch.NewRegistry()
	if err := registerGroupCommands(reg, h.deps); err != nil {
		t.Fatalf("register group: %v", err)
	}
	h.router = reg.Freeze()
	h.deps.Router = h.router
	return h
}

func (h *giHarness) call(cmd, rawArgs string) (*dispatch.CommandContext, error) {
	h.t.Helper()
	env := ingest.Envelope{
		MessageID: "gi-" + cmd + "-" + rawArgs, ChatJID: groupJID, SenderJID: "628999000111@s.whatsapp.net",
		Timestamp: time.Now(), Kind: ingest.KindMessage, IsGroup: true,
		Prefix: ".", Command: cmd, RawArgs: rawArgs, Args: strings.Fields(rawArgs),
	}
	return h.callEnv(env)
}

// callEnv runs one command with a caller-built envelope (lets a test supply the
// ingest-populated URLs/MentionedJIDs fields the handlers read).
func (h *giHarness) callEnv(env ingest.Envelope) (*dispatch.CommandContext, error) {
	h.t.Helper()
	env.Prefix, env.Kind, env.Timestamp = ".", ingest.KindMessage, time.Now()
	if env.MessageID == "" {
		env.MessageID = "gi-" + env.Command
	}
	route, ok := h.router.Lookup(env.Command)
	if !ok {
		h.t.Fatalf("command %q not registered", env.Command)
	}
	cc := &dispatch.CommandContext{Envelope: env, Reply: h.msgr}
	return cc, route.Spec.Handler(context.Background(), cc)
}

// reply runs the command and returns its last reply text (failing on error).
func (h *giHarness) reply(cmd, rawArgs string) string {
	h.t.Helper()
	h.msgr.replies = nil
	if _, err := h.call(cmd, rawArgs); err != nil {
		h.t.Fatalf("%s %q: %v", cmd, rawArgs, err)
	}
	if len(h.msgr.replies) == 0 {
		h.t.Fatalf("%s %q produced no reply", cmd, rawArgs)
	}
	return h.msgr.replies[len(h.msgr.replies)-1]
}

// ---------- .on / .off ----------

// TestOnWelcomePairsLeave proves `.on welcome` also enables leave (v1
// group.js:575-581) and `.off welcome` leaves the leave flag alone.
func TestOnWelcomePairsLeave(t *testing.T) {
	h := newGIHarness(t)
	h.reply("on", "welcome")
	feats, err := h.db.GetGroupFeatures(context.Background(), groupJID)
	if err != nil {
		t.Fatalf("get features: %v", err)
	}
	if !feats.Welcome || !groups.FeatureEnabled(feats, "leave") {
		t.Fatalf("welcome on should pair leave on: %+v", feats)
	}
	// The legacy scalar the welcomer reads must be in lockstep.
	gs, err := h.db.GetGroupSettings(context.Background(), groupJID)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if !gs.WelcomeEnabled {
		t.Fatal("welcome_enabled scalar not synced by .on welcome")
	}
	h.reply("off", "welcome")
	feats, _ = h.db.GetGroupFeatures(context.Background(), groupJID)
	if feats.Welcome {
		t.Fatal("welcome should be off")
	}
	if !groups.FeatureEnabled(feats, "leave") {
		t.Fatal(".off welcome must leave the leave flag untouched")
	}
}

// TestOnRejectsUnknown proves an unknown feature token is refused, and that
// every shipped feature is now wired (no ghost toggles can claim false success).
func TestOnRejectsUnknown(t *testing.T) {
	h := newGIHarness(t)
	if _, err := h.call("on", "not-a-real-feature"); err == nil {
		t.Fatal("unknown feature must be refused")
	} else if _, ok := err.(*dispatch.UsageError); !ok {
		t.Fatalf("unknown feature error = %T, want *dispatch.UsageError", err)
	}
	for _, f := range groups.FeatureActions {
		if !f.Wired {
			t.Fatalf("feature %q is not wired; add a consumer or it is a ghost toggle", f.Name)
		}
	}
}

// TestOnWiredFeatureToggles proves the newly-wired features (autosticker,
// autodownload, antitagsw, antidelete) persist a real switch — only valid now
// that each has a runtime consumer, so `.on` no longer reports a ghost success.
func TestOnWiredFeatureToggles(t *testing.T) {
	for _, token := range []string{"autosticker", "autodownload", "antitagsw", "antidelete", "ai_interactive", "ai"} {
		t.Run(token, func(t *testing.T) {
			h := newGIHarness(t)
			out := h.reply("on", token)
			if strings.Contains(out, "belum tersedia") {
				t.Fatalf(".on %s refused despite a consumer: %q", token, out)
			}
			feats, err := h.db.GetGroupFeatures(context.Background(), groupJID)
			if err != nil {
				t.Fatalf("get features: %v", err)
			}
			if !groups.FeatureEnabled(feats, token) {
				t.Fatalf(".on %s did not persist: %+v", token, feats)
			}
			h.reply("off", token)
			feats, _ = h.db.GetGroupFeatures(context.Background(), groupJID)
			if groups.FeatureEnabled(feats, token) {
				t.Fatalf(".off %s did not persist: %+v", token, feats)
			}
		})
	}
}

// TestOnUnknownIsUsage proves an unknown token lists the options.
func TestOnUnknownIsUsage(t *testing.T) {
	h := newGIHarness(t)
	_, err := h.call("on", "bogus")
	if err == nil || !asUsage(err) {
		t.Fatalf("unknown feature err = %v, want UsageError", err)
	}
}

// TestOnOffIdempotentNotice proves the already-on/off wording.
func TestOnOffIdempotentNotice(t *testing.T) {
	h := newGIHarness(t)
	h.reply("on", "mute")
	if out := h.reply("on", "mute"); !strings.Contains(out, "sudah aktif") {
		t.Fatalf("double-on reply = %q", out)
	}
	h.reply("off", "mute")
	if out := h.reply("off", "mute"); !strings.Contains(out, "sudah non-aktif") {
		t.Fatalf("double-off reply = %q", out)
	}
}

// callDM runs one command in a private chat (IsGroup=false, chat = sender).
func (h *giHarness) callDM(cmd, rawArgs, sender string) (*dispatch.CommandContext, error) {
	h.t.Helper()
	return h.callEnv(ingest.Envelope{
		MessageID: "dm-" + cmd + "-" + rawArgs, ChatJID: sender, SenderJID: sender,
		Kind: ingest.KindMessage, IsGroup: false,
		Prefix: ".", Command: cmd, RawArgs: rawArgs, Args: strings.Fields(rawArgs),
	})
}

// TestOnAIPrivatePerUser proves `.on/.off ai` in a DM writes only the sender's
// own profile override, is independent per user, and refuses every non-AI token
// in a private chat.
func TestOnAIPrivatePerUser(t *testing.T) {
	h := newGIHarness(t)
	ctx := context.Background()
	const alice, bob = "628111111111@s.whatsapp.net", "628222222222@s.whatsapp.net"

	// Unset: inherits config (reported as no stored override).
	if _, set, err := h.db.GetAIInteractiveOverride(ctx, alice); err != nil || set {
		t.Fatalf("alice unset = set:%v err:%v", set, err)
	}
	// Non-AI token in DM is refused with usage, nothing is written.
	if _, err := h.callDM("on", "welcome", alice); err == nil {
		t.Fatal("DM .on welcome must be refused")
	} else if _, ok := err.(*dispatch.UsageError); !ok {
		t.Fatalf("DM non-ai error = %T, want UsageError", err)
	}
	if _, err := h.db.GetProfile(ctx, alice); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("DM non-ai must not create a profile, err=%v", err)
	}

	// Alice turns AI on for herself only.
	h.msgr.replies = nil
	if _, err := h.callDM("on", "ai", alice); err != nil {
		t.Fatalf("dm .on ai: %v", err)
	}
	if v, set, err := h.db.GetAIInteractiveOverride(ctx, alice); err != nil || !set || !v {
		t.Fatalf("alice = %v,%v,%v; want true,true,nil", v, set, err)
	}
	if _, set, err := h.db.GetAIInteractiveOverride(ctx, bob); err != nil || set {
		t.Fatalf("bob must stay unset, got set:%v err:%v", set, err)
	}
	// Legacy alias works in DM too.
	if _, err := h.callDM("off", "ai_interactive", alice); err != nil {
		t.Fatalf("dm .off ai_interactive: %v", err)
	}
	if v, set, err := h.db.GetAIInteractiveOverride(ctx, alice); err != nil || !set || v {
		t.Fatalf("alice off = %v,%v,%v; want false,true,nil", v, set, err)
	}
}

// TestOnAIGroupAdminGate proves group `.on ai` still requires a live-verified
// group admin and writes the group's feature document, not any user profile.
func TestOnAIGroupAdminGate(t *testing.T) {
	h := newGIHarness(t)
	ctx := context.Background()

	// Non-admin is refused and persists nothing.
	h.groups.admin = false
	out := func() string {
		h.msgr.replies = nil
		if _, err := h.call("on", "ai"); err != nil {
			t.Fatalf("on ai: %v", err)
		}
		return h.msgr.replies[len(h.msgr.replies)-1]
	}()
	if !strings.Contains(out, "khusus admin") {
		t.Fatalf("non-admin reply = %q, want admin refusal", out)
	}
	feats, err := h.db.GetGroupFeatures(ctx, groupJID)
	if err != nil {
		t.Fatal(err)
	}
	if feats.AIInteractive != nil {
		t.Fatalf("non-admin must not write the group toggle: %+v", feats)
	}

	// Admin persists the group override; no profile row is touched.
	h.groups.admin = true
	h.reply("on", "ai")
	feats, _ = h.db.GetGroupFeatures(ctx, groupJID)
	if !groups.FeatureEnabled(feats, "ai") {
		t.Fatalf(".on ai must persist the group AI toggle: %+v", feats)
	}
	if _, err := h.db.GetProfile(ctx, "[REDACTED]"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("group .on ai must not create a user profile, err=%v", err)
	}
	h.reply("off", "ai")
	feats, _ = h.db.GetGroupFeatures(ctx, groupJID)
	if groups.FeatureEnabled(feats, "ai") {
		t.Fatal(".off ai must clear the group AI toggle")
	}
}

// ---------- .schedule ----------

// TestScheduleAddListDeletePersists proves add → list → delete round-trips
// through the store (v1 kept them in memory; v2 persists).
func TestScheduleAddListDeletePersists(t *testing.T) {
	h := newGIHarness(t)
	out := h.reply("schedule", "add Hai semua|tutup|22:00,Asia/Jakarta")
	if !strings.Contains(out, "success") && !strings.Contains(out, "jam") {
		t.Fatalf("add reply = %q", out)
	}
	rows, err := h.db.ListGroupSchedules(context.Background(), groupJID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("persisted rows = %d err=%v, want 1", len(rows), err)
	}
	if rows[0].Action != "close" || rows[0].TimeHHMM != "22:00" || rows[0].Kind != "daily" {
		t.Fatalf("row = %+v", rows[0])
	}
	if rows[0].NextRunAt <= time.Now().UnixMilli() {
		t.Fatalf("next_run_at not in the future: %d", rows[0].NextRunAt)
	}
	if out := h.reply("schedule", "list"); !strings.Contains(out, "22:00") {
		t.Fatalf("list reply = %q", out)
	}
	if out := h.reply("schedule", "delete 22:00"); !strings.Contains(out, "jadwal dihapus") {
		t.Fatalf("delete reply = %q", out)
	}
	if rows, _ := h.db.ListGroupSchedules(context.Background(), groupJID); len(rows) != 0 {
		t.Fatalf("schedule not deleted: %d rows", len(rows))
	}
}

// TestScheduleAddRejectsBadInput proves zone/time/action validation.
func TestScheduleAddRejectsBadInput(t *testing.T) {
	h := newGIHarness(t)
	cases := []string{
		"add Hai|tutup|22:00",              // no zone
		"add Hai|tutup|22:00,Nowhere",      // invalid zone
		"add Hai|tutup|25:00,Asia/Jakarta", // invalid time
		"add Hai|bogus|22:00,Asia/Jakarta", // invalid action
	}
	for _, c := range cases {
		if _, err := h.call("schedule", c); err == nil {
			t.Fatalf("schedule %q should be rejected", c)
		}
	}
}

// TestScheduleDuplicateTimeRejected proves the v1 duplicate-time guard.
func TestScheduleDuplicateTimeRejected(t *testing.T) {
	h := newGIHarness(t)
	_ = h.reply("schedule", "add A|tutup|22:00,Asia/Jakarta")
	if _, err := h.call("schedule", "add B|tutup|22:00,Asia/Jakarta"); !asUsage(err) {
		t.Fatalf("duplicate-time err = %v, want UsageError", err)
	}
}

func TestOpenCloseSchedulesWeeklyAndDefaultToday(t *testing.T) {
	for _, tc := range []struct {
		args string
		want int
	}{{"22:30", 1}, {"22:30 senin-jumat", 5}, {"22:30 all", 7}} {
		t.Run(tc.args, func(t *testing.T) {
			h := newGIHarness(t)
			if _, err := h.call("closetime", tc.args); err != nil {
				t.Fatal(err)
			}
			rows, err := h.db.ListGroupSchedules(context.Background(), groupJID)
			if err != nil || len(rows) != tc.want {
				t.Fatalf("rows=%d err=%v want %d", len(rows), err, tc.want)
			}
			for _, row := range rows {
				if row.Kind != "weekly" || row.Action != "close" || row.TimeHHMM != "22:30" {
					t.Fatalf("row=%+v", row)
				}
			}
			if tc.args == "22:30 senin-jumat" {
				if out := h.reply("schedule", "info"); !strings.Contains(out, "Senin") || !strings.Contains(out, "22:30") {
					t.Fatalf("weekly schedule info = %q", out)
				}
				if out := h.reply("schedule", "list"); !strings.Contains(out, "Tidak ada jadwal") {
					t.Fatalf("message schedule list = %q", out)
				}
			}
		})
	}
	if _, ok := scheduledWeekdays([]string{"funday"}, time.Now()); ok {
		t.Fatal("invalid weekday accepted")
	}
}

func TestWeeklyScheduleDeleteByDayAndAction(t *testing.T) {
	h := newGIHarness(t)
	if _, err := h.call("closetime", "22:30 senin"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.call("opentime", "08:00 senin"); err != nil {
		t.Fatal(err)
	}
	if out := h.reply("schedule", "delete senin close"); !strings.Contains(out, "1 jadwal") {
		t.Fatalf("delete reply=%q", out)
	}
	rows, err := h.db.ListGroupSchedules(context.Background(), groupJID)
	if err != nil || len(rows) != 1 || rows[0].Action != "open" {
		t.Fatalf("remaining=%+v err=%v", rows, err)
	}
}

func TestScheduleDeleteTimeKeepsWeeklyOpenClose(t *testing.T) {
	h := newGIHarness(t)
	if _, err := h.call("closetime", "22:00 senin"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.call("schedule", "add Hai|tutup|22:00,Asia/Jakarta"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.call("schedule", "delete 22:00"); err != nil {
		t.Fatal(err)
	}
	rows, err := h.db.ListGroupSchedules(context.Background(), groupJID)
	if err != nil || len(rows) != 1 || rows[0].Kind != "weekly" {
		t.Fatalf("remaining=%+v err=%v", rows, err)
	}
}

// ---------- .afk ----------

func TestAFKStoresAndValidates(t *testing.T) {
	h := newGIHarness(t)
	h.msgr.replies = nil
	if _, err := h.call("afk", "tidur dulu"); err != nil {
		t.Fatalf("afk: %v", err)
	}
	e, ok, err := h.db.GetAFK(context.Background(), "628999000111@s.whatsapp.net")
	if err != nil || !ok || e.Reason != "tidur dulu" {
		t.Fatalf("afk not stored: %+v ok=%v err=%v", e, ok, err)
	}
	if !strings.Contains(h.lister.sentText, "Sekarang *AFK!*") {
		t.Fatalf("afk notice = %q", h.lister.sentText)
	}
	// The URL check reads ingest-populated URLs (v1 reads cht.urls), so supply
	// the extracted URL explicitly — a raw-text link alone is not enough.
	env := ingest.Envelope{
		ChatJID: groupJID, SenderJID: "628999000111@s.whatsapp.net", IsGroup: true, Command: "afk",
		RawArgs: "cek https://spam.example/x", Args: []string{"cek", "https://spam.example/x"},
		URLs: []string{"https://spam.example/x"},
	}
	if _, err := h.callEnv(env); err == nil {
		t.Fatal("afk with an extracted URL must be rejected")
	}
}

// TestAFKSetNativeMentionNameAndWIB proves the notice carries the readable
// PushName, a native mention whose token matches the canonical JID, and the
// Waktu line in WIB (not the server's UTC clock).
func TestAFKSetNativeMentionNameAndWIB(t *testing.T) {
	h := newGIHarness(t)
	env := ingest.Envelope{
		MessageID: "afk-name", ChatJID: groupJID, IsGroup: true,
		SenderJID: "628999000111@s.whatsapp.net", PushName: "  Budi\nSantoso ",
		Command: "afk", RawArgs: "istirahat",
	}
	if _, err := h.callEnv(env); err != nil {
		t.Fatalf("afk: %v", err)
	}
	if len(h.lister.sentMentions) != 1 || h.lister.sentMentions[0] != "628999000111@s.whatsapp.net" {
		t.Fatalf("mentions = %v, want the canonical sender", h.lister.sentMentions)
	}
	out := h.lister.sentText
	if !strings.Contains(out, "Budi Santoso (@628999000111)") {
		t.Fatalf("readable name/handle missing: %q", out)
	}
	if !strings.Contains(out, "- Waktu: ") || !strings.Contains(out, " WIB") {
		t.Fatalf("WIB label missing: %q", out)
	}
	assertJakartaStamp(t, out)
}

// TestAFKSetMentionUsesGroupWireAddress proves a device suffix is stripped and
// a LID-addressed group mentions the original LID (paired PN stays private).
func TestAFKSetMentionUsesGroupWireAddress(t *testing.T) {
	h := newGIHarness(t)
	env := ingest.Envelope{
		MessageID: "afk-dev", ChatJID: groupJID, IsGroup: true,
		SenderJID: "628999000111@s.whatsapp.net", SenderAddress: "628999000111:7@s.whatsapp.net",
		Command: "afk", RawArgs: "x",
	}
	if _, err := h.callEnv(env); err != nil {
		t.Fatalf("afk device: %v", err)
	}
	if len(h.lister.sentMentions) != 1 || h.lister.sentMentions[0] != "628999000111@s.whatsapp.net" {
		t.Fatalf("device mention = %v", h.lister.sentMentions)
	}
	if !strings.Contains(h.lister.sentText, "@628999000111") || strings.Contains(h.lister.sentText, ":7") {
		t.Fatalf("device suffix leaked into text: %q", h.lister.sentText)
	}

	h.lister.sentMentions, h.lister.sentText = nil, ""
	env = ingest.Envelope{
		MessageID: "afk-lid", ChatJID: groupJID, IsGroup: true,
		SenderJID: "628999000111@s.whatsapp.net", SenderAddress: "abc123@lid",
		Command: "afk", RawArgs: "x",
	}
	if _, err := h.callEnv(env); err != nil {
		t.Fatalf("afk lid: %v", err)
	}
	if len(h.lister.sentMentions) != 1 || h.lister.sentMentions[0] != "abc123@lid" {
		t.Fatalf("lid mention = %v", h.lister.sentMentions)
	}
	if !strings.Contains(h.lister.sentText, "@abc123") || strings.Contains(h.lister.sentText, "628999000111") {
		t.Fatalf("LID group must not echo the paired PN: %q", h.lister.sentText)
	}
}

// TestAFKSetPlainFallbackHasNoFakeHandle proves that without a mention surface
// the fallback shows the readable name and never a masked/fake @digits handle.
func TestAFKSetPlainFallbackHasNoFakeHandle(t *testing.T) {
	deps, _, msgr := newGroupTestDeps(t)
	deps.GroupLister = nil
	env := ingest.Envelope{
		MessageID: "afk-plain", ChatJID: "1203@g.us", SenderJID: "628999000111@s.whatsapp.net",
		IsGroup: true, Command: "afk", RawArgs: "x", PushName: "Budi",
	}
	cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
	if err := deps.afkCmd()(context.Background(), cc); err != nil {
		t.Fatalf("afk fallback: %v", err)
	}
	out := msgr.replies[len(msgr.replies)-1]
	if !strings.Contains(out, "Budi Sekarang *AFK!*") {
		t.Fatalf("plain fallback = %q", out)
	}
	if strings.Contains(out, "@") || strings.Contains(out, "****") {
		t.Fatalf("fallback leaked a fake/masked handle: %q", out)
	}
}

// assertJakartaStamp parses the Waktu line and requires it within two minutes
// of the current Jakarta wall clock.
func assertJakartaStamp(t *testing.T, out string) {
	t.Helper()
	const marker = "- Waktu: "
	i := strings.Index(out, marker)
	if i < 0 || len(out) < i+len(marker)+19 {
		t.Fatalf("no timestamp in %q", out)
	}
	stamp := out[i+len(marker) : i+len(marker)+19]
	loc := groups.LocationForTimeZone(store.DefaultGroupTimeZone)
	got, err := time.ParseInLocation("2006-01-02 15:04:05", stamp, loc)
	if err != nil {
		t.Fatalf("parse %q: %v", stamp, err)
	}
	if diff := time.Since(got); diff < -2*time.Minute || diff > 2*time.Minute {
		t.Fatalf("Waktu %q is %.0fs off the Jakarta clock", stamp, diff.Seconds())
	}
}

// asUsage reports whether err is (or wraps) a UsageError.
func asUsage(err error) bool {
	var ue *dispatch.UsageError
	return errors.As(err, &ue)
}
