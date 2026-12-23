package commands

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// assertListHeadings pins the operator's list contract: one row per section,
// a unique heading, and a heading that never repeats its own row label. An
// equality check is not enough: "Bantuan · .menu" above ".menu" still repeats.
func assertListHeadings(t *testing.T, name string, msg *waE2E.Message) {
	t.Helper()
	seen := map[string]bool{}
	for _, sec := range decodeList(t, msg).Sections {
		if len(sec.Rows) != 1 {
			t.Errorf("%s: section %q rows = %d, want one", name, sec.Title, len(sec.Rows))
			continue
		}
		row := sec.Rows[0]
		if strings.TrimSpace(sec.Title) == "" || seen[sec.Title] {
			t.Errorf("%s: heading missing or repeated: %q", name, sec.Title)
		}
		seen[sec.Title] = true
		if strings.EqualFold(sec.Title, row.Title) || strings.HasSuffix(sec.Title, " · "+row.Title) {
			t.Errorf("%s: heading %q repeats row %q", name, sec.Title, row.Title)
		}
		if row.Description != nil && strings.EqualFold(strings.TrimSpace(*row.Description), sec.Title) {
			t.Errorf("%s: heading %q repeats its row description", name, sec.Title)
		}
	}
	if len(seen) == 0 {
		t.Errorf("%s: no sections", name)
	}
}

func TestListHeadingsNeverRepeatRowLabel(t *testing.T) {
	h := newHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	for _, call := range [][]string{
		{"menu"}, {"menu", "umum"}, {"menu", "owner"}, {"set"}, {"set", "core"}, {"set", "ai"},
		{"set", "max_tool_rounds"}, {"set", "menu"}, {"set", "prefix"}, {"set", "ephemeral"},
	} {
		name := strings.Join(call, " ")
		before := len(sent)
		if err := invokeUX(t, h, uxEnvelope(call[0], call[1:]...), true); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(sent) != before+1 {
			t.Fatalf("%s: interactive sends = %d, want one", name, len(sent)-before)
		}
		assertListHeadings(t, name, sent[len(sent)-1])
	}
}

func TestAIListHeadingsNeverRepeatRowLabel(t *testing.T) {
	h, o, sent, _ := outputHarness(t)
	cfg, err := json.Marshal(aiOutputCfg{Sections: []aiOutputSection{
		{Title: "Aksi", Rows: []aiOutputRow{{Title: "Cari foto", ID: "a"}, {Title: "Cari video", ID: "b"}}},
		{Title: "Lainnya", Rows: []aiOutputRow{{Title: "Lainnya", ID: "c"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.Execute(context.Background(), h.msgr, uxEnvelope("rhin"), AIOutputRequest{Command: "send_list", Msg: "pilih", Cfg: cfg}); err != nil {
		t.Fatal(err)
	}
	assertListHeadings(t, "ai send_list", (*sent)[0])
}

// Help is reachable by everyone, so it must not become a side door to routes
// that the menu hides from this requester.
func TestMenuHelpKeepsRestrictedRoutesPrivate(t *testing.T) {
	h := newHarness(t)
	noop := func(context.Context, *dispatch.CommandContext) error { return nil }
	reg := dispatch.NewRegistry()
	for _, spec := range []dispatch.RouteSpec{
		{Name: "menu", Category: "umum", Handler: h.deps.menu()},
		{Name: "terbuka", Category: "umum", Description: "penjelasan terbuka", Handler: noop},
		{Name: "khusus", Aliases: []string{"khs"}, Category: "owner", OwnerOnly: true, Description: "rincian khusus owner", Handler: noop},
		{Name: "rahasia", Category: "utility", Hidden: true, Description: "rincian tersembunyi", Handler: noop},
	} {
		if err := reg.Register(spec); err != nil {
			t.Fatal(err)
		}
	}
	h.router = reg.Freeze()
	h.deps.Router = h.router
	for _, tc := range []struct {
		command, detail string
		owner, visible  bool
	}{
		{"terbuka", "penjelasan terbuka", false, true},
		{"khusus", "rincian khusus owner", false, false},
		{"khs", "rincian khusus owner", false, false},
		{"khusus", "rincian khusus owner", true, true},
		{"rahasia", "rincian tersembunyi", false, false},
		{"rahasia", "rincian tersembunyi", true, false},
	} {
		before := len(h.msgr.replies)
		_ = invokeUX(t, h, uxEnvelope("menu", "help", tc.command), tc.owner)
		got := strings.Join(h.msgr.replies[before:], "\n")
		if strings.Contains(got, tc.detail) != tc.visible {
			t.Errorf("help %s owner=%v visible=%v, reply %q", tc.command, tc.owner, tc.visible, got)
		}
	}
}

func TestSettingsUseReadableValuesAndOfferOnlyUsableTypes(t *testing.T) {
	if got := chidLabel(&config.MenuChID{ChannelURL: "https://whatsapp.com/channel/uji"}); got != "Terpasang" {
		t.Errorf("configured channel label = %q", got)
	}
	if got := chidLabel(&config.MenuChID{}); got != "Belum diatur" {
		t.Errorf("empty channel label = %q", got)
	}
	h := newHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	for _, call := range [][]string{{"set", "menu"}, {"set"}} {
		if err := invokeUX(t, h, uxEnvelope(call[0], call[1:]...), true); err != nil {
			t.Fatal(err)
		}
	}
	for _, sec := range decodeList(t, sent[0]).Sections {
		if strings.HasSuffix(sec.Rows[0].ID, " rich") {
			t.Error("picker offers the unavailable rich menu")
		}
	}
	params := menuSectionsButton(t, sent[1]).GetButtonParamsJSON()
	var sheet struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal([]byte(params), &sheet); err != nil {
		t.Fatal(err)
	}
	if sheet.Title != "Pengaturan" {
		t.Errorf("settings sheet title = %q", sheet.Title)
	}
	for _, bad := range []string{"part response", "environment", "Custom command", "Welcome/leave", "(env)", "Default ("} {
		if strings.Contains(params, bad) {
			t.Errorf("settings list exposes internal label %q", bad)
		}
	}
}
