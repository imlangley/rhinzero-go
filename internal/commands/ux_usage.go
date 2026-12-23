package commands

import (
	"strings"
)

// Inputs here are author-written labels and literal, prefixed examples.
func usageText(desc string, examples, alts []string) string {
	out := uiJoin(resultCardLabel(desc), usageSteps(examples...))
	if len(alts) > 0 {
		rendered := make([]string, len(alts))
		for i, alt := range alts {
			rendered[i] = usageExample(alt)
		}
		out = uiJoin(out, "*Alternatif*: "+strings.Join(rendered, ", "))
	}
	return out
}

// commandUsage is the one help card: what the command does, then how to type it.
func commandUsage(desc string, examples ...string) string {
	return usageText(desc, examples, nil)
}

func usageSteps(examples ...string) string {
	lines := make([]string, 0, len(examples)+1)
	lines = append(lines, uiBold("Cara Pakai"))
	for _, example := range examples {
		lines = append(lines, "- "+usageExample(example))
	}
	return strings.Join(lines, "\n")
}

// usageExample keeps a trailing "(note)" outside the copyable command.
func usageExample(example string) string {
	if i := strings.LastIndex(example, " ("); i > 0 && strings.HasSuffix(example, ")") {
		return uiCommand(example[:i]) + example[i:]
	}
	return uiCommand(example)
}

func mediaUsage(kind, command string) string {
	return uiJoin(uiBold("Cara Pakai"), uiSteps("Lampirkan atau balas "+kind+".", "Ketik "+uiCommand(command)+"."))
}
