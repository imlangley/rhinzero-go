// ui_text.go — the one WhatsApp text theme for user-facing command output.
//
// The frame is the only decoration: one box-drawing family plus the middle dot
// separator. No emoji, no arrows, no geometric shapes, no pseudo-fonts;
// WhatsApp-native *bold* marks the card heading and monospace marks commands.
// v2 deliberately does not copy the v1 frame (v1 used a different glyph set per
// screen), only its card idea.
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
)

// uiCard renders one card. Empty rows are skipped so callers can pass optional
// lines without branching. The heading is wrapped in WhatsApp bold; pass the
// brand verbatim, pass an uppercase label for section cards.
func uiCard(heading string, rows ...string) string {
	heading = strings.TrimSpace(heading)
	var b strings.Builder
	b.WriteString("╭─")
	if heading != "" {
		b.WriteString(" *")
		b.WriteString(heading)
		b.WriteString("*")
	}
	for _, row := range rows {
		if row == "" {
			continue
		}
		// A caller-supplied multiline row still frames every logical line.
		for _, line := range strings.Split(row, "\n") {
			b.WriteString("\n│ ")
			b.WriteString(line)
		}
	}
	b.WriteString("\n╰─")
	return b.String()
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

// uiCommand renders a copy-pasteable command in WhatsApp monospace.
func uiCommand(command string) string { return "```" + command + "```" }

// clampRunes bounds one list-row description so a long provider text cannot
// force the card into extra continuation lines. The marker is ASCII.
func clampRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n || n <= 0 {
		return s
	}
	if n <= 3 {
		return string(r[:n])
	}
	return string(r[:n-3]) + "..."
}

// maskJIDUser hides the middle of a phone number for user-facing cards:
// 628123456789 → 6281****89. Opaque LIDs pass through unchanged.
func maskJIDUser(jid string) string {
	user := jidUser(jid)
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
// Plain ASCII only: the theme allows no decorative non-ASCII beyond the frame.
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
