package commands

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// listPayload decodes the single_select button params of a built list message.
type listPayload struct {
	Sections []struct {
		Title          string `json:"title"`
		HighlightLabel string `json:"highlight_label"`
		Rows           []struct {
			Title       string  `json:"title"`
			Description *string `json:"description"`
			ID          string  `json:"id"`
		} `json:"rows"`
	} `json:"sections"`
}

func decodeList(t *testing.T, msg *waE2E.Message) listPayload {
	t.Helper()
	var out listPayload
	if err := json.Unmarshal([]byte(menuSectionsButton(t, msg).GetButtonParamsJSON()), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestSetMenuPickerListsEveryType pins the `.set menu` picker: one text card
// with the active type, then one native list of localized labels and descriptions.
func TestSetMenuPickerListsEveryType(t *testing.T) {
	h := newHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})

	if err := invokeUX(t, h, uxEnvelope("set", "menu"), true); err != nil {
		t.Fatal(err)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("menu picker sent a redundant text bubble: %v", h.msgr.replies)
	}
	if body := menuInteractive(sent[0]).GetBody().GetText(); !strings.Contains(body, "Aktif") || !strings.Contains(body, "Standar") {
		t.Fatalf("menu picker interactive body = %q", body)
	}
	if len(sent) != 1 {
		t.Fatalf("interactive sends = %d, want 1", len(sent))
	}
	// Every sendable type is offered; rich is not ported, so it is not.
	sendable := menuTypeLabels[:0:0]
	for _, mt := range menuTypeLabels {
		if mt.id != "rich" {
			sendable = append(sendable, mt)
		}
	}
	payload := decodeList(t, sent[0])
	if len(payload.Sections) != len(sendable) || len(sendable) != len(menuTypes)-1 {
		t.Fatalf("picker sections = %d, want %d of %d types", len(payload.Sections), len(sendable), len(menuTypes))
	}
	for i, section := range payload.Sections {
		if len(section.Rows) != 1 {
			t.Fatalf("section %d rows = %d, want one", i, len(section.Rows))
		}
		row := section.Rows[0]
		if section.Title != sendable[i].description {
			t.Fatalf("row %q heading = %q, want %q", row.ID, section.Title, sendable[i].description)
		}
		if row.Title != sendable[i].label || row.ID != "!set menu "+sendable[i].id {
			t.Fatalf("row %d = %q/%q", i, row.Title, row.ID)
		}
	}
}

// TestSetMenuPersistsAndDrivesDefaultMenu proves the choice reaches disk and
// that a later bare `.menu` sends the selected variant (location header card).
func TestSetMenuPersistsAndDrivesDefaultMenu(t *testing.T) {
	h := newHarness(t)
	if err := invokeUX(t, h, uxEnvelope("set", "menu", "location"), true); err != nil {
		t.Fatal(err)
	}
	if got := h.cfg.Snapshot().Cfg.Menu.ActiveType; got != "location" {
		t.Fatalf("live activeType = %q", got)
	}
	loaded, _, err := config.LoadFileWithRecovery(filepath.Join(h.cfgDir, "config.json"))
	if err != nil || loaded.Cfg.Menu.ActiveType != "location" {
		t.Fatalf("persisted activeType = %q, err=%v", loaded.Cfg.Menu.ActiveType, err)
	}
	if last := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(last, "Lokasi") {
		t.Fatalf("set menu reply = %q", last)
	}

	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := invokeUX(t, h, uxEnvelope("menu"), true); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || menuInteractive(sent[0]).GetHeader().GetLocationMessage() == nil {
		t.Fatal("bare .menu did not send the configured location variant")
	}
}

func TestSetMenuAcceptsRichAndRejectsUnknown(t *testing.T) {
	h := newHarness(t)
	if err := invokeUX(t, h, uxEnvelope("set", "menu", "rich"), true); err != nil {
		t.Fatal(err)
	}
	if got := h.cfg.Snapshot().Cfg.Menu.ActiveType; got != "rich" {
		t.Fatalf("activeType = %q", got)
	}
	if err := invokeUX(t, h, uxEnvelope("set", "menu", "abc"), true); err != nil {
		t.Fatal(err)
	}
	if got := h.cfg.Snapshot().Cfg.Menu.ActiveType; got != "rich" {
		t.Fatalf("invalid type changed activeType to %q", got)
	}
	if hint := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(hint, "`!set menu`") {
		t.Fatalf("unknown-type hint = %q", hint)
	}
}

// TestSetAliasesMatchTheirTargets pins the v1 spellings: mode = public and
// autoreactsw = reactsw.
func TestSetAliasesMatchTheirTargets(t *testing.T) {
	h := newHarness(t)
	if err := invokeUX(t, h, uxEnvelope("set", "mode", "onlygc"), true); err != nil {
		t.Fatal(err)
	}
	if got := h.cfg.Snapshot().Cfg.PublicAccessMode(); got != "onlygc" {
		t.Fatalf("set mode onlygc = %q", got)
	}
	if err := invokeUX(t, h, uxEnvelope("set", "mode", "off"), true); err != nil {
		t.Fatal(err)
	}
	if got := h.cfg.Snapshot().Cfg.PublicAccessMode(); got != "off" {
		t.Fatalf("set mode off = %q", got)
	}

	if err := invokeUX(t, h, uxEnvelope("set", "autoreactsw", "on ❤️"), true); err != nil {
		t.Fatal(err)
	}
	if c := h.cfg.Snapshot().Cfg.ReactSW; !c.On || len(c.Emojis) != 1 {
		t.Fatalf("set autoreactsw on = %+v", c)
	}
	if err := invokeUX(t, h, uxEnvelope("set", "autoreactsw", "off"), true); err != nil {
		t.Fatal(err)
	}
	if h.cfg.Snapshot().Cfg.ReactSW.On {
		t.Fatal("set autoreactsw off left reactsw on")
	}
}

