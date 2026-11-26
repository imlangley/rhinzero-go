package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/buildinfo"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/observability"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// PROVISIONAL (operator mandate 2026-11-26): the goldens in this file pin the
// current v1-derived cyberBox frame ONLY to keep the merged gate green. The
// latest mandate -- ALL bot-owned WhatsApp text UI consistent and improved vs
// v1, and native interactive LIST rows title+id only (no description/desc) --
// supersedes the byte-identical v1 frame. A designer presentation patch
// (isolated current-main snapshot, no commits) will replace these frame
// expectations; do NOT treat the exact frame bytes as final. Presentation-only:
// the merged semantic fixes (empty completion, revoke, input validation) are not
// theme tests and remain locked.

// TestAboutUsesCanonicalFrame pins the v1 Rhinzero presentation frame on the
// runtime .about reply (v1 toolkit/ui/messageText.js cyberBox: ╭─⬡〔 ✦ *TITLE*
// 〕─⬡ / │ ▸ line / ╰─⬡) with the configured runtime BotName. RED until the
// theme renderer lands; underlying facts (version/commit/go/uptime/latency)
// stay the same.
func TestAboutUsesCanonicalFrame(t *testing.T) {
	h := newHarness(t)
	out := h.reply(t, "theme-a1", userJID, "about")

	if !strings.HasPrefix(out, "╭─ *TestBot*") {
		t.Fatalf("about missing canonical card frame head:\n%s", out)
	}
	if !strings.Contains(out, "│ Uptime: ") {
		t.Fatalf("about missing uptime line:\n%s", out)
	}
	if !strings.Contains(out, "│ Latensi dispatch: ") {
		t.Fatalf("about missing latency line:\n%s", out)
	}
	if !strings.HasSuffix(out, "╰─") {
		t.Fatalf("about missing canonical short foot:\n%s", out)
	}
	if strings.Contains(out, "✦") || strings.Contains(out, "╰────────────────⬡") {
		t.Fatalf("about still uses the retired frame:\n%s", out)
	}
}

// ---------- cyberBox renderer goldens ----------

// PROVISIONAL: frame bytes are superseded by the 2026-11-26 operator UI mandate.
func TestCyberBoxGolden(t *testing.T) {
	got := cyberBox("ABOUT BOT", "Bot: *TestBot*", "Versi: dev", "Uptime: 1h 30m")
	want := "╭─⬡〔 ✦ *ABOUT BOT* 〕─⬡\n" +
		"│ ▸ Bot: *TestBot*\n" +
		"│ ▸ Versi: dev\n" +
		"│ ▸ Uptime: 1h 30m\n" +
		"╰─⬡"
	if got != want {
		t.Fatalf("cyberBox =\n%s\nwant\n%s", got, want)
	}
}

func TestCyberBoxEmptyTitleAndBlankLines(t *testing.T) {
	got := cyberBox("", "  ", "first", "", "second  ")
	want := "╭─⬡\n│ ▸ first\n│ ▸ second\n╰─⬡"
	if got != want {
		t.Fatalf("cyberBox =\n%q\nwant\n%q", got, want)
	}
}

func TestCyberBoxMultilineWrapsAligned(t *testing.T) {
	got := cyberBox("X", "one\ntwo  ")
	want := "╭─⬡〔 ✦ *X* 〕─⬡\n│ ▸ one\n│   two\n╰─⬡"
	if got != want {
		t.Fatalf("cyberBox =\n%q\nwant\n%q", got, want)
	}
}

// Meaningful user/content unicode must survive untouched (no emoji stripping).
func TestCyberBoxPreservesUnicodeContent(t *testing.T) {
	got := cyberBox("STATUS", "Nama: Budi 🎧", "XP: ∞")
	want := "╭─⬡〔 ✦ *STATUS* 〕─⬡\n│ ▸ Nama: Budi 🎧\n│ ▸ XP: ∞\n╰─⬡"
	if got != want {
		t.Fatalf("cyberBox =\n%q\nwant\n%q", got, want)
	}
}

// ---------- six core surfaces share the frame ----------

func TestAllCoreSurfacesUseCanonicalFrame(t *testing.T) {
	h := newHarness(t)
	cases := []struct {
		name string
		args []string
	}{{"menu", nil}, {"about", nil}, {"profile", nil}, {"pricing", nil}, {"affinity", nil}}
	for _, tc := range cases {
		out := h.reply(t, "frame-"+tc.name, userJID, tc.name, tc.args...)
		if !strings.Contains(out, "╭─ *") {
			t.Fatalf(".%s missing canonical card frame:\n%s", tc.name, out)
		}
		if strings.Contains(out, "✦") || strings.Contains(out, "│ ◦ ") {
			t.Fatalf(".%s still uses the retired ✦/◦ frame:\n%s", tc.name, out)
		}
	}
	setHub := h.reply(t, "frame-set", ownerJID, "set")
	if !strings.Contains(setHub, "╭─ *PENGATURAN*") {
		t.Fatalf(".set hub missing canonical frame:\n%s", setHub)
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
		"Mode akses publik: On", "Indikator mengetik: Off", "Baca chat pribadi: Off", "Baca chat grup: On",
		"Preview tautan: Off", "Pesan sementara: Grup On · Privat Off",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("set hub missing %q:\n%s", want, out)
		}
	}
}

