package app

import (
	"sort"
	"strings"
	"unicode"

	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// capabilityGuideBudget bounds the app-built capability content (relevant
// lines + feature index). The composer adds its own rules header on top, so the
// composed block stays under ~6k chars (~1.5k tokens). When the full
// names+aliases index does not fit, the builder keeps the full command-NAME
// index, then falls back to per-category counts plus a menu hint — never a
// silent partial list.
const capabilityGuideBudget = 5000

// featureRelevantLimit is the number of per-turn relevance lines (v1
// searchCommandCapabilities maxResults default 5).
const featureRelevantLimit = 5

// capabilityAccess is the trusted guard state for one turn, mirroring the
// dispatcher's permission guards.
type capabilityAccess struct {
	isOwner    bool
	isGroup    bool
	adminKnown bool
	isAdmin    bool
	isBotAdmin bool
}

// aiCapabilityGuide resolves the live prefix and guard state from admitted
// runtime state and builds the registered-feature index from the frozen router.
// env.Quoted.Text is used only as an untrusted relevance signal: it can point
// the index at a topic, never widen access or grant permission.
func (a *App) aiCapabilityGuide(wiring *pendingWiring, env ingest.Envelope, turn pel.TurnContext) string {
	if wiring == nil || wiring.cmdDeps == nil || wiring.cmdDeps.Router == nil {
		return ""
	}
	prefix := strings.TrimSpace(env.Prefix)
	if prefix == "" && a.ConfigMgr != nil {
		if snap := a.ConfigMgr.Snapshot(); snap != nil && len(snap.Cfg.Prefixes) > 0 {
			prefix = strings.TrimSpace(snap.Cfg.Prefixes[0])
		}
	}
	if prefix == "" {
		prefix = "."
	}
	acc := capabilityAccess{isGroup: env.IsGroup}
	if turn.Access != nil {
		acc.isOwner = turn.Access.IsOwner
		acc.adminKnown = turn.Access.AdminKnown
		acc.isAdmin = turn.Access.IsAdmin
		acc.isBotAdmin = turn.Access.IsBotAdmin
	}
	query := turn.UserText
	if env.Quoted != nil {
		query += " " + env.Quoted.Text
	}
	return buildCapabilityGuide(wiring.cmdDeps.Router.Routes(), prefix, query, acc)
}

// buildCapabilityGuide is the pure builder: every route visible under the
// dispatcher's permission guards is covered (relevant lines first, then a
// compact names+aliases index grouped by category). It is independent of the
// per-turn executable tool catalog, so a public media route is never hidden
// just because this turn carries no media or no provider.
func buildCapabilityGuide(routes []dispatch.CompiledRoute, prefix, query string, acc capabilityAccess) string {
	if prefix == "" {
		prefix = "."
	}
	visible := make([]dispatch.CompiledRoute, 0, len(routes))
	for _, r := range routes {
		if capabilityAllowed(r.Spec, acc) {
			visible = append(visible, r)
		}
	}
	if len(visible) == 0 {
		return ""
	}
	relevant := capabilityRelevantLines(visible, prefix, query)
	var b strings.Builder
	if relevant != "" {
		b.WriteString(relevant)
		b.WriteString("\n")
	}
	// Prefer the full names+aliases index; if it overflows, keep every command
	// NAME (still full catalog coverage) and drop aliases; only then fall back to
	// category counts. No tier silently claims a partial list is complete.
	if index := capabilityIndex(visible, prefix, true); len(b.String())+len(index) <= capabilityGuideBudget {
		b.WriteString(index)
	} else if index := capabilityIndex(visible, prefix, false); len(b.String())+len(index) <= capabilityGuideBudget {
		b.WriteString(index)
	} else {
		b.WriteString(capabilityCategoryCounts(visible, prefix))
	}
	return strings.TrimRight(b.String(), "\n")
}

// capabilityAllowed mirrors the dispatcher permission guards exactly:
// OwnerOnly needs the owner; GroupOnly/PrivateOnly need the chat kind; and
// AdminOnly/BotAdminRequired need a known group admin/bot-admin (owner
// bypasses both, as guards.go does).
func capabilityAllowed(spec dispatch.RouteSpec, acc capabilityAccess) bool {
	if spec.Hidden {
		return false
	}
	if spec.OwnerOnly && !acc.isOwner {
		return false
	}
	if spec.GroupOnly && !acc.isGroup {
		return false
	}
	if spec.PrivateOnly && acc.isGroup {
		return false
	}
	if spec.AdminOnly && !capabilityAdminAllowed(acc) {
		return false
	}
	if spec.BotAdminRequired && !capabilityBotAdminAllowed(acc) {
		return false
	}
	return true
}

func capabilityAdminAllowed(acc capabilityAccess) bool {
	return acc.isOwner || (acc.isGroup && acc.adminKnown && acc.isAdmin)
}

func capabilityBotAdminAllowed(acc capabilityAccess) bool {
	return acc.isOwner || (acc.isGroup && acc.adminKnown && acc.isBotAdmin)
}

// capabilityRelevantLines ranks visible routes against the query terms and
// renders the top matches with their real description (usage/trigger) and
// aliases. Ties are broken deterministically by name.
func capabilityRelevantLines(visible []dispatch.CompiledRoute, prefix, query string) string {
	terms := capabilityQueryTerms(query)
	if len(terms) == 0 {
		return ""
	}
	type scored struct {
		spec  dispatch.RouteSpec
		hits  int
		score int
	}
	var ranked []scored
	for _, r := range visible {
		hits, score := 0, 0
		for _, term := range terms {
			if s := capabilityScoreTerm(r.Spec, term); s > 0 {
				hits++
				score += s
			}
		}
		if hits > 0 {
			ranked = append(ranked, scored{spec: r.Spec, hits: hits, score: score})
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].hits != ranked[j].hits {
			return ranked[i].hits > ranked[j].hits
		}
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].spec.Name < ranked[j].spec.Name
	})
	if len(ranked) > featureRelevantLimit {
		ranked = ranked[:featureRelevantLimit]
	}
	lines := make([]string, 0, len(ranked))
	for _, r := range ranked {
		lines = append(lines, "- "+capabilityRouteLine(r.spec, prefix))
	}
	if len(lines) == 0 {
		return ""
	}
	return "Fitur paling relevan:\n" + strings.Join(lines, "\n")
}

