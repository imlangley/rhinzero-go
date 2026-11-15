package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ephemeral"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

const (
	userJID  = "628111111111@s.whatsapp.net"
	ownerJID = "628999999999@s.whatsapp.net"
)

type captureMessenger struct {
	replies   []string
	replyMeta [][3]string // chat, msgID, sender per ReplyText call
	revoked   [][3]string // chat, sender, msgID
}

func (f *captureMessenger) ReplyText(_ context.Context, chat, msgID, sender, text string) error {
	f.replies = append(f.replies, text)
	f.replyMeta = append(f.replyMeta, [3]string{chat, msgID, sender})
	return nil
}

func (f *captureMessenger) React(context.Context, string, string, string) error { return nil }

func (f *captureMessenger) RevokeMessage(_ context.Context, chat, sender, msgID string) error {
	f.revoked = append(f.revoked, [3]string{chat, sender, msgID})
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
	for _, alias := range []string{"m", "help", "limit", "credit", "del", "delete", "plan", "tier"} {
		if _, ok := h.router.Lookup(alias); !ok {
			t.Fatalf("alias %q missing from router", alias)
		}
	}
}

// ---------- .menu ----------

func TestMenuRendersCategoriesAndFilter(t *testing.T) {
	h := newHarness(t)
	full := h.reply(t, "m1", userJID, "menu")
	if !strings.Contains(full, "TestBot") || !strings.Contains(full, "UMUM") || !strings.Contains(full, "OWNER") {
		t.Fatalf("menu missing header/categories:\n%s", full)
	}
	if !strings.Contains(full, "7 perintah") {
		t.Fatalf("menu missing command count:\n%s", full)
	}
	filtered := h.reply(t, "m2", userJID, "menu", "owner")
	if !strings.Contains(filtered, "OWNER") || strings.Contains(filtered, "UMUM") {
		t.Fatalf("category filter broken:\n%s", filtered)
	}
	bad := h.reply(t, "m3", userJID, "menu", "nope")
	if !strings.Contains(bad, "ga ada") {
		t.Fatalf("unknown category feedback missing:\n%s", bad)
	}
}

// ---------- .about ----------

