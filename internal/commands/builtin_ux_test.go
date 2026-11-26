package commands

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/wa/ephemeral"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

func invokeUX(t *testing.T, h *harness, env ingest.Envelope, owner bool) error {
	t.Helper()
	route, ok := h.router.Lookup(env.Command)
	if !ok {
		t.Fatalf("route %q missing", env.Command)
	}
	err := route.Spec.Handler(context.Background(), &dispatch.CommandContext{Envelope: env, IsOwner: owner, Timer: observability.StartTiming(env.Command, observability.ChatDM), Reply: h.msgr})
	var usage *dispatch.UsageError
	if errors.As(err, &usage) {
		if usage.Message != "" {
			return h.msgr.ReplyText(context.Background(), env.ChatJID, env.MessageID, env.SenderJID, usage.Message)
		}
		return nil
	}
	return err
}

func uxEnvelope(command string, args ...string) ingest.Envelope {
	return ingest.Envelope{MessageID: "ux", ChatJID: userJID, SenderJID: ownerJID, Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: "!", Command: command, Args: args}
}

func TestMenuTextPrecedesInteractiveAndSurvivesSendFailure(t *testing.T) {
	for _, sendErr := range []error{nil, context.DeadlineExceeded} {
		h := newHarness(t)
		h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
			if len(h.msgr.replies) != 1 || !strings.Contains(h.msgr.replies[0], "perintah") {
				t.Fatal("text menu was not sent before interactive message")
			}
			buttons := msg.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()
			params := buttons[0].GetButtonParamsJSON()
			var payload struct {
				Sections []struct {
					Rows []struct {
						ID string `json:"id"`
					} `json:"rows"`
				} `json:"sections"`
			}
			if err := json.Unmarshal([]byte(params), &payload); err != nil {
				t.Fatal(err)
			}
			if len(payload.Sections) == 0 || len(payload.Sections[0].Rows) == 0 {
				t.Fatal("no category rows")
			}
			for _, section := range payload.Sections {
				for _, row := range section.Rows {
					if !strings.HasPrefix(row.ID, "!menu ") {
						t.Fatalf("row id %q does not use configured prefix", row.ID)
					}
					args := strings.Fields(strings.TrimPrefix(row.ID, "!"))
					if len(args) != 2 || args[0] != "menu" {
						t.Fatalf("category row id %q is not parseable", row.ID)
					}
					if _, ok := h.router.Lookup("menu"); !ok {
						t.Fatalf("category row %q has no menu route", row.ID)
					}
				}
			}
			if len(buttons) < 2 {
				t.Fatal("expected registered owner quick reply alongside category list")
			}
			var quick map[string]string
			if err := json.Unmarshal([]byte(buttons[1].GetButtonParamsJSON()), &quick); err != nil {
				t.Fatal(err)
			}
			if buttons[1].GetName() != "quick_reply" || quick["id"] != "!owner" {
				t.Fatalf("quick reply=%s %v", buttons[1].GetName(), quick)
			}
			if _, ok := h.router.Lookup("owner"); !ok {
				t.Fatal("quick reply target is not registered")
			}
			return sendErr
		})
		if err := invokeUX(t, h, uxEnvelope("menu"), true); err != nil {
			t.Fatal(err)
		}
		if len(h.msgr.replies) != 1 {
			t.Fatalf("text reply count=%d, want 1", len(h.msgr.replies))
		}
	}
}

