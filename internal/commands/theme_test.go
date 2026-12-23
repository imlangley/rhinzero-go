package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/buildinfo"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// Operator mandate: every bot-owned WhatsApp text uses native formatting
// inside one light frame (bold heading on `╭─`, one fact per line prefixed
// `│ `, closing `╰─`, `inline` commands, _hint_). These tests pin that contract
// while keeping the semantic fixes (empty completion, revoke, input validation)
// locked.

// TestAboutUsesNativeHeading checks the bold brand heading and formatted facts.
func TestAboutUsesNativeHeading(t *testing.T) {
	h := newHarness(t)
	out := h.reply(t, "theme-a1", userJID, "about")

	if !strings.HasPrefix(out, "*TestBot*\n") {
		t.Fatalf("about missing bold heading:\n%s", out)
	}
	if !strings.Contains(out, "\n- *Lama aktif*: ") {
		t.Fatalf("about missing uptime line:\n%s", out)
	}
	if !strings.Contains(out, "\n- *Waktu respons*: ") {
		t.Fatalf("about missing latency line:\n%s", out)
	}
	assertFramedCard(t, "about", out)
}

// ---------- core surfaces share the native card ----------

func TestAllCoreSurfacesUseNativeHeading(t *testing.T) {
	h := newHarness(t)
	cases := []struct {
		name string
		args []string
	}{{"menu", nil}, {"about", nil}, {"profile", nil}, {"pricing", nil}, {"affinity", nil}}
	for _, tc := range cases {
		out := h.reply(t, "frame-"+tc.name, userJID, tc.name, tc.args...)
		first, _, _ := strings.Cut(out, "\n")
		if !strings.HasPrefix(first, "*") || !strings.HasSuffix(first, "*") || strings.HasPrefix(first, "- ") {
			t.Fatalf(".%s first line is not a bold heading:\n%s", tc.name, out)
		}
		if !strings.Contains(out, "\n- ") {
			t.Fatalf(".%s has no native bullet body:\n%s", tc.name, out)
		}
	}
	setHub := h.reply(t, "frame-set", ownerJID, "set")
	if !strings.HasPrefix(setHub, "*Pengaturan*\n") {
		t.Fatalf(".set hub missing bold heading:\n%s", setHub)
	}
}

// The six setting keys and their on/off values must stay exactly as before,
// with real configured values (not just key presence).
func TestSetHubKeepsAllSixKeysAndValues(t *testing.T) {
	h := newHarness(t)
	if err := h.cfg.Update(func(fc *config.FileConfig) error {
		fc.Cfg.Public = true
		fc.Cfg.AutoReadGC = true
		fc.Cfg.EphemeralGroup = 86400
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	out := h.reply(t, "set-keys", ownerJID, "set")
	for _, want := range []string{
		"*Mode akses publik*: Aktif untuk semua chat", "*Indikator mengetik*: Nonaktif", "*Baca chat pribadi*: Nonaktif", "*Baca chat grup*: Aktif",
		"*Pratinjau tautan*: Nonaktif", "*Pesan sementara*: Grup Aktif · Privat Nonaktif",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("set hub missing %q:\n%s", want, out)
		}
	}
}

// TestMenuPrimaryHeaderUsesNativeHeading pins the menu's own header on the
// native bold heading with runtime BotName and role.
func TestMenuPrimaryHeaderUsesNativeHeading(t *testing.T) {
	h := newHarness(t)

	textMenu := h.reply(t, "theme-mh1", userJID, "menu")
	if !strings.Contains(textMenu, "*Menu*\n- TestBot · Pengguna\n") {
		t.Fatalf("menu text header not on the shared native heading:\n%s", textMenu)
	}
	if !strings.Contains(textMenu, " perintah") {
		t.Fatalf("menu header lost category count facts:\n%s", textMenu)
	}

	var sent *waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = msg
		return nil
	})
	h.run(t, "theme-mh2", userJID, "menu")
	if sent == nil {
		t.Fatal("menu did not send interactive list")
	}
	title := sent.GetViewOnceMessage().GetMessage().GetInteractiveMessage().GetHeader().GetTitle()
	if title != "TestBot" {
		t.Fatalf("interactive menu header title = %q, want runtime BotName", title)
	}
}