// capabilityRouteLine renders one route as prefix+name, prefixed aliases and
// the real description (bounded).
func capabilityRouteLine(spec dispatch.RouteSpec, prefix string) string {
	var b strings.Builder
	b.WriteString(prefix)
	b.WriteString(capabilityClean(spec.Name, 32))
	if aliases := capabilityAliases(spec.Aliases, prefix, 6); aliases != "" {
		b.WriteString(" (alias: ")
		b.WriteString(aliases)
		b.WriteString(")")
	}
	if desc := capabilityClean(spec.Description, 140); desc != "" {
		b.WriteString(" — ")
		b.WriteString(desc)
	}
	return b.String()
}

// capabilityIndex renders the compact full index: every visible route grouped
// by category. With aliases each name and alias carries the live prefix; the
// names-only tier is the bounded fallback that still names the whole catalog.
func capabilityIndex(visible []dispatch.CompiledRoute, prefix string, withAliases bool) string {
	byCat := map[string][]dispatch.RouteSpec{}
	for _, r := range visible {
		cat := capabilityClean(r.Spec.Category, 32)
		if cat == "" {
			cat = "lainnya"
		}
		byCat[cat] = append(byCat[cat], r.Spec)
	}
	cats := make([]string, 0, len(byCat))
	for cat := range byCat {
		cats = append(cats, cat)
	}
	sort.Strings(cats)
	var b strings.Builder
	if withAliases {
		b.WriteString("Indeks fitur terdaftar:\n")
	} else {
		b.WriteString("Indeks fitur terdaftar (nama):\n")
	}
	for _, cat := range cats {
		specs := byCat[cat]
		sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })
		entries := make([]string, 0, len(specs))
		for _, spec := range specs {
			entry := prefix + capabilityClean(spec.Name, 32)
			if withAliases {
				if aliases := capabilityAliases(spec.Aliases, prefix, 12); aliases != "" {
					entry += "(" + aliases + ")"
				}
			}
			entries = append(entries, entry)
		}
		b.WriteString("- ")
		b.WriteString(cat)
		b.WriteString(": ")
		b.WriteString(strings.Join(entries, " "))
		b.WriteString("\n")
	}
	return b.String()
}

