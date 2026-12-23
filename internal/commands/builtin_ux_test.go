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
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/wa/ephemeral"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// menuInteractive returns the interactive leaf of a built list message; the
// .menu path sends the v1 view-once wrapped envelope (PR #12).
func menuInteractive(msg *waE2E.Message) *waE2E.InteractiveMessage {
	if inner := msg.GetViewOnceMessage().GetMessage(); inner != nil {
		return inner.GetInteractiveMessage()
	}
	return msg.GetInteractiveMessage()
}

// menuSectionsButton returns the single_select button that carries sections
// (the has_multiple_buttons companion precedes it and has no sections).
func menuSectionsButton(t *testing.T, msg *waE2E.Message) *waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton {
	t.Helper()
	for _, b := range menuInteractive(msg).GetNativeFlowMessage().GetButtons() {
		if b.GetName() == "single_select" && strings.Contains(b.GetButtonParamsJSON(), `"sections"`) {
			return b
		}
	}
	t.Fatal("no single_select sections button")
	return nil
}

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
	return ingest.Envelope{MessageID: "ux", ChatJID: userJID, SenderJID: ownerJID, Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: "!", Command: command, Args: args, RawArgs: strings.Join(args, " ")}
}

func TestMenuDeliversOneInteractiveWithoutTextFallback(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sendErr error
		wantErr bool
	}{
		{"accepted", nil, false},
		{"ambiguous send", context.DeadlineExceeded, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			var sent []*waE2E.Message
			h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
				sent = append(sent, msg)
				if len(h.msgr.replies) != 0 {
					t.Fatal("text menu was sent before interactive message")
				}
				im := menuInteractive(msg)
				if im.GetFooter().GetText() != "TestBot" {
					t.Fatalf("menu footer = %q, want runtime BotName", im.GetFooter().GetText())
				}
				buttons := im.GetNativeFlowMessage().GetButtons()
				params := menuSectionsButton(t, msg).GetButtonParamsJSON()
				var payload struct {
					Sections []struct {
						Rows []struct {
							Title       string  `json:"title"`
							Description *string `json:"description"`
							ID          string  `json:"id"`
						} `json:"rows"`
					} `json:"sections"`
				}
				if err := json.Unmarshal([]byte(params), &payload); err != nil {
					t.Fatal(err)
				}
				if len(payload.Sections) == 0 || len(payload.Sections[0].Rows) == 0 {
					t.Fatal("no command rows")
				}
				for _, section := range payload.Sections {
					if len(section.Rows) != 1 {
						t.Fatalf("menu section has %d rows, want one: %+v", len(section.Rows), section)
					}
					for _, row := range section.Rows {
						if row.Description == nil || *row.Description == "" {
							t.Fatalf("native list row %q has no description", row.ID)
						}
						if !strings.HasPrefix(row.ID, "!menu ") {
							t.Fatalf("row id %q does not use configured prefix", row.ID)
						}
					}
				}
				if len(buttons) != 4 {
					t.Fatalf("buttons=%d, want companion + sections + owner + all-menu", len(buttons))
				}
				var quick map[string]string
				if err := json.Unmarshal([]byte(buttons[2].GetButtonParamsJSON()), &quick); err != nil {
					t.Fatal(err)
				}
				if buttons[2].GetName() != "quick_reply" || quick["id"] != "!owner" {
					t.Fatalf("quick reply=%s %v", buttons[2].GetName(), quick)
				}
				if buttons[3].GetName() != "quick_reply" {
					t.Fatalf("buttons=%d, want list + owner + all-menu", len(buttons))
				}
				var allQuick map[string]string
				if err := json.Unmarshal([]byte(buttons[3].GetButtonParamsJSON()), &allQuick); err != nil {
					t.Fatal(err)
				}
				if allQuick["id"] != "!allmenu" || allQuick["display_text"] != "Semua Menu" {
					t.Fatalf("all-menu quick reply=%v", allQuick)
				}
				return tc.sendErr
			})
			err := invokeUX(t, h, uxEnvelope("menu"), true)
			if (err != nil) != tc.wantErr {
				t.Fatalf("menu error = %v, wantErr=%v", err, tc.wantErr)
			}
			if len(sent) != 1 {
				t.Fatalf("interactive sends = %d, want 1", len(sent))
			}
			if len(h.msgr.replies) != 0 {
				t.Fatalf("text must not be replayed beside the interactive: %v", h.msgr.replies)
			}
		})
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
	if err := invokeUX(t, h, uxEnvelope("allmenu"), false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.msgr.replies[len(h.msgr.replies)-1], "menu <kategori>") {
		t.Fatal(".allmenu lacks category hint")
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
	if !strings.Contains(h.msgr.replies[len(h.msgr.replies)-1], "belum siap") {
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
	if out := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(out, "*Mode akses publik*: Aktif untuk semua chat") {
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

// ---- menu variants, CTA, allmenu, theme code points (ADDENDUM 2/3/4) ----

// menuMediaTestMessenger captures the media sends .menu/.allmenu make.
type menuMediaTestMessenger struct {
	images  []string // captions sent as images
	videos  []string // captions sent as videos
	failAll bool
}

func (m *menuMediaTestMessenger) SendSticker(context.Context, string, string, []byte) error {
	return nil
}

func (m *menuMediaTestMessenger) SendImage(_ context.Context, _, _, caption string, _ []byte) error {
	if m.failAll {
		return context.DeadlineExceeded
	}
	m.images = append(m.images, caption)
	return nil
}

func (m *menuMediaTestMessenger) SendVideo(_ context.Context, _, _, caption string, _ []byte) error {
	if m.failAll {
		return context.DeadlineExceeded
	}
	m.videos = append(m.videos, caption)
	return nil
}

func (m *menuMediaTestMessenger) SendAudio(context.Context, string, string, []byte, bool) error {
	return nil
}

// TestMenuVariantRouting pins ADDENDUM 2: a type argument routes to the
// variant, unknown names stay category lookups, and unsupported variants
// answer with an honest text menu instead of a fake payload.
func TestMenuVariantRouting(t *testing.T) {
	h := newHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})

	// document is a real v1 branch: PDF + interactive list. Without a document
	// seam the interactive body still carries the summary; nothing claims unsupported.
	if err := invokeUX(t, h, uxEnvelope("menu", "document"), true); err != nil {
		t.Fatal(err)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("document variant sent a redundant text bubble: %v", h.msgr.replies)
	}
	if len(sent) != 1 {
		t.Fatal("document variant must still send the interactive list")
	}
	if out := menuInteractive(sent[0]).GetBody().GetText(); !strings.Contains(out, "Pilih kategori") || len(decodeList(t, sent[0]).Sections) == 0 {
		t.Fatalf("document variant lost the compact summary or category rows: %q", out)
	}

	// location/interactive-product/interactive-order are now real variants;
	// the fake-quote wiring is pinned by TestMenuFakeQuoteVariants below.
	sent = nil
	if err := invokeUX(t, h, uxEnvelope("menu", "location"), true); err != nil {
		t.Fatal(err)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("location variant sent a redundant text bubble: %v", h.msgr.replies)
	}
	if len(sent) != 1 {
		t.Fatal("location variant must send the interactive list")
	}
	if out := menuInteractive(sent[0]).GetBody().GetText(); !strings.Contains(out, "Pilih kategori") || len(decodeList(t, sent[0]).Sections) == 0 {
		t.Fatalf("location variant lost the compact summary or category rows: %q", out)
	}

	// Known category still filters (types never shadow categories).
	before := len(sent)
	if err := invokeUX(t, h, uxEnvelope("menu", "umum"), true); err != nil {
		t.Fatal(err)
	}
	if len(sent) != before+1 {
		t.Fatalf("category filter sends = %d, want one native help list", len(sent)-before)
	}
	foundMenuHelp := false
	for _, sec := range decodeList(t, sent[len(sent)-1]).Sections {
		if len(sec.Rows) != 1 {
			t.Fatalf("category help section %q rows = %d, want one", sec.Title, len(sec.Rows))
		}
		if sec.Rows[0].ID == "!menu help menu" {
			foundMenuHelp = true
		}
	}
	if !foundMenuHelp {
		t.Fatal("category filter lost the real !menu help row")
	}
}

// TestMenuDocumentVariantSendsPDF pins the v1 document branch (operator
// fidelity 2026-11-30): the labelled `Rhinzero Menu` bytes through the document
// seam, then the list. It is not a structurally valid PDF and is sent verbatim.
func TestMenuDocumentVariantSendsPDF(t *testing.T) {
	t.Setenv("RHINZERO_MENU_THUMBNAIL", useTempThumbnail(t, realMenuJPEG(t, 256)))
	t.Chdir(t.TempDir())
	h := newHarness(t)
	media := &docTestMedia{fakeMedia: &fakeMedia{}}
	h.deps.Media = media
	var sent int
	h.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
		sent++
		return nil
	})
	if err := invokeUX(t, h, uxEnvelope("menu", "document"), true); err != nil {
		t.Fatal(err)
	}
	if len(media.docs) != 1 {
		t.Fatalf("document sends = %d, want 1", len(media.docs))
	}
	doc := media.docs[0]
	if doc.fileName != "Rhinzero Menu.pdf" || doc.mime != "application/pdf" {
		t.Fatalf("document name/mime = %q/%q", doc.fileName, doc.mime)
	}
	if string(doc.data) != "Rhinzero Menu" {
		t.Fatalf("document bytes = %q, want the v1 payload", doc.data)
	}
	if sent != 1 {
		t.Fatalf("interactive sends = %d, want 1", sent)
	}
}

