package composer

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// Every prompt path carries the capability rules, so a direct answer and a
// tool-planning turn use the same direct-offer vs manual-trigger boundary.
func TestCapabilitiesBlockDirectOfferVsManualOnAllPaths(t *testing.T) {
	for _, path := range allPromptPaths() {
		msgs, err := Compose(ComposeInput{Path: path, Capabilities: "- maker: .soundsticker"})
		if err != nil {
			t.Fatalf("Compose(%d): %v", path, err)
		}
		sys := systemText(t, msgs)
		for _, want := range []string{
			"do or offer it directly",
			"never tell the user to run the command by hand",
			"If none is offered",
			"give the manual trigger instead; do not claim it ran",
			"Only tools listed this turn are callable",
			"never claim a hidden/absent tool, extra provider/vision call, or permission you lack",
		} {
			if !strings.Contains(sys, want) {
				t.Errorf("path %d missing direct/manual rule %q", path, want)
			}
		}
		if strings.Contains(sys, "web_crawl") {
			t.Errorf("path %d advertised web_crawl", path)
		}
	}
}

// A tool offered on the planning turn is named only from the filtered catalog;
// an absent permission/tool never appears as callable, and an unmapped tool is
// acknowledged without inventing a family.
func TestPlanningToolsStayBoundedToOfferedCatalog(t *testing.T) {
	msgs, err := Compose(ComposeInput{
		Path: ai.PathToolPlanning,
		Tools: []ai.ToolSpec{
			{Name: "action_remind", Description: "remind tool"},
			{Name: "action_rhinapi_info_cuaca", Description: "weather tool"},
		},
		Capabilities: "- personal: .remind",
	})
	if err != nil {
		t.Fatal(err)
	}
	sys := systemText(t, msgs)
	for _, want := range []string{
		"- Reminder: reminder (scope pengirim).",
		"Tool lain ditawarkan: 1; lihat [AVAILABLE TOOL CAPABILITIES] dan schema.",
		"- action_rhinapi_info_cuaca:",
		"[TOOL USAGE]",
	} {
		if !strings.Contains(sys, want) {
			t.Errorf("planning prompt missing %q:\n%s", want, sys)
		}
	}
	for _, absent := range []string{
		"action_kick", "action_checklist", "Aksi admin grup", "Olah media",
		"web_search(", "web_fetch(", "time_current_time(", "web_crawl",
	} {
		if strings.Contains(sys, absent) {
			t.Errorf("planning prompt advertises unavailable %q", absent)
		}
	}
}
