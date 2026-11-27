// badword.go — the global badword guard's pure core (v1
// helpers/eventHub/dispatcher.js:168-183).
package dispatch

import "strings"

// MatchBadwords returns the stored words contained in argText, in list order.
// v1 tests `Data.badwords.filter((a) => args.includes(a))` — a case-SENSITIVE
// substring test on the raw argument text, so a stored "ngentot" does not match
// a user's "NGENTOT". Empty argText never matches.
func MatchBadwords(argText string, words []string) []string {
	if argText == "" {
		return nil
	}
	var hit []string
	for _, w := range words {
		if w != "" && strings.Contains(argText, w) {
			hit = append(hit, w)
		}
	}
	return hit
}

// BadwordRejectText renders the v1 messages.isBadword hint with the matched
// words (id.js:217 `kata *<badword>* dilarang bos`).
func BadwordRejectText(words []string) string {
	return "*Diblokir*: kata " + strings.Join(words, ", ") + " dilarang bos"
}