// Menu interactive metadata: plain runtime-BotName footer, same single_select
// payload, one row per registered route, same categories count.
func TestMenuInteractiveFooterAndRows(t *testing.T) {
	h := newHarness(t)
	var sent *waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = msg
		return nil
	})
	h.run(t, "menu-foot-1", userJID, "menu")
	if sent == nil {
		t.Fatal("menu did not send interactive list")
	}
	im := sent.GetViewOnceMessage().GetMessage().GetInteractiveMessage()
	if im.GetFooter().GetText() != "TestBot" {
		t.Fatalf("menu footer = %q, want runtime BotName", im.GetFooter().GetText())
	}
	buttons := im.GetNativeFlowMessage().GetButtons()
	if len(buttons) != 4 || buttons[0].GetName() != "single_select" || buttons[1].GetName() != "single_select" ||
		buttons[2].GetName() != "quick_reply" || buttons[3].GetName() != "quick_reply" {
		t.Fatalf("native-flow buttons changed: %+v", buttons)
	}
	if len(buttons[1].GetButtonParamsJSON()) == 0 {
		t.Fatal("menu buttonParamsJSON empty")
	}
}

// TestMenuInteractiveFooterFallback proves the footer falls back to the v1
// brand default when no runtime config carries a BotName.
func TestMenuInteractiveFooterFallback(t *testing.T) {
	h := newHarness(t)
	h.deps.Config = nil
	var sent *waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = msg
		return nil
	})
	h.run(t, "menu-foot-2", userJID, "menu")
	if sent == nil {
		t.Fatal("menu did not send interactive list")
	}
	foot := sent.GetViewOnceMessage().GetMessage().GetInteractiveMessage().GetFooter().GetText()
	if foot != "Rhinzero" {
		t.Fatalf("menu footer fallback = %q, want Rhinzero", foot)
	}
}

