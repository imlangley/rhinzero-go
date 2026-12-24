package commands

import "testing"

func TestExtraAliasesReachTheirCommand(t *testing.T) {
	f := newLocalBenchFixture(t)
	for name, aliases := range extraAliases {
		for _, a := range aliases {
			if r, ok := f.router.Lookup(a); !ok || r.Spec.Name != name {
				t.Errorf("alias %q does not reach %q", a, name)
			}
		}
	}
	// The download handler picks its output from the word, so a synonym must
	// reach it as the command name; a real alias must stay as typed.
	for typed, want := range map[string]string{"yta": "ytmp3", "ytvn": "playvn", "editgambar": "imageedit", "add": "add", "kick": "kick", "nope": "nope"} {
		if got := f.router.Canonical(typed); got != want {
			t.Errorf("Canonical(%q) = %q, want %q", typed, got, want)
		}
	}
}
