package search

import (
	"regexp"
	"strconv"
	"strings"
)

// Arg parsing ports v1 parseImageSearchOptions / parseResultAmount /
// parseResultPage (helpers/Events/search.js:179-196, toolkit/providers/utils.js:22-31).

var (
	geserRe   = regexp.MustCompile(`(?i)--geser(?:\s+(\d+))?`)
	pageRe    = regexp.MustCompile(`(?i)--page(?:\s+(\d+))?`)
	nsfwRe    = regexp.MustCompile(`(?i)--nsfw\b`)
	confirmRe = regexp.MustCompile(`(?i)--confirm\b`)
)

// MaxPage bounds `--page`. v1's parseResultPage accepted any positive int, so
// `--page 2000000000` overflowed `(page-1)*amount` into a negative offset and
// crashed v1's slice call; the cap keeps the same intent (deep paging) without
// the overflow. 1000 pages x 10 = 10k results is far past any provider's
// reachable depth.
const MaxPage = 1000

// Query is the full parse of one command argument string: the query text, the
// bounded amount/page and the command-layer rating flags. Providers never
// receive a Query — the command layer reads NSFW/Confirm, applies v1's policy
// (owner/admin gate + explicit confirm), and passes the resulting boolean to
// the provider explicitly.
type Query struct {
	Text    string // user text, whitespace-collapsed, UTF-8 preserved
	Amount  int    // 1..MaxAmount
	Page    int    // 1..MaxPage
	NSFW    bool   // --nsfw present
	Confirm bool   // --confirm present
}

// Args is the provider-facing search invocation: only text/amount/page.
func (q Query) Args() Args {
	return Args{Text: q.Text, Amount: q.Amount, Page: q.Page}
}

// ParseArgs splits one raw command argument string into the query text plus the
// v1 flags. All flags are stripped from the query. Whitespace is collapsed and
// UTF-8 (including Indonesian) is preserved — no translation, no normalization
// of the words.
func ParseArgs(raw string, defAmount int) Query {
	if defAmount < 1 || defAmount > MaxAmount {
		defAmount = DefaultAmount
	}
	q := Query{Amount: defAmount, Page: 1}
	if m := geserRe.FindStringSubmatch(raw); m != nil {
		q.Amount = clampAmount(m[1], defAmount)
	}
	if m := pageRe.FindStringSubmatch(raw); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			q.Page = min(n, MaxPage)
		}
	}
	q.NSFW = nsfwRe.MatchString(raw)
	q.Confirm = confirmRe.MatchString(raw)

	text := geserRe.ReplaceAllString(raw, " ")
	text = pageRe.ReplaceAllString(text, " ")
	text = nsfwRe.ReplaceAllString(text, " ")
	text = confirmRe.ReplaceAllString(text, " ")
	q.Text = strings.Join(strings.Fields(text), " ")
	return q
}

// clampAmount mirrors v1 parseResultAmount: unparsable keeps the fallback,
// out-of-range clamps into 1..MaxAmount.
func clampAmount(raw string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return fallback
	}
	if n > MaxAmount {
		return MaxAmount
	}
	if n < 1 {
		return 1
	}
	return n
}