// TestMenuInteractiveFullInventory pins the full registered inventory on ONE
// native-flow list: every visible category appears once, one single-row section
// per category with its own "N Fitur" badge, no pages/navigation rows, and
// footer/buttons stay intact.
func TestMenuInteractiveFullInventory(t *testing.T) {
	sh := newSmokeHarness(t)
	var sent []*waE2E.Message
	sh.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	route, ok := sh.router.Lookup("menu")
	if !ok {
		t.Fatal("menu not registered in RegisterAll fixture")
	}
	env := ingest.Envelope{
		MessageID: "menu-inv-1", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: "menu",
	}
	cc := &dispatch.CommandContext{
		Envelope: env, Timer: observability.StartTiming("menu", observability.ChatDM),
		Reply: sh.media,
	}
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("menu sends = %d, want exactly one full list", len(sent))
	}
	im := sent[0].GetViewOnceMessage().GetMessage().GetInteractiveMessage()
	buttons := im.GetNativeFlowMessage().GetButtons()
	if len(buttons) != 4 || buttons[0].GetName() != "single_select" || buttons[1].GetName() != "single_select" ||
		buttons[2].GetName() != "quick_reply" || buttons[3].GetName() != "quick_reply" {
		t.Fatalf("native-flow buttons changed: %+v", buttons)
	}
	var sectionsJSON string
	for _, btn := range buttons {
		if strings.Contains(btn.GetButtonParamsJSON(), `"sections"`) {
			sectionsJSON = btn.GetButtonParamsJSON()
			break
		}
	}
	if sectionsJSON == "" {
		t.Fatal("menu has no sections payload")
	}
	var bp struct {
		Sections []struct {
			Title          string `json:"title"`
			HighlightLabel string `json:"highlight_label"`
			Rows           []struct {
				Title string `json:"title"`
				ID    string `json:"id"`
			} `json:"rows"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(sectionsJSON), &bp); err != nil {
		t.Fatalf("decode menu params: %v", err)
	}
	categories := visibleMenuCategories(sh.router, false, false)
	if len(bp.Sections) != len(categories) {
		t.Fatalf("menu sections = %d, want %d category sections", len(bp.Sections), len(categories))
	}
	if len(categories) <= 10 {
		t.Fatalf("menu fixture categories = %d, want >10 to exercise full scroll", len(categories))
	}
	seen := make(map[string]bool, len(categories))
	for i, sec := range bp.Sections {
		if len(sec.Rows) != 1 {
			t.Fatalf("section %q rows = %d, want one category row", sec.Title, len(sec.Rows))
		}
		row := sec.Rows[0]
		if got := utf8.RuneCountInString(row.Title); got > listMaxTitleRunes {
			t.Fatalf("menu row %q = %d runes, max %d", row.Title, got, listMaxTitleRunes)
		}
		if sec.Title == row.Title || sec.Title != menuCategoryDescription(categories[i].Category) {
			t.Fatalf("section title %q not descriptive for row title %q", sec.Title, row.Title)
		}
		if want := fmt.Sprintf("✦ %d Fitur", len(categories[i].Commands)); sec.HighlightLabel != want {
			t.Fatalf("section %q highlight = %q, want its own row badge %q", sec.Title, sec.HighlightLabel, want)
		}
		if strings.Contains(row.ID, "--page=") || strings.Contains(row.Title, "Berikutnya") || strings.Contains(row.Title, "Sebelumnya") {
			t.Fatalf("menu emitted page/navigation row: %+v", row)
		}
		if !strings.HasPrefix(row.ID, ".menu ") || seen[row.ID] {
			t.Fatalf("menu row not a unique category selector: %+v", row)
		}
		seen[row.ID] = true
		if strings.TrimSpace(strings.TrimPrefix(row.ID, ".menu")) == "" {
			t.Fatalf("row id %q names no category", row.ID)
		}
	}
	if next := visibleMenuCategories(sh.router, false, false); len(seen) != len(next) {
		t.Fatalf("menu category rows = %d, want %d visible router categories", len(seen), len(next))
	}
}

// Financial content preservation: every plan/topup keeps its exact price and
// credit figures in ascending price order, owner plan never sold.
func TestPricingPreservesExactFiguresAndOrder(t *testing.T) {
	h := newHarness(t)
	out := h.reply(t, "price-facts", userJID, "pricing")
	last := -1
	plans := make([]credits.Plan, 0, len(credits.Plans))
	for _, p := range credits.Plans {
		plans = append(plans, p)
	}
	sort.Slice(plans, func(i, j int) bool { return plans[i].Price < plans[j].Price })
	for _, p := range plans {
		if p.Key == "owner" {
			continue
		}
		line := fmt.Sprintf("- *%s*: Rp%s · %s kredit harian\n", p.Name, uiMetric(fmt.Sprint(p.Price)), uiMetric(fmt.Sprint(p.CreditLimit)))
		idx := strings.Index(out, line)
		if idx < 0 {
			t.Fatalf("pricing lost exact plan line %q:\n%s", line, out)
		}
		if idx < last {
			t.Fatalf("pricing plan order broken at %q:\n%s", line, out)
		}
		last = idx
	}
	pkgs := make([]credits.TopupPackage, 0, len(credits.TopupPackages))
	for _, p := range credits.TopupPackages {
		pkgs = append(pkgs, p)
	}
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].Price < pkgs[j].Price })
	for _, p := range pkgs {
		line := fmt.Sprintf("- *%s*: Rp%s · %s kredit permanen\n", p.Name, uiMetric(fmt.Sprint(p.Price)), uiMetric(fmt.Sprint(p.Credit)))
		idx := strings.Index(out, line)
		if idx < 0 {
			t.Fatalf("pricing lost exact topup line %q:\n%s", line, out)
		}
		if idx < last {
			t.Fatalf("pricing topup order broken at %q:\n%s", line, out)
		}
		last = idx
	}
}

// About is public, so it carries the exact version but no build internals;
// commit and toolchain stay in the owner diagnostics.
func TestAboutPreservesBuildInfoFacts(t *testing.T) {
	h := newHarness(t)
	version, _, goVer := buildinfo.Summary()
	out := h.reply(t, "about-facts", userJID, "about")
	for _, want := range []string{
		"*Versi*: " + version,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("about lost buildinfo fact %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, goVer) || strings.Contains(out, "Commit") {
		t.Fatalf("about leaked build internals:\n%s", out)
	}
}

// Bot-owned replies keep their quote context: the reply quotes back the exact
// triggering chat/message/sender.
func TestRepliesKeepQuoteContext(t *testing.T) {
	h := newHarness(t)
	h.reply(t, "quote-1", userJID, "about")
	last := len(h.msgr.replies) - 1
	if last < 0 {
		t.Fatal("about produced no reply")
	}
	meta := h.msgr.replyMeta[last]
	if meta[0] != userJID || meta[1] != "quote-1" || meta[2] != userJID {
		t.Fatalf("about reply context = %v, want chat/msgID/sender preserved", meta)
	}
}
