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

// giHarness wires the group family against a real temp store + frozen router.
type giHarness struct {
	t      *testing.T
	db     *store.DB
	router *dispatch.Router
	deps   *Deps
	msgr   *captureMessenger
	groups *fakeGroups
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
	h := &giHarness{t: t, db: db, msgr: &captureMessenger{}, groups: &fakeGroups{}}
	h.deps = &Deps{
		Credits:         credits.NewService(db),
		DB:              db,
		Config:          config.NewManager(cfgPath, loaded),
		GroupsTransport: h.groups,
		GroupLister:     &fakeLister{},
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

// TestOnGhostToggleRefused proves an unwired feature (v1 had it, v2 has no
// consumer) refuses rather than reporting a success nothing acts on.
func TestOnGhostToggleRefused(t *testing.T) {
	h := newGIHarness(t)
	out := h.reply("on", "antidelete")
	if !strings.Contains(out, "belum tersedia") {
		t.Fatalf("ghost toggle reply = %q, want a not-available notice", out)
	}
	feats, _ := h.db.GetGroupFeatures(context.Background(), groupJID)
	if feats.Antidelete {
		t.Fatal("refused feature must not be stored")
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
	if out := h.reply("schedule", "delete 22:00"); !strings.Contains(out, "success") {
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
	out := h.reply("schedule", "add B|tutup|22:00,Asia/Jakarta")
	if !strings.Contains(out, "sudah ada") {
		t.Fatalf("duplicate-time reply = %q", out)
	}
}

// ---------- .afk ----------

func TestAFKStoresAndValidates(t *testing.T) {
	h := newGIHarness(t)
	if out := h.reply("afk", "tidur dulu"); !strings.Contains(out, "AFK") {
		t.Fatalf("afk reply = %q", out)
	}
	e, ok, err := h.db.GetAFK(context.Background(), "628999000111@s.whatsapp.net")
	if err != nil || !ok || e.Reason != "tidur dulu" {
		t.Fatalf("afk not stored: %+v ok=%v err=%v", e, ok, err)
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

// asUsage reports whether err is (or wraps) a UsageError.
func asUsage(err error) bool {
	var ue *dispatch.UsageError
	return errors.As(err, &ue)
}
