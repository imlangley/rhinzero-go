// ui_text.go — the one WhatsApp text theme for user-facing command output.
//
// WhatsApp-native formatting inside one light frame: *bold* headings, _italic_
// hints and `inline` commands. No arrows, emoji or pseudo-fonts; the middle dot
// separates facts inside a line. One blank line separates blocks and a hint
// appears once per reply.
//
// Card shape:
//
//	╭─ *HEADING*
//	│ Label: value
//	│ - list row
//	╰─
package commands

import (
	"strings"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/mention"
)

// uiCard renders one card in the shared WhatsApp-native theme: bold heading,
// native bullet rows, italic hints, quotes and monospace left untouched.
// Empty rows are skipped so callers can pass optional lines without branching.
func uiCard(heading string, rows ...string) string {
	heading = strings.TrimSpace(heading)
	lines := make([]string, 0, 1+len(rows))
	if heading != "" {
		lines = append(lines, "*"+heading+"*")
	}
	for _, row := range rows {
		if row == "" {
			continue
		}
		for line := range strings.SplitSeq(row, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			lines = append(lines, uiCardLine(trimmed))
		}
	}
	return strings.Join(lines, "\n")
}

func uiCardLine(line string) string {
	if strings.HasPrefix(line, "- ") {
		body := strings.TrimSpace(strings.TrimPrefix(line, "- "))
		if label, value, ok := resultCardSplitFact(body); ok {
			return resultCardFact(label, value)
		}
		return line
	}
	switch {
	case strings.HasPrefix(line, "> "), strings.HasPrefix(line, "! "),
		strings.HasPrefix(line, "```"), strings.HasPrefix(line, "`"),
		strings.HasPrefix(line, "_") && strings.HasSuffix(line, "_") && len(line) > 2,
		strings.HasPrefix(line, "*") && strings.HasSuffix(line, "*") && len(line) > 2:
		return line
	}
	if label, value, ok := resultCardSplitFact(line); ok {
		return resultCardFact(label, value)
	}
	return "- " + line
}

// uiFact renders one "Label: value" row; an empty value collapses to the label
// so no dangling colon reaches the chat.
func uiFact(label, value string) string {
	if value == "" {
		return label
	}
	return label + ": " + value
}

// uiItem renders one list row inside a card. Rows stay undecorated past the
// single marker so long command names wrap cleanly on a phone.
func uiItem(text string) string { return "- " + text }

// uiCommand renders a copy-pasteable command in WhatsApp inline monospace.
func uiCommand(command string) string { return "`" + command + "`" }

// clampRunes bounds one list-row description so a long provider text cannot
// force the card into extra continuation lines. The marker is ASCII.
func clampRunes(s string, n int) string {
	// RuneCountInString counts each invalid byte as one rune, matching []rune.
	// The no-truncation path stays byte-exact for invalid UTF-8.
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	if n <= 3 {
		return string(r[:n])
	}
	return string(r[:n-3]) + "..."
}

// maskJIDUser hides the middle of a phone number for user-facing cards:
// 628123456789 → 6281****89. An explicit LID (any numeric form) and any other
// non-phone user part never reach the card raw: they fall back to the neutral
// label instead of printing a number.
func maskJIDUser(jid string) string {
	if strings.HasSuffix(mention.Canonical(jid), "@lid") {
		return mention.Label(jid, "")
	}
	user := jidUser(jid)
	if !isDigits(user) {
		return mention.Label(jid, "")
	}
	r := []rune(user)
	if len(r) <= 6 {
		return user
	}
	return string(r[:4]) + "****" + string(r[len(r)-2:])
}

// uiNote renders a closing hint in WhatsApp italics. One line only; it is a
// footnote, not a second card.
func uiNote(text string) string { return "_" + strings.TrimSpace(text) + "_" }

// uiWarn marks a recoverable user error with the next step on its own line.
// Plain ASCII only: the theme allows no decorative non-ASCII.
func uiWarn(text string) string { return "! " + strings.TrimSpace(text) }

// uiJoin stacks cards with one blank line between them.
func uiJoin(cards ...string) string {
	kept := make([]string, 0, len(cards))
	for _, card := range cards {
		if card != "" {
			kept = append(kept, card)
		}
	}
	return strings.Join(kept, "\n\n")
}

// botDisplayName returns the configured brand, or the default product name.
func (dp *Deps) botDisplayName() string {
	if dp.Config != nil {
		if snap := dp.Config.Snapshot(); snap != nil && snap.BotName != "" {
			return snap.BotName
		}
	}
	return "Rhinzero"
}