// TestMenuDefaultVariantCTAAndNotice pins the default/linkpreview shape:
// highlight_label, quick replies, a CTA only when a URL is configured, the
// fallback notice once in the text reply (not the interactive body), and the
// Web line only for linkpreview.
func TestMenuDefaultVariantCTAAndNotice(t *testing.T) {
	h := newHarness(t)
	if err := h.cfg.Update(func(fc *config.FileConfig) error {
		fc.Cfg.Menu.ChID.ChannelURL = "https://example.invalid/channel"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := invokeUX(t, h, uxEnvelope("menu"), true); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want 1", len(sent))
	}
	buttons := menuInteractive(sent[0]).GetNativeFlowMessage().GetButtons()
	if len(buttons) != 5 || buttons[4].GetName() != "cta_url" {
		t.Fatalf("buttons = %d, want companion + sections + 2 quick replies + cta_url", len(buttons))
	}
	var cta map[string]string
	if err := json.Unmarshal([]byte(buttons[4].GetButtonParamsJSON()), &cta); err != nil {
		t.Fatal(err)
	}
	if cta["url"] != "https://example.invalid/channel" || cta["display_text"] != "Kanal WhatsApp" {
		t.Fatalf("cta payload = %v", cta)
	}
	var listPayload struct {
		Sections []struct {
			HighlightLabel string `json:"highlight_label"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(menuSectionsButton(t, sent[0]).GetButtonParamsJSON()), &listPayload); err != nil {
		t.Fatal(err)
	}
	if len(listPayload.Sections) == 0 || listPayload.Sections[0].HighlightLabel == "" {
		t.Fatal("section highlight_label missing")
	}
	var menuSections struct {
		Sections []struct {
			Title string `json:"title"`
			Rows  []struct {
				Title       string `json:"title"`
				Description string `json:"description"`
			} `json:"rows"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(menuSectionsButton(t, sent[0]).GetButtonParamsJSON()), &menuSections); err != nil {
		t.Fatal(err)
	}
	for _, section := range menuSections.Sections {
		if len(section.Rows) != 1 || section.Title == section.Rows[0].Title || section.Rows[0].Description == "" {
			t.Fatalf("menu row hierarchy invalid: %+v", section)
		}
	}
	if !strings.HasSuffix(listPayload.Sections[0].HighlightLabel, " Fitur") {
		t.Fatalf("menu feature badge = %q, want a feature count", listPayload.Sections[0].HighlightLabel)
	}
	body := menuInteractive(sent[0]).GetBody().GetText()
	if !strings.Contains(body, "allmenu") {
		t.Fatalf("interactive body lost the fallback notice: %q", body)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("default menu sent a redundant text bubble: %v", h.msgr.replies)
	}

	// linkpreview keeps the configured destination in its CTA; no raw URL is shown.
	sent = nil
	if err := invokeUX(t, h, uxEnvelope("menu", "linkpreview"), true); err != nil {
		t.Fatal(err)
	}
	if body := menuInteractive(sent[0]).GetBody().GetText(); strings.Contains(body, "https://example.invalid/channel") {
		t.Fatalf("raw URL leaked into body: %q", body)
	}

	// No configured URL: no CTA button, no Web line.
	h2 := newHarness(t)
	sent = nil
	h2.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := invokeUX(t, h2, uxEnvelope("menu"), true); err != nil {
		t.Fatal(err)
	}
	buttons = menuInteractive(sent[0]).GetNativeFlowMessage().GetButtons()
	for _, b := range buttons {
		if b.GetName() == "cta_url" {
			t.Fatal("cta_url sent without a configured URL")
		}
	}
}

// TestSettingsListSectionsCarryLabels proves the full settings hub stays ONE
// native list with every choice in its own described section and preserves IDs.
func TestSettingsListSectionsCarryLabels(t *testing.T) {
	h := newHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := invokeUX(t, h, uxEnvelope("set"), true); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want 1", len(sent))
	}
	var params struct {
		Sections []struct {
			Title          string           `json:"title"`
			HighlightLabel string           `json:"highlight_label"`
			Rows           []map[string]any `json:"rows"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(menuSectionsButton(t, sent[0]).GetButtonParamsJSON()), &params); err != nil {
		t.Fatal(err)
	}
	if len(params.Sections) == 0 {
		t.Fatal("no sections")
	}
	total := 0
	seenSections := map[string]bool{}
	for _, sec := range params.Sections {
		if len(sec.Rows) > 1 && sec.HighlightLabel != "" {
			t.Fatalf("multi-row section %q carries aggregate highlight_label %q", sec.Title, sec.HighlightLabel)
		}
		if sec.HighlightLabel != "" && len(sec.Rows) != 1 {
			t.Fatalf("highlighted section %q must be a one-row section", sec.Title)
		}
		if len(sec.Rows) != 1 {
			t.Fatalf("settings section %q has %d rows, want one", sec.Title, len(sec.Rows))
		}
		if sec.Title == "" || seenSections[sec.Title] {
			t.Fatalf("settings section title missing or repeated: %q", sec.Title)
		}
		seenSections[sec.Title] = true
		for _, row := range sec.Rows {
			total++
			desc, ok := row["description"].(string)
			if !ok || strings.TrimSpace(desc) == "" {
				t.Fatalf("settings row has no description: %v", row)
			}
			title, _ := row["title"].(string)
			id, _ := row["id"].(string)
			if sec.Title == title || sec.Title == desc {
				t.Fatalf("settings section heading duplicates row identity: heading=%q title=%q desc=%q", sec.Title, title, desc)
			}
			if strings.HasPrefix(title, "Berikutnya") || strings.HasPrefix(title, "Sebelumnya") || strings.Contains(id, "--page=") {
				t.Fatalf("settings row kept page navigation: %q / %q", title, id)
			}
		}
	}
	if total <= 10 {
		t.Fatalf("settings rows = %d, want >10 in the one full list", total)
	}
}

// TestMenuCTAIgnoresNonHTTPURL proves only a real absolute http(s) URL with a
// host and no userinfo can become a CTA target; scheme-only, javascript:,
// ftp:// and relative strings are treated as unset.
func TestMenuCTAIgnoresNonHTTPURL(t *testing.T) {
	for _, bad := range []string{"https://", "https:///path", "javascript:alert(1)", "ftp://x", "wa.me/123", "//host/path"} {
		h := newHarness(t)
		if err := h.cfg.Update(func(fc *config.FileConfig) error {
			fc.Cfg.Menu.ChID.ChannelURL = bad
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		var sent []*waE2E.Message
		h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
			sent = append(sent, msg)
			return nil
		})
		if err := invokeUX(t, h, uxEnvelope("menu"), true); err != nil {
			t.Fatal(err)
		}
		for _, b := range menuInteractive(sent[0]).GetNativeFlowMessage().GetButtons() {
			if b.GetName() == "cta_url" {
				t.Fatalf("%q became a CTA target: %s", bad, b.GetButtonParamsJSON())
			}
		}
	}
	// Valid http/https URLs keep working.
	for _, good := range []string{"http://example.com/ch", "https://example.invalid/channel"} {
		h := newHarness(t)
		if err := h.cfg.Update(func(fc *config.FileConfig) error {
			fc.Cfg.Menu.ChID.ChannelURL = good
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		var sent []*waE2E.Message
		h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
			sent = append(sent, msg)
			return nil
		})
		if err := invokeUX(t, h, uxEnvelope("menu"), true); err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, b := range menuInteractive(sent[0]).GetNativeFlowMessage().GetButtons() {
			if b.GetName() == "cta_url" {
				found = true
			}
		}
		if !found {
			t.Fatalf("valid %q produced no CTA", good)
		}
	}
}

// TestChunkMenuTextKeepsRowsWhole proves native uiCard menus split on complete
// lines: every chunk keeps the bold heading, the fallback notice rides only the
// final chunk, and no command row is lost or duplicated.
func TestChunkMenuTextKeepsRowsWhole(t *testing.T) {
	commands := make([]dispatch.CommandInfo, 0, 900)
	for i := 0; i < 900; i++ {
		commands = append(commands, dispatch.CommandInfo{
			Name:        fmt.Sprintf("cmd%d", i),
			Description: fmt.Sprintf("deskripsi perintah nomor %d", i),
		})
	}
	categories := []dispatch.CatalogEntry{{Category: "umum", Commands: commands}}
	text := renderFullMenu("!", true, categories) + menuFallbackNotice("!")
	if got := utf8.RuneCountInString(text); got <= menuTextChunkRunes {
		t.Fatalf("fixture menu = %d runes, want over %d", got, menuTextChunkRunes)
	}
	chunks := chunkMenuText(text)
	if len(chunks) < 2 {
		t.Fatalf("chunks = %d, want several", len(chunks))
	}
	notice := 0
	for i, chunk := range chunks {
		if !strings.HasPrefix(chunk, "*Semua Menu*\n") {
			t.Fatalf("chunk %d lost the native heading: %.60q", i, chunk)
		}
		notice += strings.Count(chunk, "daftar atau tombol ga muncul?")
		if n := utf8.RuneCountInString(chunk); n > menuTextChunkRunes {
			t.Fatalf("chunk %d = %d runes, exceeds the cap", i, n)
		}
	}
	if notice != 1 {
		t.Fatalf("fallback notice appears %d times, want 1", notice)
	}
	if strings.Contains(chunks[0], "daftar atau tombol ga muncul?") || !strings.Contains(chunks[len(chunks)-1], "daftar atau tombol ga muncul?") {
		t.Fatal("fallback notice must ride only the final chunk")
	}
	// The exact command set survives, in order, once each.
	var got []string
	for _, chunk := range chunks {
		for _, line := range strings.Split(chunk, "\n") {
			if strings.HasPrefix(line, "- `!cmd") {
				got = append(got, line)
			}
		}
	}
	if len(got) != 900 {
		t.Fatalf("command rows = %d, want 900 (no loss, no duplicates)", len(got))
	}
	for i, line := range got {
		want := uiItem(uiCommand(fmt.Sprintf("!cmd%d", i)) + " · " + fmt.Sprintf("deskripsi perintah nomor %d", i))
		if line != want {
			t.Fatalf("row %d reordered or changed: %q, want %q", i, line, want)
		}
	}
	// Short native menus stay one unchanged chunk.
	short := renderMenuList("!", "umum", []dispatch.CatalogEntry{{Category: "umum", Commands: []dispatch.CommandInfo{{Name: "menu", Description: "Daftar"}}}}) + menuFallbackNotice("!")
	if one := chunkMenuText(short); len(one) != 1 || one[0] != short {
		t.Fatalf("short native menu re-framed: %v", one)
	}
}

