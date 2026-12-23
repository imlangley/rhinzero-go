package commands

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
)

// Native-flow lists preserve every row and its complete semantic label. The
// client may constrain visible width, but data is retained in title/description.
const listMaxTitleRunes = 24

func listRowTitleDescription(title string) (string, string) {
	title = strings.TrimSpace(title)
	if utf8.RuneCountInString(title) <= listMaxTitleRunes {
		return title, ""
	}
	return clampRunes(title, listMaxTitleRunes), title
}

// listMaxHeadingRunes bounds a description used as a section heading. A longer
// description is shortened in the heading and stays complete in its row.
const listMaxHeadingRunes = 60

// listSingleRowSections wraps every row in its own section. A row's distinct
// description becomes its heading; otherwise the heading is the caller's
// purpose plus the row number. A heading never repeats the row title, and a
// complete heading is not repeated below the row. Full labels are preserved.
func listSingleRowSections(purpose string, rows []interactive.ListRow) []interactive.ListSection {
	purpose = strings.TrimSpace(purpose)
	if purpose == "" {
		purpose = "Pilihan"
	}
	counts := make(map[string]int, len(rows))
	for _, row := range rows {
		counts[listHeading(row.Description)]++
	}
	sections := make([]interactive.ListSection, 0, len(rows))
	for i, row := range rows {
		short, full := listRowTitleDescription(row.Title)
		desc := strings.TrimSpace(row.Description)
		heading := listHeading(desc)
		if heading == "" || counts[heading] > 1 || strings.EqualFold(heading, short) {
			heading = fmt.Sprintf("%s %d", purpose, i+1)
		} else if utf8.RuneCountInString(desc) <= listMaxHeadingRunes {
			desc = ""
		}
		switch {
		case desc == "":
			desc = full
		case full != "" && !strings.Contains(desc, full):
			desc = full + " · " + desc
		}
		sections = append(sections, interactive.ListSection{
			Title: heading,
			Rows:  []interactive.ListRow{{Title: short, Description: desc, RowID: row.RowID}},
		})
	}
	return sections
}

// listFactHeadings uses one short fact per row as its heading. An empty or
// repeated fact cannot tell rows apart, so that row gets "<kind> <number>" and
// its fact moves into the returned description instead.
func listFactHeadings(kind string, facts []string) (headings, leftovers []string) {
	counts := make(map[string]int, len(facts))
	for _, fact := range facts {
		counts[fact]++
	}
	headings, leftovers = make([]string, len(facts)), make([]string, len(facts))
	for i, fact := range facts {
		if fact == "" || counts[fact] > 1 {
			headings[i], leftovers[i] = fmt.Sprintf("%s %d", kind, i+1), fact
			continue
		}
		headings[i] = fact
	}
	return headings, leftovers
}

// listDescription joins the parts of a row description that hold text.
func listDescription(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, " · ")
}

func listHeading(description string) string {
	heading := clampRunes(strings.Join(strings.Fields(description), " "), listMaxHeadingRunes)
	first, size := utf8.DecodeRuneInString(heading)
	if size == 0 {
		return ""
	}
	return string(unicode.ToUpper(first)) + heading[size:]
}
