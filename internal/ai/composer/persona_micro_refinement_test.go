package composer

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// These are prompt-composition checks, not proof of live model behavior. Every
// path must carry both clarified contracts; only the full-persona paths carry
// the expanded name-introduction guidance.
func TestPersonaSocialIntentContractsOnEveryPath(t *testing.T) {
	for _, path := range allPromptPaths() {
		sys := systemText(t, mustCompose(t, ComposeInput{Path: path, Cache: newTestCache(t)}))
		for _, want := range []string{
			"When they invite a joke, roast or rant, let it land",
			"do not append unrequested tips",
			"volunteer storage/memory limits",
			"answer a relevant question honestly",
		} {
			if !strings.Contains(sys, want) {
				t.Errorf("path %v missing clarified contract %q", path, want)
			}
		}
		if path == ai.PathDirectDefault || path == ai.PathDirectOffline || path == ai.PathFinalSynthesis {
			for _, want := range []string{
				"Introducing a name or simple preference needs no storage disclaimer",
				"without promising permanence",
				"If they explicitly request an explanation, translation, verification or a practical plan",
			} {
				if !strings.Contains(sys, want) {
					t.Errorf("full path %v missing guidance %q", path, want)
				}
			}
		}
	}
}
