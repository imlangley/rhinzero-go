package app

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode"

	"github.com/imlangley/rhinzero-go/internal/ai/actions"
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
	// live prefix from the same contract as display hints: nil config defaults
	// to "."; explicit empty prefix list is no-prefix mode and stays "".
	prefix := resolveDisplayPrefix(a.ConfigMgr, env.Prefix)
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
	visible := make([]dispatch.CompiledRoute, 0, len(routes))
	for _, r := range routes {
		if capabilityAllowed(r.Spec, acc) {
			visible = append(visible, r)
		}
	}
	if len(visible) == 0 {
		return ""
	}
	hintCats := capabilityHintCategories(routes, query)
	relevant := capabilityRelevantLines(visible, prefix, query, hintCats)
	var b strings.Builder
	b.WriteString(capabilityBlockedLines(routes, prefix, query, acc))
	if prefix == "" {
		b.WriteString("Tanpa prefix: panggil nama perintah langsung.\n")
	}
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

// capabilityBlockedLines covers public commands the sender cannot run here
// (group only, admin only): the best matches for the question in full, then
// every name, so the model can teach them instead of denying they exist. It
// never adds them to the executable catalog or tool set.
func capabilityBlockedLines(routes []dispatch.CompiledRoute, prefix, query string, acc capabilityAccess) string {
	type match struct {
		spec  dispatch.RouteSpec
		term  string
		score int
	}
	var names []string
	var matches []match
	terms := capabilityQueryTerms(query)
	for _, r := range routes {
		spec := r.Spec
		if spec.Hidden || spec.OwnerOnly || spec.PrivateOnly || capabilityAllowed(spec, acc) {
			continue
		}
		names = append(names, prefix+capabilityClean(spec.Name, 32))
		m := match{spec: spec}
		for _, term := range terms {
			if capabilityExactRoute(spec, term) {
				m.term = term
			}
			m.score += capabilityScoreTerm(spec, term)
		}
		if m.score > 0 {
			matches = append(matches, m)
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].score > matches[j].score })
	var b strings.Builder
	for _, m := range matches[:min(len(matches), featureRelevantLimit)] {
		var requirements []string
		if m.spec.GroupOnly {
			requirements = append(requirements, "di grup")
		}
		if m.spec.AdminOnly {
			requirements = append(requirements, "admin grup")
		}
		if m.spec.BotAdminRequired {
			requirements = append(requirements, "bot harus admin")
		}
		line := "Fitur tersedia, hanya untuk penjelasan (" + strings.Join(requirements, ", ") + "); jangan jalankan di sini: " + capabilityRouteLine(m.spec, prefix, m.term) + "\n"
		if b.Len()+len(line) <= capabilityGuideBudget/5 {
			b.WriteString(line)
		}
	}
	b.WriteString("Ada juga, tapi butuh grup atau admin (jelaskan saja): " + strings.Join(names, " ") + "\n")
	return b.String()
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
// renders the top matches with their real description (usage/trigger), aliases
// and any runtime action usage metadata. Ties are broken deterministically by
// name. hintCats carries categories surfaced by hidden empty-description
// keyword routes (e.g. legacy "stalk"): the hidden route itself is never
// advertised, only visible same-category routes are ranked.
func capabilityRelevantLines(visible []dispatch.CompiledRoute, prefix, query string, hintCats map[string]bool) string {
	terms := capabilityQueryTerms(query)
	exact := strings.ToLower(strings.TrimSpace(query))
	type scored struct {
		spec  dispatch.RouteSpec
		hits  int
		score int
	}
	var ranked []scored
	for _, r := range visible {
		hits, score := 0, 0
		if capabilityExactRoute(r.Spec, exact) {
			hits++
			score += 120
		}
		for _, term := range terms {
			if s := capabilityScoreTerm(r.Spec, term); s > 0 {
				hits++
				score += s
			}
		}
		if hintCats[capabilityCategory(r.Spec)] {
			hits++
			score += 10
		}
		if hits > 0 {
			ranked = append(ranked, scored{spec: r.Spec, hits: hits, score: score})
		}
	}
	if len(ranked) == 0 {
		return ""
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
		lines = append(lines, "- "+capabilityRouteLine(r.spec, prefix, exact))
	}
	return "Fitur paling relevan:\n" + strings.Join(lines, "\n")
}

// Usage lines are registered verbatim from handler-owned syntax; {c} marks the
// live invoke prefix and nothing else is interpolated here. Unknown lines are
// preserved as registered (the catalog is not a template engine).
func capabilityUsage(lines []string, prefix string) string {
	var out []string
	total := 0
	for _, raw := range lines {
		line := capabilityClean(strings.ReplaceAll(raw, "{c}", prefix), 0)
		if line == "" {
			continue
		}
		if len(out) == 5 {
			break
		}
		needed := len(line)
		if len(out) > 0 {
			needed += 2 // "; "
		}
		if total+needed > 260 {
			continue // Keep whole invocation shapes; never cut one mid-command.
		}
		out = append(out, line)
		total += needed
	}
	return strings.Join(out, "; ")
}

