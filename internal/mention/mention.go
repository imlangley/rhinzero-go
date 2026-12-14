// Package mention owns the one mention standard shared by every bot path: the
// canonical personal JID, the native "@user" token, the passive-quote rewrite
// that must not re-mention or expose an identity, and the outgoing-text filter.
package mention

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/credits"
)

// neutral is the replacement for a mention token in passive text (a
// quoted message carries no verified name, so the original token must go).
const neutral = "anggota"

const (
	// rawMentionMinDigits/rawMentionMaxDigits bound a bare "@<digits>" token
	// treated as a mention (v1 normalizeOutgoingRawMentions uses @\d{5,15}).
	// Shorter runs are far more likely a year or a count.
	rawMentionMinDigits = 5
	rawMentionMaxDigits = 20
	// maxLabelRunes bounds a display name before it is treated as payload.
	maxLabelRunes = 64
)

// Canonical returns the stable personal JID ("user@s.whatsapp.net" or
// "user@lid", device suffix stripped) or "" for a group, broadcast, invalid or
// non-explicit JID. Phone digits are never invented from a bare value or LID.
func Canonical(jid string) string {
	p := credits.SplitJIDParts(jid)
	if p.User == "" {
		return ""
	}
	switch p.Server {
	case "s.whatsapp.net":
		if !validPhoneUser(p.User) {
			return ""
		}
		return p.User + "@s.whatsapp.net"
	case "lid":
		if !validOpaqueUser(p.User) {
			return ""
		}
		return p.User + "@lid"
	}
	return ""
}

func validPhoneUser(u string) bool {
	if u == "" || len(u) > 20 {
		return false
	}
	for i := 0; i < len(u); i++ {
		if u[i] < '0' || u[i] > '9' {
			return false
		}
	}
	return true
}