func TestMenuVisibilityAndTextEscapes(t *testing.T) {
	h := newHarness(t)
	reg := dispatch.NewRegistry()
	if err := Register(reg, h.deps); err != nil {
		t.Fatal(err)
	}
	if err := registerGroupCommands(reg, h.deps); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(dispatch.RouteSpec{Name: "owner-only-test", Category: "owner", OwnerOnly: true, Handler: func(context.Context, *dispatch.CommandContext) error { return nil }}); err != nil {
		t.Fatal(err)
	}
	h.router = reg.Freeze()
	h.deps.Router = h.router
	if err := invokeUX(t, h, uxEnvelope("menu"), false); err != nil {
		t.Fatal(err)
	}
	text := h.msgr.replies[len(h.msgr.replies)-1]
	if strings.Contains(text, "Owner —") || strings.Contains(text, "Grup —") {
		t.Fatalf("private menu exposed restricted category:\n%s", text)
	}
	groupEnv := uxEnvelope("menu")
	groupEnv.IsGroup = true
	if err := invokeUX(t, h, groupEnv, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.msgr.replies[len(h.msgr.replies)-1], "Grup") {
		t.Fatal("group menu omitted group category")
	}
	if err := invokeUX(t, h, uxEnvelope("menu", "all"), false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.msgr.replies[len(h.msgr.replies)-1], "menu <kategori>") {
		t.Fatal(".menu all lacks category hint")
	}
}

func TestQuickReplyBuilderShape(t *testing.T) {
	msg, err := interactive.BuildNativeFlowQuickReplies("Mode", "Pilih", "Rhin", []interactive.QuickReply{{Title: "On", ID: "!set public on"}})
	if err != nil {
		t.Fatal(err)
	}
	buttons := msg.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()
	if len(buttons) != 1 || buttons[0].GetName() != "quick_reply" {
		t.Fatalf("buttons=%v", buttons)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(buttons[0].GetButtonParamsJSON()), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["id"] != "!set public on" || payload["display_text"] != "On" {
		t.Fatalf("payload=%v", payload)
	}
	if _, err := interactive.BuildNativeFlowQuickReplies("", "", "", []interactive.QuickReply{{Title: "No ID"}}); err == nil {
		t.Fatal("expected invalid quick reply to fail")
	}
}

func TestSetLiveControlsRoundTripAndNoLinkPreviewAdvertised(t *testing.T) {
	h := newHarness(t)
	for _, key := range []string{"autotyping", "autoreadpc", "autoreadgc", "autoreadsw", "ai_private"} {
		if err := invokeUX(t, h, uxEnvelope("set", key, "on"), true); err != nil {
			t.Fatalf("%s on: %v", key, err)
		}
		if err := invokeUX(t, h, uxEnvelope("set", key, "off"), true); err != nil {
			t.Fatalf("%s off: %v", key, err)
		}
	}
	if h.cfg.Snapshot().Cfg.AutoReadSW || h.cfg.Snapshot().Cfg.AIInteractive.Private {
		t.Fatal("boolean setting did not turn off")
	}
	if err := invokeUX(t, h, uxEnvelope("set", "call", "block-reject"), true); err != nil {
		t.Fatal(err)
	}
	if c := h.cfg.Snapshot().Cfg.Call; !c.Block || !c.Reject {
		t.Fatalf("call config=%+v", c)
	}
	if err := invokeUX(t, h, uxEnvelope("set", "call", "off"), true); err != nil {
		t.Fatal(err)
	}
	if c := h.cfg.Snapshot().Cfg.Call; c.Block || c.Reject {
		t.Fatalf("call off config=%+v", c)
	}
	if err := invokeUX(t, h, uxEnvelope("set", "reactsw", "on ❤️ 👍"), true); err != nil {
		t.Fatal(err)
	}
	if c := h.cfg.Snapshot().Cfg.ReactSW; !c.On || strings.Join(c.Emojis, " ") != "❤️ 👍" {
		t.Fatalf("reactsw config=%+v", c)
	}
	if err := invokeUX(t, h, uxEnvelope("set", "reactsw", "off"), true); err != nil {
		t.Fatal(err)
	}

	var got ephemeral.Scope
	h.deps.EphemeralToggle = func(_ context.Context, _ ephemeral.ScopeStates, scope ephemeral.Scope, _ bool) error {
		got = scope
		return nil
	}
	if err := invokeUX(t, h, uxEnvelope("set", "ephemeral", "group-on"), true); err != nil {
		t.Fatal(err)
	}
	if got != ephemeral.ScopeGroup || h.cfg.Snapshot().Cfg.EphemeralGroup != EphemeralOnSeconds {
		t.Fatal("ephemeral group toggle did not roundtrip")
	}

	if err := invokeUX(t, h, uxEnvelope("set"), true); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(h.msgr.replies[len(h.msgr.replies)-1]), "linkpreview") {
		t.Fatal("inactive linkpreview advertised")
	}
	checkLinkPreview := func(want bool) {
		t.Helper()
		if got := h.cfg.Snapshot().Cfg.LinkPreview; got != want {
			t.Fatalf("live linkpreview = %v, want %v", got, want)
		}
		loaded, _, err := config.LoadFileWithRecovery(filepath.Join(h.cfgDir, "config.json"))
		if err != nil {
			t.Fatal(err)
		}
		if got := loaded.Cfg.LinkPreview; got != want {
			t.Fatalf("persisted linkpreview = %v, want %v", got, want)
		}
	}
	if err := invokeUX(t, h, uxEnvelope("set", "linkpreview", "on"), true); err != nil {
		t.Fatal(err)
	}
	checkLinkPreview(true)
	if err := invokeUX(t, h, uxEnvelope("set"), true); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(h.msgr.replies[len(h.msgr.replies)-1]), "linkpreview") {
		t.Fatal("linkpreview advertised in hub")
	}
	if err := invokeUX(t, h, uxEnvelope("set", "linkpreview", "off"), true); err != nil {
		t.Fatal(err)
	}
	checkLinkPreview(false)

	h.deps.EphemeralToggle = func(context.Context, ephemeral.ScopeStates, ephemeral.Scope, bool) error {
		return errors.New("offline")
	}
	if err := invokeUX(t, h, uxEnvelope("set", "ephemeral", "off"), true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.msgr.replies[len(h.msgr.replies)-1], "belum berhasil") {
		t.Fatal("transport failure claimed success")
	}
}