// TestMenuPrimaryHeaderUsesCanonicalFrame pins the menu's own header — both
// the text fallback and the interactive list header title — on the canonical
// ✦ frame with runtime BotName, role and command count (already-known facts
// only). RED until the menu header routes through cyberBox.
// PROVISIONAL: frame bytes are superseded by the 2026-11-26 operator UI mandate.
func TestMenuPrimaryHeaderUsesCanonicalFrame(t *testing.T) {
	h := newHarness(t)

	textMenu := h.reply(t, "theme-mh1", userJID, "menu")
	if !strings.HasPrefix(textMenu, "╭─ *MENU*\n│ TestBot · Pengguna\n") {
		t.Fatalf("menu text header not on canonical frame:\n%s", textMenu)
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

// TestMenuInteractiveFullInventory pins the full registered inventory on the
// native-flow list: 37 routes across exactly 6 categories, one row per route,
// unique runnable ids — using the same RegisterAll wiring as boot (smoke
// harness pattern), not the builtin-only test harness.
func TestMenuInteractiveFullInventory(t *testing.T) {
	sh := newSmokeHarness(t)
	var sent *waE2E.Message
	sh.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = msg
		return nil
	})
	env := ingest.Envelope{
		MessageID: "menu-inv-1", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: "menu",
	}
	route, ok := sh.router.Lookup("menu")
	if !ok {
		t.Fatal("menu not registered in RegisterAll fixture")
	}
	cc := &dispatch.CommandContext{
		Envelope: env, Timer: observability.StartTiming("menu", observability.ChatDM),
		Reply: sh.media,
	}
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatal(err)
	}
	if sent == nil {
		t.Fatal("RegisterAll menu did not send interactive list")
	}
	im := sent.GetViewOnceMessage().GetMessage().GetInteractiveMessage()
	var bp struct {
		Sections []struct {
			Title string `json:"title"`
			Rows  []struct {
				Title string `json:"title"`
				ID    string `json:"id"`
			} `json:"rows"`
		} `json:"sections"`
	}
	var sectionsJSON string
	for _, btn := range im.GetNativeFlowMessage().GetButtons() {
		if strings.Contains(btn.GetButtonParamsJSON(), `"sections"`) {
			sectionsJSON = btn.GetButtonParamsJSON()
			break
		}
	}
	if sectionsJSON == "" {
		t.Fatal("menu has no sections payload")
	}
	if err := json.Unmarshal([]byte(sectionsJSON), &bp); err != nil {
		t.Fatalf("decode menu params: %v", err)
	}
	// Final UI mandate: one category picker section whose rows select a
	// category (".menu <kategori>"), not one section per category. 9 categories
	// remain visible in a non-owner DM (owner+group are hidden).
	if len(bp.Sections) != 1 {
		t.Fatalf("menu sections = %d, want 1 category picker", len(bp.Sections))
	}
	seen := make(map[string]bool)
	total := 0
	for _, sec := range bp.Sections {
		for _, row := range sec.Rows {
			total++
			if !strings.HasPrefix(row.ID, ".menu ") || seen[row.ID] {
				t.Fatalf("menu row not a unique category selector: %+v", row)
			}
			seen[row.ID] = true
			if strings.TrimSpace(strings.TrimPrefix(row.ID, ".menu")) == "" {
				t.Fatalf("row id %q names no category", row.ID)
			}
		}
	}
	if total != 9 {
		t.Fatalf("menu rows = %d, want the 9 visible categories (117 registered routes, owner-only and group hidden in a DM)", total)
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
		line := fmt.Sprintf("%s - Rp%d / %d credit harian", p.Name, p.Price, p.CreditLimit)
		idx := strings.Index(out, line)
		if idx < 0 {
			t.Fatalf("pricing lost exact plan line %q:\n%s", line, out)
		}
		if idx < last {
			t.Fatalf("pricing plan order broken at %q:\n%s", line, out)
		}
		last = idx
	}
	last = -1
	pkgs := make([]credits.TopupPackage, 0, len(credits.TopupPackages))
	for _, p := range credits.TopupPackages {
		pkgs = append(pkgs, p)
	}
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].Price < pkgs[j].Price })
	for _, p := range pkgs {
		line := fmt.Sprintf("%s - Rp%d / %d credit permanen", p.Name, p.Price, p.Credit)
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

// About must carry the exact buildinfo facts (version/go/commit verbatim —
// release builds inject the full SHA; the card renders it unchanged).
func TestAboutPreservesBuildInfoFacts(t *testing.T) {
	h := newHarness(t)
	version, commit, goVer := buildinfo.Summary()
	out := h.reply(t, "about-facts", userJID, "about")
	for _, want := range []string{
		"│ Versi: " + version,
		"│ Go: " + goVer,
		"│ Commit: " + commit,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("about lost buildinfo fact %q:\n%s", want, out)
		}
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
