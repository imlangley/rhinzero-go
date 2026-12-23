package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ephemeral"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

const (
	userJID  = "628111111111@s.whatsapp.net"
	ownerJID = "628999999999@s.whatsapp.net"
)

type captureMessenger struct {
	mu        sync.Mutex // concurrent-turn tests share one messenger
	replies   []string
	replyMeta [][3]string // chat, msgID, sender per ReplyText call
	revoked   [][3]string // chat, sender, msgID
	sent      []*waE2E.Message
}

func (f *captureMessenger) ReplyText(_ context.Context, chat, msgID, sender, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies = append(f.replies, text)
	f.replyMeta = append(f.replyMeta, [3]string{chat, msgID, sender})
	return nil
}

func (f *captureMessenger) React(context.Context, string, string, string) error { return nil }

func (f *captureMessenger) RevokeMessage(_ context.Context, chat, sender, msgID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked = append(f.revoked, [3]string{chat, sender, msgID})
	return nil
}

// Send captures a direct proto send (ContactsArrayMessage etc.).
func (f *captureMessenger) Send(_ context.Context, _ string, msg *waE2E.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, msg)
	return nil
}

// harness wires a real registry + router with all builtins against a real
// temp store and a real config file.
type harness struct {
	reg    *dispatch.Registry
	router *dispatch.Router
	db     *store.DB
	deps   *Deps
	msgr   *captureMessenger
	cfg    *config.Manager
	cfgDir string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "app-data.sqlite")})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	cfgPath := filepath.Join(dir, "config.json")
	fc := &config.FileConfig{BotName: "TestBot"}
	if err := config.SaveFileAtomic(cfgPath, fc); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	loaded, _, err := config.LoadFileWithRecovery(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	mgr := config.NewManager(cfgPath, loaded)

	h := &harness{
		reg:    dispatch.NewRegistry(),
		db:     db,
		msgr:   &captureMessenger{},
		cfg:    mgr,
		cfgDir: dir,
		deps: &Deps{
			Credits:   credits.NewService(db),
			DB:        db,
			Config:    mgr,
			StartedAt: time.Now().Add(-90 * time.Minute),
		},
	}
	if err := Register(h.reg, h.deps); err != nil {
		t.Fatalf("register builtins: %v", err)
	}
	h.router = h.reg.Freeze()
	h.deps.Router = h.router
	return h
}

func (h *harness) run(t *testing.T, msgID, sender, cmd string, args ...string) *dispatch.CommandContext {
	t.Helper()
	env := ingest.Envelope{
		MessageID: msgID, ChatJID: userJID, SenderJID: sender,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: cmd, RawArgs: strings.Join(args, " "), Args: args,
	}
	route, ok := h.router.Lookup(env.Command)
	if !ok {
		t.Fatalf("command %q not registered", cmd)
	}
	cc := &dispatch.CommandContext{
		Envelope: env,
		Timer:    observability.StartTiming(env.Command, observability.ChatDM),
		IsOwner:  strings.HasPrefix(sender, "628999"),
		Reply:    h.msgr,
	}
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatalf("handler %s: %v", cmd, err)
	}
	return cc
}

func (h *harness) reply(t *testing.T, msgID, sender, cmd string, args ...string) string {
	t.Helper()
	h.run(t, msgID, sender, cmd, args...)
	if len(h.msgr.replies) == 0 {
		t.Fatalf("command %q produced no reply", cmd)
	}
	return h.msgr.replies[len(h.msgr.replies)-1]
}

// ---------- registration ----------

func TestBuiltinRegistrationNoCollisions(t *testing.T) {
	h := newHarness(t)
	for _, want := range []string{"menu", "about", "profile", "pricing", "affinity", "set", "d"} {
		if _, ok := h.router.Lookup(want); !ok {
			t.Fatalf("%q missing from router", want)
		}
	}
	for _, alias := range []string{"m", "help", "limit", "credit", "del", "delete", "plan", "tier", "whoami", "prof", "saldo"} {
		if _, ok := h.router.Lookup(alias); !ok {
			t.Fatalf("alias %q missing from router", alias)
		}
	}
}

// ---------- .menu ----------

