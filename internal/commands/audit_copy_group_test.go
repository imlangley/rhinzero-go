// audit_copy_group_test.go — copy/outcome checks for the group/custom/payload/
// memory/game families: usage text follows the active prefix, renderers emit no
// edge whitespace, and a paid no-work route is a served usage outcome (full
// refund, one hint, no command count). No WA socket, no provider call.
package commands

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// TestAuditCopyRenderersUsePrefix pins that every usage/help renderer takes the
// active command prefix instead of a hardcoded ".".
func TestAuditCopyRenderersUsePrefix(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{"game", gameHelp("!"), "`!game"},
		{"antilink", antilinkUsage("!"), "`!antilink"},
		{"antitoxic", antitoxicUsage("!"), "`!antitoxic"},
		{"setwelcome", setWelcomeUsage("!"), "`!setwelcome"},
		{"schedule", scheduleUsage("!", "schedule"), "`!schedule"},
		{"feature-list", featureListText("!", "on"), "`!on"},
	}
	for _, tc := range cases {
		if !strings.Contains(tc.text, tc.want) {
			t.Fatalf("%s renderer missing %q:\n%s", tc.name, tc.want, tc.text)
		}
	}
}

// TestAuditCopyRenderersHaveNoEdgeWhitespace guards the mechanical copy fix: no
// reply starts/ends with whitespace and no line carries trailing spaces.
func TestAuditCopyRenderersHaveNoEdgeWhitespace(t *testing.T) {
	texts := map[string]string{
		"game":       gameHelp("."),
		"antilink":   antilinkUsage("."),
		"antitoxic":  antitoxicUsage("."),
		"setwelcome": setWelcomeUsage("."),
		"schedule":   scheduleUsage(".", "schedule"),
		"features":   featureListText(".", "on"),
		"invite":     renderInviteInfo(GroupInviteDetail{JID: "1@g.us"}, "Code1"),
		"blacklist":  blacklistReply(false, nil, nil),
	}
	for name, text := range texts {
		if strings.TrimSpace(text) != text {
			t.Fatalf("%s reply has edge whitespace: %q", name, text)
		}
		for _, line := range strings.Split(text, "\n") {
			if line != strings.TrimRight(line, " \t") {
				t.Fatalf("%s reply line has trailing whitespace: %q", name, line)
			}
		}
	}
}

// TestAuditCopyGameWithoutRendererIsRefunded proves a paid no-work route goes
// through the shared UsageError outcome on the REAL dispatcher: full refund,
// exactly one hint, and no command counted.
func TestAuditCopyGameWithoutRendererIsRefunded(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	before := h.balance(t)
	got := h.dispatch(t, "audit-game-norender", "game", ingest.MediaNone, "tetris")
	if got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK (usage is a served outcome)", got)
	}
	if after := h.balance(t); after != before {
		t.Fatalf("balance = %d, want %d (full refund)", after, before)
	}
	if n := h.msgr.replies.Load(); n != 1 {
		t.Fatalf("replies = %d (%q), want exactly one hint", n, h.msgr.texts)
	}
	if !strings.Contains(h.msgr.texts[0], "*Pilihan Game*") {
		t.Fatalf("hint = %q, want the game help", h.msgr.texts[0])
	}
	if n := h.commandCount(t); n != 0 {
		t.Fatalf("command counter = %d, want 0 (usage must not count)", n)
	}
}
