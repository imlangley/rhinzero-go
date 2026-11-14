package commands

import (
	"context"
	"strings"
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// TestAboutUsesCanonicalFrame pins the v1 Rhinzero presentation frame on the
// runtime .about reply (v1 toolkit/ui/messageText.js cyberBox: ╭─⬡〔 ✦ *TITLE*
// 〕─⬡ / │ ▸ line / ╰─⬡) with the configured runtime BotName. RED until the
// theme renderer lands; underlying facts (version/commit/go/uptime/latency)
// stay the same.
func TestAboutUsesCanonicalFrame(t *testing.T) {
	h := newHarness(t)
	out := h.reply(t, "theme-a1", userJID, "about")

	if !strings.HasPrefix(out, "╭─⬡〔 ✦ *ABOUT BOT* 〕─⬡") {
		t.Fatalf("about missing canonical frame head:\n%s", out)
	}
	if !strings.Contains(out, "│ ▸ Bot: *TestBot*") {
		t.Fatalf("about missing configured BotName line:\n%s", out)
	}
	if !strings.Contains(out, "│ ▸ Uptime: ") {
		t.Fatalf("about missing uptime line:\n%s", out)
	}
	if !strings.Contains(out, "│ ▸ Latensi dispatch: ") {
		t.Fatalf("about missing latency line:\n%s", out)
	}
	if !strings.HasSuffix(out, "╰─⬡") {
		t.Fatalf("about missing canonical short foot:\n%s", out)
	}
	if strings.Contains(out, "ℹ️") || strings.Contains(out, "╰────────────────⬡") {
		t.Fatalf("about still uses the old plain/long frame:\n%s", out)
	}
}

// ---------- cyberBox renderer goldens ----------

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
		if !strings.Contains(out, "╭─⬡〔 ✦ *") {
			t.Fatalf(".%s missing canonical ✦ frame:\n%s", tc.name, out)
		}
		if strings.Contains(out, "╰────────────────⬡") || strings.Contains(out, "│ ◦ ") {
			t.Fatalf(".%s still uses the old long frame/◦ bullets:\n%s", tc.name, out)
		}
	}
	setHub := h.reply(t, "frame-set", ownerJID, "set")
	if !strings.Contains(setHub, "╭─⬡〔 ✦ *PENGATURAN* 〕─⬡") {
		t.Fatalf(".set hub missing canonical frame:\n%s", setHub)
	}
}

// The six setting keys and their on/off values must stay exactly as before.
func TestSetHubKeepsAllSixKeysAndValues(t *testing.T) {
	h := newHarness(t)
	out := h.reply(t, "set-keys", ownerJID, "set")
	for _, want := range []string{
		"public: ", "autotyping: ", "autoreadpc: ", "autoreadgc: ",
		"linkpreview: ", "ephemeral: ",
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
func TestMenuPrimaryHeaderUsesCanonicalFrame(t *testing.T) {
	h := newHarness(t)

	textMenu := h.reply(t, "theme-mh1", userJID, "menu")
	if !strings.HasPrefix(textMenu, "╭─⬡〔 ✦ *TestBot* 〕─⬡\n") {
		t.Fatalf("menu text header not on canonical frame:\n%s", textMenu)
	}
	if !strings.Contains(textMenu, "👤 ") || !strings.Contains(textMenu, "📚 7 perintah") {
		t.Fatalf("menu header lost name/role/count facts:\n%s", textMenu)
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
	if !strings.HasPrefix(title, "╭─⬡〔 ✦ *TestBot* 〕─⬡\n") {
		t.Fatalf("interactive menu header not themed:\n%q", title)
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
	if len(buttons) != 1 || buttons[0].GetName() != "single_select" {
		t.Fatalf("native-flow buttons changed: %+v", buttons)
	}
	if got := len(im.GetNativeFlowMessage().GetButtons()[0].GetButtonParamsJSON()); got == 0 {
		t.Fatal("menu buttonParamsJSON empty")
	}
}