// capabilityCategoryCounts is the bounded fallback when the full index does not
// fit: it still names every category and points at the live menu, never
// pretending a partial list is complete.
func capabilityCategoryCounts(visible []dispatch.CompiledRoute, prefix string) string {
	counts := map[string]int{}
	for _, r := range visible {
		cat := capabilityClean(r.Spec.Category, 32)
		if cat == "" {
			cat = "lainnya"
		}
		counts[cat]++
	}
	cats := make([]string, 0, len(counts))
	for cat := range counts {
		cats = append(cats, cat)
	}
	sort.Strings(cats)
	parts := make([]string, 0, len(cats))
	for _, cat := range cats {
		parts = append(parts, cat+"="+capabilityItoa(counts[cat]))
	}
	return "Kategori fitur: " + strings.Join(parts, ", ") +
		" — ketik " + prefix + "menu untuk daftar lengkap."
}

func capabilityAliases(aliases []string, prefix string, max int) string {
	out := make([]string, 0, len(aliases))
	for _, a := range aliases {
		a = capabilityClean(a, 32)
		if a == "" {
			continue
		}
		out = append(out, prefix+a)
		if len(out) == max {
			break
		}
	}
	return strings.Join(out, ", ")
}

// capabilityScoreTerm scores one query term against a route (v1
// scoreEntry-like): exact canonical/alias matches rank highest, then substring
// matches on canonical, aliases and description. "stiker" matches both the
// sticker alias (exact) and the soundsticker alias "stikeraudio" (substring),
// so no typo/one-off special case is needed.
func capabilityScoreTerm(spec dispatch.RouteSpec, term string) int {
	name := strings.ToLower(spec.Name)
	if name == term {
		return 100
	}
	best := 0
	for _, a := range spec.Aliases {
		a = strings.ToLower(strings.TrimSpace(a))
		switch {
		case a == term:
			if best < 80 {
				best = 80
			}
		case strings.Contains(a, term):
			if best < 30 {
				best = 30
			}
		}
	}
	if strings.Contains(name, term) && best < 40 {
		best = 40
	}
	if strings.Contains(strings.ToLower(spec.Description), term) && best < 20 {
		best = 20
	}
	return best
}

// capabilityStopwords is the v1-like query filler set; entity words like
// "stiker" and "audio" are deliberately kept.
var capabilityStopwords = map[string]bool{
	"ga": true, "gak": true, "gaada": true, "tidak": true, "bisa": true,
	"ada": true, "apa": true, "aja": true, "saja": true, "cara": true,
	"caranya": true, "buat": true, "buatkan": true, "bikin": true,
	"pake": true, "pakai": true, "command": true, "cmd": true, "dan": true,
	"yang": true, "ke": true, "di": true, "untuk": true, "dari": true,
	"ini": true, "itu": true, "ya": true, "dong": true, "coba": true,
	"gimana": true, "bagaimana": true, "apakah": true, "nih": true,
	"sih": true, "deh": true, "tolong": true, "kasih": true, "pls": true,
	"please": true, "bot": true, "fitur": true,
	"the": true, "how": true, "to": true, "do": true, "make": true,
	"can": true, "you": true, "your": true, "what": true, "for": true,
	"with": true, "and": true,
}

// capabilityQueryTerms normalizes a natural-language query into search terms,
// dropping punctuation, very short tokens and fillers.
func capabilityQueryTerms(query string) []string {
	fields := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := make([]string, 0, len(fields))
	seen := make(map[string]bool, len(fields))
	for _, term := range fields {
		if len([]rune(term)) < 2 || capabilityStopwords[term] || seen[term] {
			continue
		}
		seen[term] = true
		out = append(out, term)
	}
	return out
}

// capabilityClean flattens a prompt-structural string and bounds it by runes.
func capabilityClean(s string, max int) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.TrimSpace(s)
	if max <= 0 || len([]rune(s)) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

// capabilityItoa avoids a strconv import for one small positive count.
func capabilityItoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