func TestAboutIdentityAndUptime(t *testing.T) {
	h := newHarness(t)
	out := h.reply(t, "a1", userJID, "about")
	for _, want := range []string{"TestBot", "Uptime", "Latensi", "1h 30m"} {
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
	if err := h.db.AddCredits(context.Background(), userJID, 123); err != nil {
		t.Fatal(err)
	}
	out := h.reply(t, "p1", userJID, "profile")
	for _, want := range []string{"STATUS", "Free", "Topup: 123", "WIB"} {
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
	if strings.Contains(out, "Topup") || strings.Contains(out, "Total sisa") || strings.Contains(out, "Plan") {
		t.Fatalf("group profile leaked paid data:\n%s", out)
	}
	if !strings.Contains(out, "Affinity") {
		t.Fatalf("group profile dropped public affinity:\n%s", out)
	}
}

func TestProfileOwnerShowsSoulbound(t *testing.T) {
	h := newHarness(t)
	out := h.reply(t, "p3", ownerJID, "profile")
	if !strings.Contains(out, "Owner") || !strings.Contains(out, "Soulbound") {
		t.Fatalf("owner profile missing soulbound:\n%s", out)
	}
}

// ---------- .pricing / .affinity ----------

func TestPricingListsPlansAndTopups(t *testing.T) {
	h := newHarness(t)
	out := h.reply(t, "pr1", userJID, "pricing")
	for _, want := range []string{"Free", "Lite", "VIP", "Mini", "Sultan", "ga ikut reset"} {
		if !strings.Contains(out, want) {
			t.Fatalf("pricing missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Owner —") {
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
	for _, want := range []string{"public", "autotyping", "ephemeral", "linkpreview"} {
		if !strings.Contains(out, want) {
			t.Fatalf("set overview missing %q:\n%s", want, out)
		}
	}
}

func TestSetTogglePersists(t *testing.T) {
	h := newHarness(t)
	if out := h.reply(t, "s2", ownerJID, "set", "public", "on"); !strings.Contains(out, "On") {
		t.Fatalf("toggle reply = %q", out)
	}
	if got := h.cfg.Snapshot().Cfg.Public; !got {
		t.Fatal("cfg.public not updated in memory")
	}
	// Persistence check: a fresh load must see the new value.
	loaded, _, err := config.LoadFileWithRecovery(filepath.Join(h.cfgDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Cfg.Public {
		t.Fatal("cfg.public not persisted")
	}

	if out := h.reply(t, "s3", ownerJID, "set", "public", "off"); !strings.Contains(out, "Off") {
		t.Fatalf("toggle-off reply = %q", out)
	}
	if h.cfg.Snapshot().Cfg.Public {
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
		if out := h.reply(t, "e-"+tc.arg, ownerJID, "set", "ephemeral", tc.arg); !strings.Contains(out, "✅") {
			t.Fatalf("ephemeral %s reply = %q", tc.arg, out)
		}
		c := &h.cfg.Snapshot().Cfg
		if c.Ephemeral != tc.all || c.EphemeralGroup != tc.g || c.EphemeralPrivate != tc.p {
			t.Fatalf("ephemeral %s: got (all=%d g=%d p=%d), want (all=%d g=%d p=%d)",
				tc.arg, c.Ephemeral, c.EphemeralGroup, c.EphemeralPrivate, tc.all, tc.g, tc.p)
		}
	}
	if out := h.reply(t, "e-bad", ownerJID, "set", "ephemeral", "banana"); !strings.Contains(out, "pemakaian") {
		t.Fatalf("bad ephemeral arg reply = %q", out)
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
	if out := h.reply(t, "eph-wire-1", ownerJID, "set", "ephemeral", "group-on"); !strings.Contains(out, "✅") {
		t.Fatalf("group-on reply = %q", out)
	}
	if out := h.reply(t, "eph-wire-2", ownerJID, "set", "ephemeral", "priv-off"); !strings.Contains(out, "✅") {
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
	if err := route.Spec.Handler(context.Background(), cc); err == nil || !strings.Contains(err.Error(), "socket down") {
		t.Fatalf("failed toggle error = %v, want the wrapped toggle failure", err)
	}
}

// TestMenuSendsInteractiveList proves .menu with an InteractiveSender sends a
// native-flow single_select list (viewOnceMessage → interactiveMessage →
// nativeFlowMessage), that every decoded row id maps to a registered command,
// that the row count equals the command count, and that a native-flow selection
// round-trips back through ingest as the selected action id. It also keeps the
// text fallback paths.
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
	im := sent.GetViewOnceMessage().GetMessage().GetInteractiveMessage()
	if im == nil {
		t.Fatalf("sent message is not a native-flow interactive message: %+v", sent)
	}
	buttons := im.GetNativeFlowMessage().GetButtons()
	if len(buttons) != 1 || buttons[0].GetName() != "single_select" {
		t.Fatalf("native-flow buttons = %+v, want one single_select", buttons)
	}

	var bp struct {
		Title    string `json:"title"`
		Sections []struct {
			Title string `json:"title"`
			Rows  []struct {
				Title string `json:"title"`
				ID    string `json:"id"`
			} `json:"rows"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(buttons[0].GetButtonParamsJSON()), &bp); err != nil {
		t.Fatalf("decode menu buttonParamsJSON: %v", err)
	}
	total := 0
	seen := make(map[string]bool)
	for _, sec := range bp.Sections {
		for _, row := range sec.Rows {
			total++
			if !strings.HasPrefix(row.ID, ".") || row.Title != row.ID || seen[row.ID] {
				t.Fatalf("menu row must be a unique runnable command: %+v", row)
			}
			seen[row.ID] = true
			name := strings.TrimPrefix(row.ID, ".")
			if _, ok := h.router.Lookup(name); !ok {
				t.Fatalf("row id %q maps to no registered command", row.ID)
			}
		}
	}
	if total == 0 {
		t.Fatal("menu native-flow list has zero rows")
	}
	if total != h.router.Len() {
		t.Fatalf("menu rows = %d, want one per registered command (%d)", total, h.router.Len())
	}

	// Native-flow selection round-trip: the tapped row id feeds back through
	// ingest as the action id (existing "id"/"selected_row_id" support).
	firstID := bp.Sections[0].Rows[0].ID
	params, err := json.Marshal(map[string]string{"id": firstID})
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	resp := &waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
		InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
			NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
				ParamsJSON: proto.String(string(params)),
			},
		},
	}}
	if _, got := ingest.ExtractText(resp); got != firstID {
		t.Fatalf("native-flow selection id = %q, want %q", got, firstID)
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
	env := ingest.Envelope{
		MessageID: "del1", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Command: "d",
		Quoted: &ingest.QuotedMessage{StanzaID: "quoted-1", Participant: userJID},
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
	out := h.reply(t, "del2", userJID, "del")
	if !strings.Contains(out, "reply") {
		t.Fatalf("del without quote reply = %q", out)
	}
	if len(h.msgr.revoked) != 0 {
		t.Fatal("del without quote must not revoke")
	}
}
