// ux_usage.go — one natural Indonesian usage renderer for builtin UX commands
// (v1 toolkit/ui/messageText.js#showUsage parity: description, "cara pake:"
// examples, optional alternatives; one message per input error).
package commands

import (
	"fmt"
	"strings"
)

// usageText renders one standalone usage message. desc is a short casual
// Indonesian phrase; examples are copy-pasteable command shapes (prefix
// included); alts names equivalent commands without the prefix.
func usageText(desc string, examples, alts []string) string {
	var b strings.Builder
	b.WriteString(desc)
	b.WriteString("\n\ncara pake:\n")
	for _, u := range examples {
		fmt.Fprintf(&b, "- %s\n", uiCommand(u))
	}
	if len(alts) > 0 {
		rendered := make([]string, len(alts))
		for i, alt := range alts {
			rendered[i] = uiCommand(alt)
		}
		fmt.Fprintf(&b, "\nalternatif: %s", strings.Join(rendered, ", "))
	}
	return strings.TrimRight(b.String(), "\n")
}