// TestSetPartResponseLiveAndAlias covers the v1 partResponse toggle plus its
// on-partresponse/off-partresponse spellings (owner.js:88-95).
func TestSetPartResponseLiveAndAlias(t *testing.T) {
	h := newHarness(t)
	if err := invokeUX(t, h, uxEnvelope("set", "partresponse", "on"), true); err != nil {
		t.Fatal(err)
	}
	loaded, _, err := config.LoadFileWithRecovery(filepath.Join(h.cfgDir, "config.json"))
	if err != nil || !loaded.Cfg.AIInteractive.PartResponse {
		t.Fatalf("persisted partResponse = %v, err=%v", loaded.Cfg.AIInteractive.PartResponse, err)
	}
	if err := invokeUX(t, h, uxEnvelope("set", "off-partresponse"), true); err != nil {
		t.Fatal(err)
	}
	if h.cfg.Snapshot().Cfg.AIInteractive.PartResponse {
		t.Fatal("off-partresponse left the field on")
	}
}

// TestSetPrefixPersistsChoices pins the ported prefix values and proves the
// unported v1 all/none modes are not offered.
func TestSetPrefixPersistsChoices(t *testing.T) {
	h := newHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := invokeUX(t, h, uxEnvelope("set", "prefix"), true); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatal("prefix picker did not send a list")
	}
	payload := decodeList(t, sent[0])
	if len(payload.Sections) != 2 {
		t.Fatalf("prefix picker sections = %+v", payload.Sections)
	}
	for _, section := range payload.Sections {
		if len(section.Rows) != 1 || section.Title == "" || section.Title == section.Rows[0].Title {
			t.Fatalf("prefix choice is not a described single-row section: %+v", section)
		}
	}
	if err := invokeUX(t, h, uxEnvelope("set", "prefix", "!?#/"), true); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(h.cfg.Snapshot().Cfg.Prefixes, ""); got != ".!?#/" {
		t.Fatalf("live prefixes = %q", got)
	}
	loaded, _, err := config.LoadFileWithRecovery(filepath.Join(h.cfgDir, "config.json"))
	if err != nil || strings.Join(loaded.Cfg.Prefixes, "") != ".!?#/" {
		t.Fatalf("persisted prefixes = %v, err=%v", loaded.Cfg.Prefixes, err)
	}
	if err := invokeUX(t, h, uxEnvelope("set", "prefix", "all"), true); err != nil {
		t.Fatal(err)
	}
	if strings.Join(h.cfg.Snapshot().Cfg.Prefixes, "") != ".!?#/" {
		t.Fatal("unported prefix mode changed the stored list")
	}
}

// TestMenuTypeIsGlobalOwnerChoice pins the operator rule: the menu type is a
// global owner decision. A non-owner `.menu <type>` falls back to the active
// type, categories stay filters, and the owner keeps the one-shot preview.
func TestMenuTypeIsGlobalOwnerChoice(t *testing.T) {
	h := newHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})

	// Active type default: a non-owner asking for location gets default.
	if err := invokeUX(t, h, uxEnvelope("menu", "location"), false); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || menuInteractive(sent[0]).GetHeader().GetLocationMessage() != nil {
		t.Fatal("non-owner .menu location overrode the global type")
	}

	// The owner still previews one variant.
	sent = nil
	if err := invokeUX(t, h, uxEnvelope("menu", "location"), true); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || menuInteractive(sent[0]).GetHeader().GetLocationMessage() == nil {
		t.Fatal("owner preview of .menu location stopped working")
	}

	// Global set: everyone's bare .menu follows it.
	if err := invokeUX(t, h, uxEnvelope("set", "menu", "location"), true); err != nil {
		t.Fatal(err)
	}
	sent = nil
	if err := invokeUX(t, h, uxEnvelope("menu"), false); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || menuInteractive(sent[0]).GetHeader().GetLocationMessage() == nil {
		t.Fatal("non-owner bare .menu ignored the global type")
	}

	// Categories are untouched: a non-owner `.menu umum` still filters into a
	// native help list with non-mutating help targets.
	if err := invokeUX(t, h, uxEnvelope("set", "menu", "default"), true); err != nil {
		t.Fatal(err)
	}
	before := len(sent)
	if err := invokeUX(t, h, uxEnvelope("menu", "umum"), false); err != nil {
		t.Fatal(err)
	}
	if len(sent) != before+1 {
		t.Fatalf("non-owner category filter interactive sends = %d, want one native help list", len(sent)-before)
	}
	found := false
	for _, sec := range decodeList(t, sent[len(sent)-1]).Sections {
		if len(sec.Rows) != 1 {
			t.Fatalf("help section %q rows = %d, want one", sec.Title, len(sec.Rows))
		}
		if sec.Rows[0].Title == "!menu" && strings.HasPrefix(sec.Rows[0].ID, "!menu help ") {
			found = true
		}
	}
	if !found {
		t.Fatal("non-owner category filter lost the !menu help row")
	}
}

// TestSetStaysOwnerOnly keeps the guard: .set is registered OwnerOnly.
func TestSetStaysOwnerOnly(t *testing.T) {
	h := newHarness(t)
	route, ok := h.router.Lookup("set")
	if !ok || !route.Spec.OwnerOnly {
		t.Fatal(".set is not OwnerOnly")
	}
}