func TestSetNilConfigIsExplicit(t *testing.T) {
	h := newHarness(t)
	h.deps.Config = nil
	if err := invokeUX(t, h, uxEnvelope("set"), true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.msgr.replies[len(h.msgr.replies)-1], "belum dimuat") {
		t.Fatal("missing nil-config explanation")
	}
}

// TestSetPublicLivePersistAndTakesEffect proves `.set public` is a LIVE
// setting: the owner command persists it to disk, publishes it on the Snapshot
// the dispatcher reads per dispatch (no restart-required UsageError), and
// off/on round-trips. Red before the live boolOption existed: the key returned
// a UsageError refusing the change.
func TestSetPublicLivePersistAndTakesEffect(t *testing.T) {
	h := newHarness(t)
	if h.cfg.Snapshot().Cfg.Public {
		t.Fatal("seed config should start private")
	}
	if err := invokeUX(t, h, uxEnvelope("set", "public", "on"), true); err != nil {
		t.Fatalf("set public on: %v", err)
	}
	if !h.cfg.Snapshot().Cfg.Public {
		t.Fatal("cfg.public not updated in the live snapshot")
	}
	loaded, _, err := config.LoadFileWithRecovery(filepath.Join(h.cfgDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Cfg.Public {
		t.Fatal("cfg.public not persisted to disk")
	}
	if out := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(out, "On") {
		t.Fatalf("public-on reply = %q", out)
	}

	if err := invokeUX(t, h, uxEnvelope("set", "public", "off"), true); err != nil {
		t.Fatalf("set public off: %v", err)
	}
	if h.cfg.Snapshot().Cfg.Public {
		t.Fatal("cfg.public not turned off live")
	}

	// The hub advertises the live public control (owner can find it).
	if err := invokeUX(t, h, uxEnvelope("set"), true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.msgr.replies[len(h.msgr.replies)-1], "Mode akses publik") {
		t.Fatal("set hub omits the live public setting")
	}
}
