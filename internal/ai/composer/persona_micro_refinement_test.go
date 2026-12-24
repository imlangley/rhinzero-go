package composer

import (
	"strings"
	"testing"
)

// These are prompt-composition checks, not proof of live model behavior.
func TestPersonaSocialIntentContractsOnEveryPath(t *testing.T) {
	for _, path := range allPromptPaths() {
		sys := systemText(t, mustCompose(t, ComposeInput{Path: path, Cache: newTestCache(t)}))
		for _, want := range []string{
			"Jokes harus lahir dari detail obrolan itu",
			"ngasih nasehat kalo ga diminta",
			"Soal ingatan lu jangan dibahas kalo ga ditanya",
			"jangan janji inget selamanya",
		} {
			if !strings.Contains(sys, want) {
				t.Errorf("path %v missing clarified contract %q", path, want)
			}
		}
	}
}
