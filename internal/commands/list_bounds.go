package commands

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// WhatsApp native single-select list bounds: a sent list holds at most 10
// rows and each row title stays within 24 runes. Paginated lists reserve two
// rows for prev/next navigation so the total never exceeds the bound.
const (
	listMaxRows       = 10
	listMaxTitleRunes = 24
	listPageRows      = listMaxRows - 2
)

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

// parseListPageArg parses the pagination token used by list row ids
// ("--page=N"). Malformed values fall back to page 1.
func parseListPageArg(arg string) (int, bool) {
	raw, ok := strings.CutPrefix(strings.TrimSpace(arg), "--page=")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 1 {
		return 1, true
	}
	return n, true
}

func clampListPage(page, pages int) int {
	if pages < 1 || page < 1 {
		return 1
	}
	if page > pages {
		return pages
	}
	return page
}

func listPageCount(total, perPage int) int {
	if total <= 0 {
		return 1
	}
	if perPage < 1 {
		perPage = 1
	}
	return (total + perPage - 1) / perPage
}