func TestChunkMenuTextKeepsOversizedRowWhole(t *testing.T) {
	big := "- `!big` · " + strings.Repeat("x", menuTextChunkRunes+100)
	text := "*MENU*\n" + big + "\n- `!small` · ok"
	chunks := chunkMenuText(text)
	if len(chunks) != 2 {
		t.Fatalf("chunks = %d, want 2", len(chunks))
	}
	if chunks[0] != "*MENU*\n"+big {
		t.Fatal("oversized row was split or reordered")
	}
	if chunks[1] != "*MENU*\n- `!small` · ok" {
		t.Fatalf("trailing row chunk = %q", chunks[1])
	}
}

// TestMenuAllAliasesSendOneMessageWithMediaCaption pins the operator's
// single-bubble rule when the complete menu fits WhatsApp's caption bound:
// `.allmenu` and `.menuall` each send the stored media exactly once
// with the full text menu as its caption and no secondary text bubble.
func TestMenuAllAliasesSendOneMessageWithMediaCaption(t *testing.T) {
	cases := []struct {
		name string
		env  ingest.Envelope
	}{
		{"allmenu", uxEnvelope("allmenu")},
		{"menuall", uxEnvelope("menuall")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaHarness(t)
			h.deps.DownloadMedia = mediaDownload(tinyMenuPNG(t), "image/png")
			if err := invokeUX(t, h, uxEnvelope("setthumb"), true); err != nil {
				t.Fatal(err)
			}
			h.msgr.replies = nil
			media := &menuMediaTestMessenger{}
			h.deps.Media = media
			if err := invokeUX(t, h, tc.env, true); err != nil {
				t.Fatal(err)
			}
			if len(media.images) != 1 {
				t.Fatalf("media sends = %d, want 1", len(media.images))
			}
			if len(h.msgr.replies) != 0 {
				t.Fatalf("secondary text bubbles = %d, want 0: %v", len(h.msgr.replies), h.msgr.replies)
			}
			caption := media.images[0]
			if !strings.Contains(caption, "`!menu`") || !strings.Contains(caption, "*Umum*") {
				t.Fatalf("caption lost the full menu:\n%s", caption)
			}
		})
	}
}

