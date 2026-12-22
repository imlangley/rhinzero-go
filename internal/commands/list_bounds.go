package commands

import (
	"strings"
	"unicode/utf8"
)

// Native-flow single_select lists serialise the complete row set with no
// invented 10-row/page cap: callers send ONE full scrollable list. listRowTitle
// keeps a row's own choice label inside the client's single-line title budget
// (a display clamp, never a list/page row cap and never a reason to drop rows).
const listMaxTitleRunes = 24

// listRowTitle trims and clamps one row title to the client bound. Callers
// with non-distinct long prefixes must disambiguate before calling.
func listRowTitle(title string) string {
	return clampRunes(strings.TrimSpace(title), listMaxTitleRunes)
}

// listRowTitleValue keeps "label · value" when it fits; otherwise it falls
// back to the clamped label. The full value stays in the card body.
func listRowTitleValue(label, value string) string {
	if value != "" {
		if candidate := label + " · " + value; utf8.RuneCountInString(candidate) <= listMaxTitleRunes {
			return strings.TrimSpace(candidate)
		}
	}
	return listRowTitle(label)
}