// capabilityRouteLine renders one route as prefix+name, prefixed aliases and
// the real description (bounded), preferring registered handler usage over
// action-manifest input metadata when both exist. A matched alias is moved to
// the front so a query for a later alias still sees the alias that matched.
func capabilityRouteLine(spec dispatch.RouteSpec, prefix, query string) string {
	var b strings.Builder
	b.WriteString(prefix)
	b.WriteString(capabilityClean(spec.Name, 32))
	aliases := spec.Aliases
	exact := strings.ToLower(strings.TrimSpace(query))
	terms := capabilityQueryTerms(query)
	if exact != "" || len(terms) > 0 {
		ordered := make([]string, 0, len(aliases))
		rest := make([]string, 0, len(aliases))
		for _, a := range aliases {
			low := strings.ToLower(strings.TrimSpace(a))
			matched := low == exact
			if !matched {
				for _, term := range terms {
					if strings.Contains(low, term) {
						matched = true
						break
					}
				}
			}
			if matched {
				ordered = append(ordered, a)
			} else {
				rest = append(rest, a)
			}
		}
		ordered = append(ordered, rest...)
		aliases = ordered
	}
	if rendered := capabilityAliases(aliases, prefix, 6); rendered != "" {
		b.WriteString(" (alias: ")
		b.WriteString(rendered)
		b.WriteString(")")
	}
	meta := capabilityActionByCommand[strings.ToLower(strings.TrimSpace(spec.Name))]
	desc := capabilityClean(spec.Description, 140)
	if desc == "" && meta.Description != "" {
		desc = capabilityClean(meta.Description, 140)
	}
	if desc != "" {
		b.WriteString(" — ")
		b.WriteString(desc)
	}
	if usage := capabilityUsage(spec.Usage, prefix); usage != "" {
		b.WriteString(" — pakai: ")
		b.WriteString(usage)
	} else if meta.Inputs != "" {
		b.WriteString(" (input: ")
		b.WriteString(capabilityClean(meta.Inputs, 180))
		b.WriteString(")")
	}
	return b.String()
}

// capabilityCategory normalizes a route category the same way the index does.
func capabilityCategory(spec dispatch.RouteSpec) string {
	cat := capabilityClean(spec.Category, 32)
	if cat == "" {
		cat = "lainnya"
	}
	return cat
}

// capabilityExactRoute reports whether query is exactly a canonical name or alias.
func capabilityExactRoute(spec dispatch.RouteSpec, query string) bool {
	if query == "" {
		return false
	}
	if strings.ToLower(strings.TrimSpace(spec.Name)) == query {
		return true
	}
	for _, alias := range spec.Aliases {
		if strings.ToLower(strings.TrimSpace(alias)) == query {
			return true
		}
	}
	return false
}

// capabilityHintCategories maps a matched hidden route with no description
// (a token-only legacy trigger such as "stalk") to its category, so visible
// same-category features can be ranked for the query without advertising the
// hidden route itself.
func capabilityHintCategories(routes []dispatch.CompiledRoute, query string) map[string]bool {
	exact := strings.ToLower(strings.TrimSpace(query))
	terms := capabilityQueryTerms(query)
	if exact == "" && len(terms) == 0 {
		return nil
	}
	var out map[string]bool
	for _, r := range routes {
		spec := r.Spec
		if !spec.Hidden || strings.TrimSpace(spec.Description) != "" {
			continue
		}
		matched := capabilityExactRoute(spec, exact)
		if !matched {
			for _, term := range terms {
				if capabilityExactRoute(spec, term) {
					matched = true
					break
				}
			}
		}
		if !matched {
			continue
		}
		if cat := capabilityClean(spec.Category, 32); cat != "" {
			if out == nil {
				out = map[string]bool{}
			}
			out[cat] = true
		}
	}
	return out
}

// capabilityActionMeta is the runtime action-manifest usage for one route
// command: its real description and bounded input field descriptions.
type capabilityActionMeta struct {
	Description string
	Inputs      string
}

// capabilityActionByCommand is built once from the live action manifest; no
// command names or usage strings are copied into this package.
var capabilityActionByCommand = buildCapabilityActionMeta()

func buildCapabilityActionMeta() map[string]capabilityActionMeta {
	out := make(map[string]capabilityActionMeta)
	ambiguous := make(map[string]bool)
	for _, d := range actions.All() {
		cmd := strings.ToLower(strings.TrimSpace(d.Command))
		if cmd == "" || d.Output || d.Native {
			continue
		}
		if _, exists := out[cmd]; exists {
			ambiguous[cmd] = true
			continue
		}
		out[cmd] = capabilityActionMeta{
			Description: strings.TrimSpace(d.Description),
			Inputs:      capabilityActionInputs(d.Parameters),
		}
	}
	for cmd := range ambiguous {
		delete(out, cmd)
	}
	return out
}

// capabilityActionInputs extracts up to three real schema input descriptions,
// preferring required fields, excluding control fields the model should not
// repeat as tutorial text.
func capabilityActionInputs(raw json.RawMessage) string {
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		return ""
	}
	required := make(map[string]bool, len(schema.Required))
	for _, name := range schema.Required {
		required[name] = true
	}
	skip := map[string]bool{"msg": true, "ref": true, "continue": true, "stage_only": true, "gen": true}
	names := make([]string, 0, len(schema.Properties))
	for name := range schema.Properties {
		if !skip[name] {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		if required[names[i]] != required[names[j]] {
			return required[names[i]]
		}
		return names[i] < names[j]
	})
	parts := make([]string, 0, 3)
	for _, name := range names {
		if len(parts) == 3 {
			break
		}
		desc := strings.TrimSpace(schema.Properties[name].Description)
		if desc == "" {
			parts = append(parts, name)
		} else {
			parts = append(parts, name+": "+desc)
		}
	}
	return strings.Join(parts, "; ")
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