func TestMenuRendersCategoriesAndFilter(t *testing.T) {
	h := newHarness(t)
	full := h.reply(t, "m1", userJID, "menu")
	if !strings.Contains(full, "TestBot") || !strings.Contains(full, "Umum") || strings.Contains(full, "Owner —") {
		t.Fatalf("menu missing header/categories:\n%s", full)
	}
	if !strings.Contains(full, "perintah") || !strings.Contains(full, "· ") {
		t.Fatalf("menu missing command count:\n%s", full)
	}
	filtered := h.reply(t, "m2", ownerJID, "menu", "owner")
	if !strings.Contains(strings.ToLower(filtered), "owner") || strings.Contains(filtered, "Umum —") {
		t.Fatalf("category filter broken:\n%s", filtered)
	}
	bad := h.reply(t, "m3", userJID, "menu", "nope")
	if !strings.Contains(bad, "ga nemu kategori") {
		t.Fatalf("unknown category feedback missing:\n%s", bad)
	}
}

// ---------- .about ----------

func TestAboutIdentityAndUptime(t *testing.T) {
	h := newHarness(t)
	out := h.reply(t, "a1", userJID, "about")
	for _, want := range []string{"TestBot", "*Lama aktif*", "*Waktu respons*", "1 jam 30 menit"} {
		if !strings.Contains(out, want) {
			t.Fatalf("about missing %q:\n%s", want, out)
		}
	}
}

// ---------- .profile ----------

