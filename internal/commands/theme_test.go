package commands

import (
	"strings"
	"testing"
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
	if !strings.Contains(out, "│ ▸ Latensi: ") {
		t.Fatalf("about missing latency line:\n%s", out)
	}
	if !strings.HasSuffix(out, "╰─⬡") {
		t.Fatalf("about missing canonical short foot:\n%s", out)
	}
	if strings.Contains(out, "ℹ️") || strings.Contains(out, "╰────────────────⬡") {
		t.Fatalf("about still uses the old plain/long frame:\n%s", out)
	}
}
