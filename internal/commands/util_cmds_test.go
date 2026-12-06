package commands

import (
	"strings"
	"testing"
)

// TestUtilUnavailableCopyHidesEnvNames proves the regular-member hints name the
// feature instead of the credential behind it.
func TestUtilUnavailableCopyHidesEnvNames(t *testing.T) {
	for name, msg := range map[string]string{
		"upload": uploadUnavailableHint,
		"lyrics": errLyricsUnconfigured.Error(),
	} {
		for _, banned := range []string{"TERMAI", "XTERM", "API_KEY"} {
			if strings.Contains(msg, banned) {
				t.Errorf("%s copy %q still names %q", name, msg, banned)
			}
		}
	}
}