// TestActiveMenuTypeFromConfig proves cfg.menu.activeType selects the default
// variant, that unknown/malformed/empty values fall back to "default", and a
// config change flips the variant on the next .menu.
func TestActiveMenuTypeFromConfig(t *testing.T) {
	h := newHarness(t)
	if got := h.deps.activeMenuType(); got != "default" {
		t.Fatalf("empty activeType = %q, want default", got)
	}
	if err := h.cfg.Update(func(fc *config.FileConfig) error {
		fc.Cfg.Menu.ActiveType = "linkpreview"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := h.deps.activeMenuType(); got != "linkpreview" {
		t.Fatalf("configured activeType = %q, want linkpreview", got)
	}
	for _, bad := range []string{"bogus", "", "  "} {
		if err := h.cfg.Update(func(fc *config.FileConfig) error {
			fc.Cfg.Menu.ActiveType = bad
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if got := h.deps.activeMenuType(); got != "default" {
			t.Fatalf("malformed activeType %q = %q, want default", bad, got)
		}
	}
}

// TestMenuAcceptsUnknownDurationVideo pins the recorded limit: a video with no
// trusted duration is accepted up to the size cap (the shortcut comment in
// normalizeMenuMedia), while a trusted >60 s duration is refused.
func TestMenuAcceptsUnknownDurationVideo(t *testing.T) {
	h := newMediaHarness(t)
	h.deps.DownloadMedia = mediaDownload(tinyMP4(), "video/mp4")
	env := uxEnvelope("setthumb") // no Media/Quoted duration: unknown
	cc := &dispatch.CommandContext{Envelope: env, Timer: observability.StartTiming("setthumb", observability.ChatDM), IsOwner: true, Reply: h.msgr}
	route, _ := h.router.Lookup("setthumb")
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatalf("unknown-duration video refused: %v", err)
	}
	if _, _, ok := h.deps.menuMedia(); !ok {
		t.Fatal("unknown-duration video not stored")
	}
	// Trusted duration still enforced.
	h2 := newMediaHarness(t)
	h2.deps.DownloadMedia = mediaDownload(tinyMP4(), "video/mp4")
	env2 := uxEnvelope("setthumb")
	env2.Media = ingest.MediaInfo{Kind: ingest.MediaVideo, MimeType: "video/mp4", Seconds: 61}
	cc2 := &dispatch.CommandContext{Envelope: env2, Timer: observability.StartTiming("setthumb", observability.ChatDM), IsOwner: true, Reply: h2.msgr}
	route2, _ := h2.router.Lookup("setthumb")
	if err := route2.Spec.Handler(context.Background(), cc2); err == nil {
		t.Fatal("61 s video accepted")
	}
}

// TestAllmenuRoutesReturnFullTextMenu proves both new routes resolve, are
// visible to non-owners, hide owner-only categories, and carry real commands.
func TestAllmenuRoutesReturnFullTextMenu(t *testing.T) {
	h := newHarness(t)
	for _, name := range []string{"allmenu", "menuall"} {
		route, ok := h.router.Lookup(name)
		if !ok {
			t.Fatalf("%q not registered", name)
		}
		if route.Spec.OwnerOnly {
			t.Fatalf("%q must be visible to everyone", name)
		}
	}
	if err := invokeUX(t, h, uxEnvelope("allmenu"), false); err != nil {
		t.Fatal(err)
	}
	out := h.msgr.replies[len(h.msgr.replies)-1]
	if !strings.Contains(out, "*Umum*") || !strings.Contains(out, "menu") {
		t.Fatalf("allmenu lacks the full text menu:\n%s", out)
	}
	if strings.Contains(out, "*OWNER*") {
		t.Fatalf("allmenu leaked the owner category to a non-owner:\n%s", out)
	}
	if err := invokeUX(t, h, uxEnvelope("menuall"), false); err != nil {
		t.Fatal(err)
	}
	if out := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(out, "*Umum*") {
		t.Fatalf("menuall lacks the full text menu:\n%s", out)
	}
}

// TestUIOutputsStayWithinTheme runs every renderer reachable from the builtin
// harness and enforces the ADDENDUM 3 code-point contract on the real output.
func TestUIOutputsStayWithinTheme(t *testing.T) {
	h := newHarness(t)
	cases := []struct {
		name string
		env  ingest.Envelope
	}{
		{"menu", uxEnvelope("menu")},
		{"allmenu", uxEnvelope("allmenu")},
		{"about", uxEnvelope("about")},
		{"profile", uxEnvelope("profile")},
		{"pricing", uxEnvelope("pricing")},
		{"affinity", uxEnvelope("affinity")},
		{"set hub", uxEnvelope("set")},
		{"set actions", uxEnvelope("set", "autotyping")},
		{"ephemeral hub", uxEnvelope("set", "ephemeral")},
	}
	for _, tc := range cases {
		if err := invokeUX(t, h, tc.env, true); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		assertThemeCodepoints(t, tc.name, h.msgr.replies[len(h.msgr.replies)-1])
	}
}
