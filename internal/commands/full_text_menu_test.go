package commands

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
)

// The full text menu exists for users whose WhatsApp shows no buttons, so both
// routes must print every category and command in plain text, in full.
func TestFullTextMenuListsEveryCommandUntruncated(t *testing.T) {
	for _, tc := range []struct {
		name           string
		owner, inGroup bool
	}{
		{"owner group", true, true}, {"owner private", true, false},
		{"member group", false, true}, {"member private", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var texts []string
			for _, command := range []string{"allmenu", "menuall"} {
				h := fullInventoryHarness(t)
				h.deps.InteractiveSender = interactiveSenderFunc(func(context.Context, string, *waE2E.Message) error {
					t.Fatalf(".%s sent a button or list", command)
					return nil
				})
				env := uxEnvelope(command)
				env.IsGroup = tc.inGroup
				if err := invokeUX(t, h, env, tc.owner); err != nil {
					t.Fatal(err)
				}
				if len(h.msgr.replies) != 1 {
					t.Fatalf(".%s sent %d messages, want 1", command, len(h.msgr.replies))
				}
				text := h.msgr.replies[0]
				assertFullTextMenu(t, h, text, tc.owner, tc.inGroup)
				texts = append(texts, text)
			}
			if texts[0] != texts[1] {
				t.Fatal(".allmenu and .menuall differ")
			}
		})
	}
}

func assertFullTextMenu(t *testing.T, h *harness, text string, owner, inGroup bool) {
	t.Helper()
	lines := strings.Split(text, "\n")
	for _, cat := range h.router.Categories() {
		for _, cmd := range cat.Commands {
			row := uiItem(menuCommandRow("!", cmd))
			listed := slices.ContainsFunc(lines, func(line string) bool {
				return line == row || strings.HasPrefix(line, row+" · juga ")
			})
			if want := owner || !cmd.OwnerOnly; listed != want {
				t.Errorf("command %q listed=%v, want %v", cmd.Name, listed, want)
			}
		}
	}
	if got := strings.Contains(text, "*Grup (khusus di dalam grup)*"); got == inGroup {
		t.Errorf("group-only note shown=%v with inGroup=%v", got, inGroup)
	}
	seen := map[string]bool{}
	for _, line := range lines {
		if strings.HasPrefix(line, "*") {
			if seen[line] {
				t.Errorf("heading repeated: %s", line)
			}
			seen[line] = true
		} else if line != "" && !strings.HasPrefix(line, "- ") {
			t.Errorf("line outside the bullet format: %q", line)
		}
	}
	if m := regexp.MustCompile(`\.\.\.|…|menu all\b|(?m)^- \d+\. `).FindString(text); m != "" {
		t.Errorf("full menu contains %q", m)
	}
	assertThemeCodepoints(t, "full menu", text)
}

// Aliases that act as their own command must be readable too, and the table
// must not outlive the aliases it names.
func TestFullTextMenuShowsDistinctAliases(t *testing.T) {
	h := fullInventoryHarness(t)
	text := renderFullMenu("!", true, visibleMenuCategories(h.router, true, true))
	for name, companions := range menuCompanions {
		for _, companion := range companions {
			route, ok := h.router.Lookup(companion)
			if !ok || route.Spec.Name != name {
				t.Errorf("%q is not an alias of %q", companion, name)
			}
			if !strings.Contains(text, uiCommand("!"+companion)) {
				t.Errorf("full menu omits %q", companion)
			}
		}
	}
	for name := range menuVariantSynonyms {
		route, ok := h.router.Lookup(name)
		if !ok || len(route.Spec.Aliases) == 0 {
			t.Errorf("%q has no variants", name)
		}
	}
	if strings.Contains(text, uiCommand("!jernihinvideo")) {
		t.Error("plain synonyms belong in .menu help")
	}
}

// ".menu all" is retired: it is an unknown category, and nothing the bot shows
// or offers points at it.
func TestMenuAllIsNoLongerACommand(t *testing.T) {
	h := fullInventoryHarness(t)
	var sent []*waE2E.Message
	h.deps.InteractiveSender = interactiveSenderFunc(func(_ context.Context, _ string, msg *waE2E.Message) error {
		sent = append(sent, msg)
		return nil
	})
	if err := invokeUX(t, h, uxEnvelope("menu", "all"), true); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 0 || len(h.msgr.replies) != 1 {
		t.Fatalf("interactive=%d text=%d, want one text reply", len(sent), len(h.msgr.replies))
	}
	reply := h.msgr.replies[0]
	if strings.Contains(reply, "*Semua Menu*") || !strings.Contains(reply, `kategori "all"`) || !strings.Contains(reply, "`!allmenu`") {
		t.Fatalf(".menu all reply:\n%s", reply)
	}
	if err := invokeUX(t, h, uxEnvelope("menu"), true); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("menu pickers = %d, want 1", len(sent))
	}
	wire, err := json.Marshal(sent[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "menu all") || !strings.Contains(string(wire), "allmenu") {
		t.Fatal("menu picker still offers .menu all, or lost .allmenu")
	}
	for _, route := range h.router.Routes() {
		for _, copy := range append([]string{route.Spec.Description}, TutorialUsage(route.Spec)...) {
			if strings.Contains(copy, "menu all") {
				t.Errorf("%s still mentions .menu all: %q", route.Spec.Name, copy)
			}
		}
	}
}

// The text menu prints category labels, so typing a label must open it.
func TestMenuCategoryAcceptsItsLabel(t *testing.T) {
	h := fullInventoryHarness(t)
	for _, cat := range visibleMenuCategories(h.router, true, true) {
		label := menuCategoryLabel(cat.Category)
		env := uxEnvelope("menu", strings.Fields(label)...)
		env.IsGroup = true
		if err := invokeUX(t, h, env, true); err != nil {
			t.Fatal(err)
		}
		if got := h.msgr.replies[len(h.msgr.replies)-1]; !strings.HasPrefix(got, "*Menu "+label+"*\n") {
			t.Errorf(".menu %s = %.80q", label, got)
		}
	}
	private := uxEnvelope("menu", "grup")
	if err := invokeUX(t, h, private, true); err != nil {
		t.Fatal(err)
	}
	if got := h.msgr.replies[len(h.msgr.replies)-1]; !strings.Contains(got, "di dalam grup") || !strings.Contains(got, "`!allmenu`") {
		t.Errorf("private .menu grup = %q", got)
	}
}