func validOpaqueUser(u string) bool {
	if u == "" || len(u) > 64 {
		return false
	}
	for i := 0; i < len(u); i++ {
		c := u[i]
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// Token is the native mention token ("@userpart") for a personal JID, or ""
// when the JID is not a valid personal one. The full JID belongs in
// MentionedJID; the visible tag carries only the userpart (v1 parity).
func Token(jid string) string {
	c := Canonical(jid)
	if c == "" {
		return ""
	}
	user, _, _ := strings.Cut(c, "@")
	return "@" + user
}

// Targets canonicalizes, deduplicates and orders mention targets (first seen
// wins). Invalid or non-personal JIDs are dropped.
func Targets(jids []string) []string {
	out := make([]string, 0, len(jids))
	seen := make(map[string]struct{}, len(jids))
	for _, j := range jids {
		c := Canonical(j)
		if c == "" {
			continue
		}
		if _, ok := seen[c]; ok {
			continue
		}
		seen[c] = struct{}{}
		out = append(out, c)
	}
	return out
}

// Span is one mention candidate the shared scanner found: the byte range of the
// whole token (a masked tail included) plus the identity it carries. Callers
// apply their own policy - digit bounds, roster, mask handling - and it never
// guesses an identity.
type Span struct {
	Start, End int
	At         bool
	User       string
	Server     string
	Masked     bool
}

// Spans returns every mention candidate in text in one scanner pass, in order.
// It applies the same rules as Passive and Visible: code spans, emails, URLs and
// glued word fragments are not candidates, and a masked handle ("@6281****89")
// carries its mask in End.
func Spans(text string) []Span {
	if !strings.ContainsRune(text, '@') {
		return nil
	}
	var out []Span
	segURL, inCode := false, false
	for i := 0; i < len(text); {
		c := text[i]
		switch c {
		case '`':
			inCode = !inCode
			i++
			continue
		case ' ', '\t', '\n', '\r':
			segURL = false
			i++
			continue
		case '?', '&', '=', '#':
			segURL = true
			i++
			continue
		}
		if !isTokenByte(c) {
			i++
			continue
		}
		start := i
		j := i
		for j < len(text) && isTokenByte(text[j]) {
			j++
		}
		if strings.HasSuffix(text[start:j], ":") && j+1 < len(text) && text[j] == '/' && text[j+1] == '/' {
			segURL = true
		}
		end := j
		for end > start && isTrailingPunct(text[end-1]) {
			end--
		}
		if !inCode && !segURL && end > start && mentionBoundary(text, start) && !maskedHead(text, start) {
			if h, ok := classifyMention(text[start:end], start, end); ok {
				if maskEnd, masked := maskRun(text, end); masked {
					// Skip the whole mask so the trailing digits cannot overlap a second span.
					j = maskEnd
					for _, suffix := range []string{"@lid", "@s.whatsapp.net"} {
						if strings.HasPrefix(text[j:], suffix) {
							j += len(suffix)
							break
						}
					}
					h.End, h.Masked = j, true
				}
				out = append(out, h)
			}
		}
		i = j
	}
	return out
}

// classifyMention turns one scanned run into a candidate. A bare userpart needs
// the leading '@'; a literal JID ("123456@lid") is a candidate without one.
func classifyMention(tok string, start, end int) (Span, bool) {
	at := tok[0] == '@'
	body := tok
	if at {
		body = tok[1:]
	}
	if body == "" {
		return Span{}, false
	}
	user, server := body, ""
	if last := strings.LastIndexByte(body, '@'); last >= 0 {
		user, server = body[:last], body[last+1:]
	}
	if server != "" {
		c := Canonical(body)
		if c == "" {
			return Span{}, false
		}
		u, s, _ := strings.Cut(c, "@")
		return Span{Start: start, End: end, At: at, User: u, Server: s}, true
	}
	if !at {
		return Span{}, false // an ordinary word, not a mention token
	}
	user = stripDevice(user)
	if !validOpaqueUser(user) {
		return Span{}, false
	}
	return Span{Start: start, End: end, At: true, User: user}, true
}

func stripDevice(user string) string {
	if colon := strings.LastIndexByte(user, ':'); colon > 0 && allDigits(user[colon+1:]) {
		return user[:colon]
	}
	return user
}

// Passive rewrites mention tokens in passive text (a quoted text or caption)
// to the neutral label. jids are the quote's own mentioned JIDs, if known, so a
// bare "@<user>" matching one is caught too. A masked handle ("@6281****89")
// becomes the label as a whole; a bold "*@user*" keeps its asterisks. Emails,
// URLs, code spans, plain numbers and non-mention text are left untouched.
func Passive(text string, jids []string) string {
	if text == "" || !strings.ContainsRune(text, '@') {
		return text
	}
	var known map[string]struct{}
	if len(jids) > 0 {
		known = make(map[string]struct{}, len(jids))
		for _, j := range jids {
			if c := Canonical(j); c != "" {
				user, _, _ := strings.Cut(c, "@")
				known[user] = struct{}{}
			}
		}
	}
	hits := Spans(text)
	var b strings.Builder
	last, changed := 0, false
	for _, h := range hits {
		if !passiveHit(h, known) {
			continue
		}
		if !changed {
			b.Grow(len(text))
		}
		b.WriteString(text[last:h.Start])
		b.WriteString(neutral)
		last, changed = h.End, true
	}
	if !changed {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

func passiveHit(h Span, known map[string]struct{}) bool {
	if h.Server != "" {
		return true // the scanner only emits valid personal JIDs here
	}
	if _, ok := known[h.User]; ok {
		return true
	}
	return allDigits(h.User) && (h.Masked || len(h.User) >= rawMentionMinDigits && len(h.User) <= rawMentionMaxDigits)
}

// Visible filters candidates to those whose native "@userpart" token appears in
// text as a standalone mention. A prefix ("@123" inside "@1234"), email, URL,
// code span, masked number or long JID never matches. A bare token whose
// userpart is shared by two namespaces is ambiguous and tags nobody.
func Visible(text string, candidates []string) []string {
	if text == "" || len(candidates) == 0 || !strings.ContainsRune(text, '@') {
		return nil
	}
	hits := Spans(text)
	if len(hits) == 0 {
		return nil
	}
	type namespaceSet map[string]struct{}
	namespaces := make(map[string]namespaceSet, len(candidates))
	for _, j := range candidates {
		c := Canonical(j)
		if c == "" {
			continue
		}
		user, server, _ := strings.Cut(c, "@")
		if namespaces[user] == nil {
			namespaces[user] = make(namespaceSet, 2)
		}
		namespaces[user][server] = struct{}{}
	}
	type occurrence struct {
		bare    bool
		servers namespaceSet
	}
	seen := make(map[string]*occurrence, len(hits))
	for _, h := range hits {
		if !h.At || h.Masked {
			continue // native "@user" tokens only; a masked handle is never tagged
		}
		o := seen[h.User]
		if o == nil {
			o = &occurrence{servers: make(namespaceSet, 1)}
			seen[h.User] = o
		}
		if h.Server == "" {
			o.bare = true
		} else {
			o.servers[h.Server] = struct{}{}
		}
	}
	var out []string
	added := make(map[string]struct{}, len(candidates))
	for _, j := range candidates {
		c := Canonical(j)
		if c == "" {
			continue
		}
		user, server, _ := strings.Cut(c, "@")
		o := seen[user]
		if o == nil {
			continue
		}
		_, explicit := o.servers[server]
		unambiguous := o.bare && len(namespaces[user]) == 1
		if !explicit && !unambiguous {
			continue
		}
		if _, dup := added[c]; dup {
			continue
		}
		added[c] = struct{}{}
		out = append(out, c)
	}
	return out
}

// mentionBoundary keeps the '@' from being the middle of an email, URL or word
// fragment: only start-of-text or a non-word, non-path character qualifies.
func mentionBoundary(text string, i int) bool {
	if i == 0 {
		return true
	}
	switch c := text[i-1]; {
	case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		return false
	case c == '.', c == '_', c == '-', c == '+', c == '/', c == '\\', c == '@':
		return false
	}
	return true
}

func isTokenByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
		c == '.' || c == '_' || c == '-' || c == '+' || c == ':' || c == '@'
}

func isTrailingPunct(c byte) bool {
	return c == '.' || c == ',' || c == ';' || c == ':' || c == '!' || c == '?'
}

// maskedHead reports a bullet-masked prefix ("••••1234"). A leading '*' is not
// treated as a mask because it is also bold markup ("*@user*"); maskRun decides
// a trailing mask, so a masked handle is neutralized but never tagged.
func maskedHead(text string, start int) bool {
	if start == 0 {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(text[:start])
	return r == '•'
}

// maskRun reports a masked-handle tail starting at i: a run of '*'/'•' that is
// a mask (any bullet, two or more asterisks, or one asterisk followed by more
// digits), plus the handle's trailing digits. A single closing '*' with nothing
// after it is bold markup ("*@user*"), not a mask. Returns i,false otherwise.
func maskRun(text string, i int) (int, bool) {
	bullets, stars := false, 0
	j := i
	for j < len(text) {
		r, size := utf8.DecodeRuneInString(text[j:])
		if r == '*' {
			stars++
			j += size
			continue
		}
		if r == '•' {
			bullets = true
			j += size
			continue
		}
		break
	}
	innerStar := stars == 1 && j < len(text) && isDigit(text[j])
	if !bullets && stars < 2 && !innerStar {
		return i, false
	}
	for j < len(text) {
		if isDigit(text[j]) {
			j++
			continue
		}
		r, size := utf8.DecodeRuneInString(text[j:])
		if r == '*' || r == '•' {
			j += size
			continue
		}
		break
	}
	return j, true
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Label returns a readable display name when it is safe, else the neutral
// fallback. A JID, its LID userpart, digits/masked number, mention token,
// control text or an over-long payload never reaches a quote.
func Label(jid, name string) string {
	n := strings.TrimSpace(name)
	if n == "" || strings.HasPrefix(n, "@") || utf8.RuneCountInString(n) > maxLabelRunes {
		return neutral
	}
	if c := Canonical(jid); c != "" {
		user, server, _ := strings.Cut(c, "@")
		if n == c || n == jid || (server == "lid" && strings.EqualFold(n, user)) {
			return neutral
		}
	}
	for _, r := range n {
		if r == '@' || r == '*' || r == '•' || unicode.IsControl(r) {
			return neutral
		}
	}
	if phoneLike(n) {
		return neutral
	}
	return n
}

// phoneLike reports whether the whole value is only phone punctuation/digits.
func phoneLike(s string) bool {
	digit := false
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digit = true
		case r == ' ' || r == '+' || r == '-' || r == '(' || r == ')' || r == '.':
		default:
			return false
		}
	}
	return digit
}