func TestProfileDMShowsBalance(t *testing.T) {
	h := newHarness(t)
	if _, err := h.db.GetOrCreateProfile(context.Background(), userJID, "Tester"); err != nil {
		t.Fatal(err)
	}
	for range 7 {
		if err := h.db.RecordAITurn(context.Background(), userJID, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.db.AddCredits(context.Background(), userJID, 123); err != nil {
		t.Fatal(err)
	}
	out := h.reply(t, "p1", userJID, "profile")
	for _, want := range []string{"*Profil Pengguna*", "Free", "*Isi ulang*: 123", "WIB", "*Nama*: Tester", "*Total chat*: 7", "*Jenis chat*: Pribadi"} {
		if !strings.Contains(out, want) {
			t.Fatalf("profile missing %q:\n%s", want, out)
		}
	}
}

func TestProfileGroupRedactsBalance(t *testing.T) {
	h := newHarness(t)
	if _, err := h.db.GetOrCreateProfile(context.Background(), userJID, "Tester"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.AddCredits(context.Background(), userJID, 500); err != nil {
		t.Fatal(err)
	}
	env := ingest.Envelope{
		MessageID: "p2", ChatJID: "1203630212223333@g.us", SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, IsGroup: true,
		Command: "profile",
	}
	route, _ := h.router.Lookup("profile")
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("profile", observability.ChatGroup), Reply: h.msgr}
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatal(err)
	}
	out := h.msgr.replies[len(h.msgr.replies)-1]
	if strings.Contains(out, "Isi ulang") || strings.Contains(out, "Total sisa") || strings.Contains(out, "Paket") || strings.Contains(out, "Kredit") {
		t.Fatalf("group profile leaked paid data:\n%s", out)
	}
	if !strings.Contains(out, "Kedekatan") {
		t.Fatalf("group profile dropped public affinity:\n%s", out)
	}
	for _, want := range []string{"*Nama*: Tester", "*Total chat*: 0", "*Jenis chat*: Grup"} {
		if !strings.Contains(out, want) {
			t.Fatalf("group profile missing public field %q:\n%s", want, out)
		}
	}
}

func TestProfileOwnerShowsSoulbound(t *testing.T) {
	h := newHarness(t)
	out := h.reply(t, "p3", ownerJID, "profile")
	if !strings.Contains(out, "*Status*: Pemilik bot") || !strings.Contains(out, "*Kedekatan*: Soulbound (Owner)") || !strings.Contains(out, "*Pemilik terverifikasi*:") {
		t.Fatalf("owner profile missing soulbound:\n%s", out)
	}
}

func TestProfileAliasesDispatchSameCard(t *testing.T) {
	h := newHarness(t)
	for i, alias := range []string{"profile", "whoami", "prof", "saldo"} {
		out := h.reply(t, fmt.Sprintf("pa%d", i), userJID, alias)
		if !strings.Contains(out, "*Profil Pengguna*") || !strings.Contains(out, "6281****11") {
			t.Fatalf("alias %q card = %q", alias, out)
		}
	}
}

func TestProfileOwnerTargetByMentionAndPhone(t *testing.T) {
	cases := []struct {
		name string
		env  ingest.Envelope
	}{
		{"mention", ingest.Envelope{MentionedJIDs: []string{userJID}}},
		{"phone", ingest.Envelope{Args: []string{"08111111111"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if _, err := h.db.GetOrCreateProfile(context.Background(), userJID, "Target"); err != nil {
				t.Fatal(err)
			}
			if err := h.db.AddCredits(context.Background(), userJID, 321); err != nil {
				t.Fatal(err)
			}
			env := tc.env
			env.MessageID = "pot1"
			env.ChatJID, env.SenderJID = ownerJID, ownerJID
			env.Timestamp, env.Kind, env.Command = time.Now(), ingest.KindMessage, "profile"
			route, _ := h.router.Lookup("profile")
			cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("profile", observability.ChatDM), IsOwner: true, Reply: h.msgr}
			if err := route.Spec.Handler(context.Background(), cc); err != nil {
				t.Fatal(err)
			}
			out := h.msgr.replies[len(h.msgr.replies)-1]
			if !strings.Contains(out, "6281****11") || !strings.Contains(out, "*Nama*: Target") || !strings.Contains(out, "*Isi ulang*: 321") {
				t.Fatalf("owner target card = %q", out)
			}
			if strings.Contains(out, "*Status*: Pemilik bot") {
				t.Fatalf("non-owner target rendered as owner:\n%s", out)
			}
		})
	}
}

func TestProfileNonOwnerPinnedToSelf(t *testing.T) {
	h := newHarness(t)
	if _, err := h.db.GetOrCreateProfile(context.Background(), userJID, "Self"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.AddCredits(context.Background(), userJID, 7); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.GetOrCreateProfile(context.Background(), ownerJID, "Owner"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.AddCredits(context.Background(), ownerJID, 999); err != nil {
		t.Fatal(err)
	}
	env := ingest.Envelope{
		MessageID: "pno1", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Command: "profile",
		MentionedJIDs: []string{ownerJID}, Args: []string{ownerJID},
	}
	route, _ := h.router.Lookup("profile")
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("profile", observability.ChatDM), Reply: h.msgr}
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatal(err)
	}
	out := h.msgr.replies[len(h.msgr.replies)-1]
	if !strings.Contains(out, "6281****11") || !strings.Contains(out, "*Nama*: Self") || !strings.Contains(out, "*Isi ulang*: 7") {
		t.Fatalf("self-pinned card = %q", out)
	}
	if strings.Contains(out, "999") || strings.Contains(out, "628999999999") {
		t.Fatalf("non-owner leaked owner target:\n%s", out)
	}
}

func TestProfileGroupOwnerTargetStaysRedacted(t *testing.T) {
	h := newHarness(t)
	if _, err := h.db.GetOrCreateProfile(context.Background(), userJID, "Target"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.AddCredits(context.Background(), userJID, 500); err != nil {
		t.Fatal(err)
	}
	env := ingest.Envelope{
		MessageID: "pgt1", ChatJID: "1203630212223333@g.us", SenderJID: ownerJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, IsGroup: true, Command: "profile",
		MentionedJIDs: []string{userJID}, Args: []string{"08111111111"},
	}
	route, _ := h.router.Lookup("profile")
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("profile", observability.ChatGroup), IsOwner: true, Reply: h.msgr}
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatal(err)
	}
	out := h.msgr.replies[len(h.msgr.replies)-1]
	for _, leak := range []string{"Isi ulang", "Total sisa", "Paket", "Kredit", "628111111111"} {
		if strings.Contains(out, leak) {
			t.Fatalf("group profile leaked %q:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "*Status*: Pemilik bot") || !strings.Contains(out, "*Kedekatan*: Soulbound (Owner)") {
		t.Fatalf("group profile dropped public fields:\n%s", out)
	}
}

// ---------- .pricing / .affinity ----------

func TestPricingListsPlansAndTopups(t *testing.T) {
	h := newHarness(t)
	out := h.reply(t, "pr1", userJID, "pricing")
	for _, want := range []string{"Free", "Lite", "*VIP*: Rp75.000 · 5.000 kredit harian", "Mini", "*Sultan*: Rp100.000 · 9.000 kredit permanen", "Kredit isi ulang tidak kedaluwarsa saat kuota diperbarui."} {
		if !strings.Contains(out, want) {
			t.Fatalf("pricing missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(strings.ToLower(out), "owner") {
		t.Fatalf("pricing must not sell the owner plan:\n%s", out)
	}
}

func TestAffinityLadderAndSoulboundNote(t *testing.T) {
	h := newHarness(t)
	out := h.reply(t, "af1", userJID, "affinity")
	for _, want := range []string{"Stranger", "Inseparable", "Soulbound", "khusus owner"} {
		if !strings.Contains(out, want) {
			t.Fatalf("affinity missing %q:\n%s", want, out)
		}
	}
}

// ---------- .set ----------

func TestSetShowsOverview(t *testing.T) {
	h := newHarness(t)
	out := h.reply(t, "s1", ownerJID, "set")
	for _, want := range []string{"Indikator mengetik", "Baca chat pribadi", "Pesan sementara"} {
		if !strings.Contains(out, want) {
			t.Fatalf("set overview missing %q:\n%s", want, out)
		}
	}
}

func TestSetTogglePersists(t *testing.T) {
	h := newHarness(t)
	if out := h.reply(t, "s2", ownerJID, "set", "autotyping", "on"); !strings.Contains(out, "*Indikator mengetik*: Aktif") {
		t.Fatalf("toggle reply = %q", out)
	}
	if got := h.cfg.Snapshot().Cfg.AutoTyping; !got {
		t.Fatal("cfg.public not updated in memory")
	}
	// Persistence check: a fresh load must see the new value.
	loaded, _, err := config.LoadFileWithRecovery(filepath.Join(h.cfgDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Cfg.AutoTyping {
		t.Fatal("cfg.public not persisted")
	}

	if out := h.reply(t, "s3", ownerJID, "set", "autotyping", "off"); !strings.Contains(out, "*Indikator mengetik*: Nonaktif") {
		t.Fatalf("toggle-off reply = %q", out)
	}
	if h.cfg.Snapshot().Cfg.AutoTyping {
		t.Fatal("cfg.public not turned off")
	}
}

func TestSetEphemeralScopes(t *testing.T) {
	h := newHarness(t)
	cases := []struct {
		arg       string
		g, p, all int
	}{
		{"on", 86400, 86400, 86400},
		{"off", 0, 0, 0},
		{"group-on", 86400, 0, 0},
		{"group-off", 0, 0, 0},
		{"priv-on", 0, 86400, 0},
		{"priv-off", 0, 0, 0},
	}
	for _, tc := range cases {
		// reset state between cases
		if err := h.cfg.Update(func(fc *config.FileConfig) error {
			fc.Cfg.Ephemeral, fc.Cfg.EphemeralGroup, fc.Cfg.EphemeralPrivate = 0, 0, 0
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if out := h.reply(t, "e-"+tc.arg, ownerJID, "set", "ephemeral", tc.arg); !strings.Contains(out, "disimpan") {
			t.Fatalf("ephemeral %s reply = %q", tc.arg, out)
		}
		c := &h.cfg.Snapshot().Cfg
		if c.Ephemeral != tc.all || c.EphemeralGroup != tc.g || c.EphemeralPrivate != tc.p {
			t.Fatalf("ephemeral %s: got (all=%d g=%d p=%d), want (all=%d g=%d p=%d)",
				tc.arg, c.Ephemeral, c.EphemeralGroup, c.EphemeralPrivate, tc.all, tc.g, tc.p)
		}
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{Args: []string{"ephemeral", "banana"}}, Reply: h.msgr}
	usage := requireUsage(t, h.deps.set()(context.Background(), cc))
	for _, want := range []string{"*Cara Pakai*", "`set ephemeral on`", "`set ephemeral group-off`", "`set ephemeral priv-on`"} {
		if !strings.Contains(usage.Message, want) {
			t.Fatalf("bad ephemeral arg hint missing %q: %q", want, usage.Message)
		}
	}
}

// TestSetEphemeralFiresToggle proves the wired `.set ephemeral` handler calls
// the toggled-out WhatsApp surface with the scope the owner asked for, after
// the config write succeeds. nil EphemeralToggle keeps the config-only path.
func TestSetEphemeralFiresToggle(t *testing.T) {
	h := newHarness(t)
	var gotScope []string
	h.deps.EphemeralToggle = func(_ context.Context, states ephemeral.ScopeStates, scope ephemeral.Scope, enabled bool) error {
		gotScope = append(gotScope, fmt.Sprintf("%s:%v:%d/%d/%d", scope, enabled, states.All, states.Group, states.Private))
		return nil
	}
	if out := h.reply(t, "eph-wire-1", ownerJID, "set", "ephemeral", "group-on"); !strings.Contains(out, "Diperbarui") {
		t.Fatalf("group-on reply = %q", out)
	}
	if out := h.reply(t, "eph-wire-2", ownerJID, "set", "ephemeral", "priv-off"); !strings.Contains(out, "Diperbarui") {
		t.Fatalf("priv-off reply = %q", out)
	}
	if len(gotScope) != 2 ||
		gotScope[0] != "group:true:-1/1/-1" ||
		gotScope[1] != "private:false:-1/1/-1" {
		t.Fatalf("toggle calls = %v, want group:true and private:false with tri-state snapshots", gotScope)
	}

	// A toggle failure must fail the command (the owner must see it).
	h.deps.EphemeralToggle = func(context.Context, ephemeral.ScopeStates, ephemeral.Scope, bool) error {
		return errors.New("socket down")
	}
	env := ingest.Envelope{
		MessageID: "eph-wire-3", ChatJID: userJID, SenderJID: ownerJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: "set", Args: []string{"ephemeral", "on"},
	}
	route, _ := h.router.Lookup("set")
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("set", observability.ChatDM), Reply: h.msgr}
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatal(err)
	}
	if got := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(got, "belum berhasil") {
		t.Fatalf("toggle failure must be disclosed: %q", got)
	}
}

// TestMenuSendsInteractiveList proves .menu with an InteractiveSender sends
// the pre-built list message through it (v1 native single-select list), and
// falls back to text when the sender is absent.
func TestMenuSendsInteractiveList(t *testing.T) {
	h := newHarness(t)
	var sent *waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = msg
		return nil
	})
	h.run(t, "menu-i1", ownerJID, "menu")
	if sent == nil {
		t.Fatal("menu with InteractiveSender did not send the interactive message")
	}
	// NativeFlowMenu uses InteractiveMessage (not bare ListMessage — the fix
	// for err-479 in LID-addressed groups; others.js:441-449 parity).
	im := menuInteractive(sent)
	if im == nil {
		t.Fatalf("sent interactive message carries no wrapped InteractiveMessage: %+v", sent)
	}
	nf := im.GetNativeFlowMessage()
	if nf == nil {
		t.Fatal("expected NativeFlowMessage")
	}
	if len(nf.GetButtons()) != 4 || nf.GetButtons()[0].GetName() != "single_select" || nf.GetButtons()[1].GetName() != "single_select" || nf.GetButtons()[2].GetName() != "quick_reply" || nf.GetButtons()[3].GetName() != "quick_reply" {
		t.Fatalf("native_flow buttons = %+v, want companion + sections + owner + all-menu quick replies", nf.GetButtons())
	}
	var params struct {
		Title    string `json:"title"`
		Sections []struct {
			Rows []struct {
				ID string `json:"id"`
			} `json:"rows"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(menuSectionsButton(t, sent).GetButtonParamsJSON()), &params); err != nil {
		t.Fatalf("buttonParamsJSON: %v", err)
	}
	if params.Title != "Semua Menu" {
		t.Fatalf("params title = %q, want Semua Menu", params.Title)
	}
	rowCount := 0
	for _, s := range params.Sections {
		rowCount += len(s.Rows)
	}
	if rowCount == 0 {
		t.Fatal("interactive list has zero rows")
	}
	// First row id must be a runnable command (ingest feeds it back as
	// "<cmd>" → the row itself cycles the menu/router contract).
	if got := params.Sections[0].Rows[0].ID; !strings.HasPrefix(got, ".") {
		t.Fatalf("first row id = %q, want a .command string", got)
	}

	// Category filter bypasses the interactive path (focused text view).
	h2 := newHarness(t)
	if out := h2.reply(t, "menu-i2", ownerJID, "menu", "umum"); !strings.Contains(out, "menu") {
		t.Fatalf("filtered .menu fell back to text: %q", out)
	}
	// No sender: text fallback (existing parity).
	h3 := newHarness(t)
	if out := h3.reply(t, "menu-i3", ownerJID, "menu"); !strings.Contains(out, "perintah") {
		t.Fatalf("text fallback .menu = %q", out)
	}
}

// TestMenuFallbackOnlyOnDefinitiveReject pins the F4 gate: a definitive server
// reject (whatsmeow.ErrServerReturnedError, e.g. 479) falls back to the text
// menu, while an ambiguous failure (timeout / no ACK) stays SILENT so an
// accepted-but-unacked send is never double-delivered.
func TestMenuFallbackOnlyOnDefinitiveReject(t *testing.T) {
	// Definitive reject ⇒ text fallback.
	h := newHarness(t)
	h.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
		return fmt.Errorf("wa adapter: send interactive: %w 479", whatsmeow.ErrServerReturnedError)
	})
	if out := h.reply(t, "menu-fb-reject", ownerJID, "menu"); !strings.Contains(out, "perintah") {
		t.Fatalf("definitive reject should fall back to text, got %q", out)
	}

	// Ambiguous error (deadline) ⇒ no text fallback (no reply at all), and the
	// cause is returned instead of being swallowed as a successful no-op.
	h2 := newHarness(t)
	called := false
	h2.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
		called = true
		return context.DeadlineExceeded
	})
	route, _ := h2.router.Lookup("menu")
	cc := &dispatch.CommandContext{
		Envelope: uxEnvelope("menu"), IsOwner: true, Reply: h2.msgr,
		Timer: observability.StartTiming("menu", observability.ChatDM),
	}
	if err := route.Spec.Handler(context.Background(), cc); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ambiguous send error = %v, want deadline", err)
	}
	if !called {
		t.Fatal("interactive sender was never called")
	}
	if len(h2.msgr.replies) != 0 {
		t.Fatalf("ambiguous send must not double-deliver, got replies %v", h2.msgr.replies)
	}
}

type interactiveSenderFunc func(ctx context.Context, chatJID string, msg *waE2E.Message) error

func (f interactiveSenderFunc) SendInteractive(ctx context.Context, chatJID string, msg *waE2E.Message) error {
	return f(ctx, chatJID, msg)
}

func TestSetIsOwnerOnly(t *testing.T) {
	h := newHarness(t)
	route, ok := h.router.Lookup("set")
	if !ok || !route.Spec.OwnerOnly {
		t.Fatal(".set must be OwnerOnly")
	}
}

// ---------- .d ----------

func TestDelRevokesQuotedBotMessage(t *testing.T) {
	h := newHarness(t)
	h.deps.BotJID = ownerJID
	env := ingest.Envelope{
		MessageID: "del1", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Command: "d",
		Quoted: &ingest.QuotedMessage{StanzaID: "quoted-1", Participant: ownerJID},
	}
	route, _ := h.router.Lookup("d")
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("d", observability.ChatDM), Reply: h.msgr}
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatal(err)
	}
	if len(h.msgr.revoked) != 1 || h.msgr.revoked[0][2] != "quoted-1" {
		t.Fatalf("revokes = %v, want quoted-1", h.msgr.revoked)
	}
}

func TestDelWithoutQuotePrompts(t *testing.T) {
	h := newHarness(t)
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: userJID, SenderJID: userJID}, Reply: h.msgr}
	out := requireUsage(t, h.deps.del()(context.Background(), cc)).Message
	if !strings.Contains(out, "balas pesan bot") {
		t.Fatalf("del without quote reply = %q", out)
	}
	if len(h.msgr.revoked) != 0 {
		t.Fatal("del without quote must not revoke")
	}
}
