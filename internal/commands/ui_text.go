// ui_text.go — the one WhatsApp text theme for user-facing command output.
//
// WhatsApp-native formatting: *bold* headings/labels, _italic_ hints and notes,
// `inline` commands, "> " blockquotes, "- " bullets and "1. " numbered steps.
// No box frames, arrows, emoji or pseudo-fonts; the middle dot separates facts
// inside a line. One blank line separates blocks and a hint appears once per
// reply.
//
// Card shape:
//
//	*HEADING*
//	- *Label*: value
//	- list row
//	_hint_
package commands

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// The two sentences for a feature that cannot run right now, appended to what is
// missing: NotReady fixes itself, NotEnabled needs the owner.
const (
	NotReady   = " belum siap nih, coba lagi bentar ya."
	NotEnabled = " belum aktif nih, bilang owner ya buat ngaktifinnya."
)

func uiCard(heading string, rows ...string) string {
	heading = strings.TrimSpace(heading)
	lines := make([]string, 0, 1+len(rows))
	if heading != "" {
		lines = append(lines, "*"+heading+"*")
	}
	inCode := false
	for _, row := range rows {
		for line := range strings.SplitSeq(row, "\n") {
			trimmed := strings.TrimSpace(line)
			if inCode {
				lines = append(lines, line)
				if strings.Count(trimmed, "```")%2 == 1 {
					inCode = false
				}
				continue
			}
			if strings.HasPrefix(trimmed, "```") {
				if strings.Count(trimmed, "```")%2 == 1 {
					inCode = true
				}
				lines = append(lines, line)
				continue
			}
			if trimmed == "" {
				if len(lines) > 0 && lines[len(lines)-1] != "" {
					lines = append(lines, "")
				}
				continue
			}
			lines = append(lines, uiCardLine(trimmed))
		}
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}

func isOrderedListLine(line string) bool {
	number, rest, ok := strings.Cut(line, ". ")
	if !ok || number == "" || rest == "" {
		return false
	}
	for _, r := range number {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func uiCardLine(line string) string {
	if strings.HasPrefix(line, "- ") {
		body := strings.TrimSpace(strings.TrimPrefix(line, "- "))
		if isOrderedListLine(body) {
			return body
		}
		if label, value, ok := resultCardSplitFact(body); ok {
			return resultCardFact(label, value)
		}
		return line
	}
	switch {
	case strings.HasPrefix(line, "> "), strings.HasPrefix(line, "! "), isOrderedListLine(line),
		strings.HasPrefix(line, "```"), strings.HasPrefix(line, "`"),
		strings.HasPrefix(line, "_") && strings.HasSuffix(line, "_") && len(line) > 2,
		strings.HasPrefix(line, "~") && strings.HasSuffix(line, "~") && len(line) > 2,
		strings.HasPrefix(line, "*") && strings.HasSuffix(line, "*") && len(line) > 2:
		return line
	}
	if label, value, ok := resultCardSplitFact(line); ok {
		return resultCardFact(label, value)
	}
	return "- " + line
}

func uiFact(label, value string) string {
	label = resultCardLabel(strings.TrimSpace(label))
	if label == "" {
		return strings.TrimSpace(value)
	}
	if value == "" {
		return "- *" + label + "*"
	}
	return "*" + label + "*: " + value
}

func uiItem(text string) string {
	if isOrderedListLine(text) {
		return text
	}
	return "- " + text
}
func uiCommand(command string) string { return "`" + command + "`" }
func clampRunes(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	if n <= 3 {
		return string(r[:n])
	}
	return string(r[:n-3]) + "..."
}
func maskJIDUser(jid string) string {
	if strings.HasSuffix(mention.Canonical(jid), "@lid") {
		return mention.Label(jid, "")
	}
	user := jidUser(jid)
	if !ingest.AllDigits(user) {
		return mention.Label(jid, "")
	}
	r := []rune(user)
	if len(r) <= 6 {
		return user
	}
	return string(r[:4]) + "****" + string(r[len(r)-2:])
}
func uiNote(text string) string { return "_" + strings.TrimSpace(text) + "_" }
func uiWarn(text string) string { return "! " + strings.TrimSpace(text) }
func uiBold(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	return "*" + text + "*"
}
func uiSteps(items ...string) string {
	lines := make([]string, 0, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item != "" {
			lines = append(lines, fmt.Sprintf("%d. %s", len(lines)+1, item))
		}
	}
	return strings.Join(lines, "\n")
}
func uiQuote(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = "> " + strings.TrimSpace(line)
	}
	return strings.Join(lines, "\n")
}
func uiJoin(cards ...string) string {
	kept := make([]string, 0, len(cards))
	for _, card := range cards {
		if card != "" {
			kept = append(kept, card)
		}
	}
	return strings.Join(kept, "\n\n")
}
func (dp *Deps) botDisplayName() string {
	if dp.Config != nil {
		if snap := dp.Config.Snapshot(); snap != nil && snap.BotName != "" {
			return snap.BotName
		}
	}
	return "Rhinzero"
}
