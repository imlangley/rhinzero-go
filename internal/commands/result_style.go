// result_style.go - one WhatsApp-native result/card style shared by the bot's
// result surfaces: bold headings/labels, native bullet lists, italic hints,
// quiet prose, and bounded cards whose overflow stays available.
package commands

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	resultCardMaxLines = 5
	resultCardMaxRunes = 420
)

// resultCardFact formats one fact as a native WhatsApp bullet; non-fact prose
// is preserved verbatim.
func resultCardFact(label, value string) string {
	label = resultCardLabel(label)
	value = strings.TrimSpace(value)
	if label == "" || value == "" {
		return ""
	}
	return "- *" + label + "*: " + value
}

func resultCardLabel(label string) string {
	label = strings.TrimSpace(label)
	r := []rune(label)
	if len(r) == 0 {
		return label
	}
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

func resultCardFormatLine(line string) string {
	line = strings.TrimSpace(line)
	if line == "" {
		return ""
	}
	if strings.HasPrefix(line, "- ") {
		body := strings.TrimSpace(strings.TrimPrefix(line, "- "))
		if label, value, ok := resultCardSplitFact(body); ok {
			return resultCardFact(label, value)
		}
		return line
	}
	if strings.HasPrefix(line, "> ") || strings.HasPrefix(line, "```") ||
		strings.HasPrefix(line, "`") || strings.HasPrefix(line, "! ") ||
		(strings.HasPrefix(line, "_") && strings.HasSuffix(line, "_") && len(line) > 2) ||
		(strings.HasPrefix(line, "*") && strings.HasSuffix(line, "*") && len(line) > 2) {
		return line
	}
	if label, value, ok := resultCardSplitFact(line); ok {
		return resultCardFact(label, value)
	}
	return line
}

func resultCardSplitFact(line string) (string, string, bool) {
	idx := strings.Index(line, ": ")
	if idx <= 0 {
		return "", "", false
	}
	if line[idx-1] == ' ' {
		return "", "", false
	}
	label := strings.TrimSpace(line[:idx])
	value := strings.TrimSpace(line[idx+2:])
	if label == "" || value == "" || utf8.RuneCountInString(label) > 28 {
		return "", "", false
	}
	if strings.ContainsAny(label, "*_`>\n") || strings.Contains(label, "://") {
		return "", "", false
	}
	for _, r := range label {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(" /-_().", r) {
			continue
		}
		return "", "", false
	}
	return label, value, true
}

func resultCardWrapLine(line string, limit int) []string {
	if limit <= 0 || utf8.RuneCountInString(line) <= limit {
		return []string{line}
	}
	words := strings.Fields(line)
	if len(words) == 0 {
		return []string{line}
	}
	var out []string
	cur := ""
	for _, word := range words {
		for utf8.RuneCountInString(word) > limit {
			r := []rune(word)
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
			out = append(out, string(r[:limit]))
			word = string(r[limit:])
		}
		candidate := word
		if cur != "" {
			candidate = cur + " " + word
		}
		if utf8.RuneCountInString(candidate) <= limit {
			cur = candidate
			continue
		}
		if cur != "" {
			out = append(out, cur)
		}
		cur = word
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

// resultCardChunks formats a card body and splits it into bounded chunks at
// line boundaries. Every input line survives in some chunk; callers decide
// whether continuation cards fit or must fall back to full text/picker pages.
func resultCardChunks(body string) []string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	var lines []string
	for _, raw := range strings.Split(body, "\n") {
		line := resultCardFormatLine(raw)
		if line == "" {
			continue
		}
		lines = append(lines, resultCardWrapLine(line, resultCardMaxRunes)...)
	}
	if len(lines) == 0 {
		return []string{""}
	}
	var chunks []string
	var current []string
	curRunes := 0
	flush := func() {
		if len(current) == 0 {
			return
		}
		chunks = append(chunks, strings.Join(current, "\n"))
		current = nil
		curRunes = 0
	}
	for _, line := range lines {
		lineRunes := utf8.RuneCountInString(line)
		if len(current) > 0 && (len(current) >= resultCardMaxLines || curRunes+1+lineRunes > resultCardMaxRunes) {
			flush()
		}
		if len(current) > 0 {
			curRunes++
		}
		current = append(current, line)
		curRunes += lineRunes
	}
	flush()
	if len(chunks) == 0 {
		return []string{""}
	}
	return chunks
}
