package diagnostics

import (
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

// redacted replaces credential material.
const redacted = "[REDACTED]"

var (
	urlRe = regexp.MustCompile(`(?i)\bhttps?://[^\s"'<>]+`)
	wwwRe = regexp.MustCompile(`(?i)\bwww\.[^\s"'<>]+`)

	jwtRe    = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{4,}\b`)
	skRe     = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}\b`)
	ghRe     = regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{16,}\b`)
	bearerRe = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]+`)
	// pemRe matches a private-key block up to END or end-of-text; a truncated
	// block (no END) still redacts the remainder rather than leaking it.
	pemRe = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|\z)`)

	// assignLabel recognizes exact and prefixed credential labels: api_key,
	// ACCESS_TOKEN, REFRESH_TOKEN, AI_API_KEY, secret-key, pairing_code, ...
	assignLabel = `(?:[A-Za-z0-9]+[_-])?(?:access[_-]?token|refresh[_-]?token|id[_-]?token|api[_-]?key|apikey|secret[_-]?key|private[_-]?key|pairing[_-]?code|session[_-]?id|token|secret|password|passwd|passphrase|authorization|auth|cookie|session|creds|credentials|key)`
	// assignRe redacts labeled credentials in JSON/env/prose forms.
	assignRe = regexp.MustCompile(`(?i)(["']?\b` + assignLabel + `\b["']?\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;}\]&]+)`)
	// cookieRe redacts a whole cookie header value, including ";name=value"
	// tails that a comma/semicolon-bounded value would leave behind.
	cookieRe = regexp.MustCompile(`(?i)(\b(?:set-)?cookie\b\s*[:=]\s*)("[^"]*"|'[^']*'|[^\n]+)`)
	// passRe covers the "my password is hunter2" prose form.
	passRe = regexp.MustCompile(`(?i)\b(password|passwd|passphrase)\s+(?:is\s+)?\S+`)
	// Keep the tap name for tracing, never the short-lived confirmation value.
	warnConfirmRe = regexp.MustCompile(`(?i)(warn_confirm\s+)[A-Za-z0-9_-]+`)
)

// sensitiveParams are query/fragment keys whose values must be dropped from a
// URL while the rest of the URL (scheme, host, path, ordinary query) survives.
var sensitiveParams = map[string]bool{
	"token":             true,
	"accesstoken":       true,
	"refreshtoken":      true,
	"idtoken":           true,
	"apikey":            true,
	"key":               true,
	"secret":            true,
	"secretkey":         true,
	"password":          true,
	"passwd":            true,
	"pass":              true,
	"auth":              true,
	"authorization":     true,
	"cookie":            true,
	"session":           true,
	"sessionid":         true,
	"sig":               true,
	"signature":         true,
	"creds":             true,
	"credentials":       true,
	"pairingcode":       true,
	"xamzcredential":    true,
	"xamzsignature":     true,
	"xamzsecuritytoken": true,
	"xgoogsignature":    true,
}

// sensitiveMetaKeys are metadata keys that may carry raw secrets and are omitted
// entirely rather than stored.
var sensitiveMetaKeys = map[string]bool{
	"session":       true,
	"token":         true,
	"key":           true,
	"apikey":        true,
	"secret":        true,
	"password":      true,
	"passwd":        true,
	"cookie":        true,
	"authorization": true,
	"auth":          true,
	"creds":         true,
	"credentials":   true,
	"pairingcode":   true,
	"raw":           true,
	"provider":      true,
	"body":          true,
}

// sanitizeText redacts credentials from free text while keeping ordinary URLs
// intact. It deliberately does NOT call observability.RedactString, which masks
// whole URLs; here scheme/path/ordinary query are preserved and only userinfo
// and sensitive query parameters are removed.
func sanitizeText(s string) string {
	if s == "" {
		return s
	}
	s = scrubURLs(s)
	s = pemRe.ReplaceAllLiteralString(s, redacted)
	s = jwtRe.ReplaceAllLiteralString(s, redacted)
	s = skRe.ReplaceAllLiteralString(s, redacted)
	s = ghRe.ReplaceAllLiteralString(s, redacted)
	s = bearerRe.ReplaceAllStringFunc(s, maskBearer)
	s = cookieRe.ReplaceAllString(s, "${1}"+redacted)
	s = assignRe.ReplaceAllString(s, "${1}"+redacted)
	s = passRe.ReplaceAllString(s, "${1} "+redacted)
	s = warnConfirmRe.ReplaceAllString(s, "${1}"+redacted)
	return s
}

func maskBearer(m string) string {
	i := strings.IndexAny(m, " \t")
	if i < 0 {
		return redacted
	}
	return m[:i+1] + "***"
}

func scrubURLs(s string) string {
	s = urlRe.ReplaceAllStringFunc(s, func(m string) string { return scrubURL(m, false) })
	s = wwwRe.ReplaceAllStringFunc(s, func(m string) string { return scrubURL(m, true) })
	return s
}

func scrubURL(raw string, isWWW bool) string {
	parse := raw
	if isWWW {
		parse = "http://" + raw
	}
	u, err := url.Parse(parse)
	if err != nil {
		return redacted
	}
	changed := false
	if u.User != nil {
		u.User = nil
		changed = true
	}
	if u.RawQuery != "" {
		q, perr := url.ParseQuery(u.RawQuery)
		if perr != nil {
			// A malformed query may hide a secret u.Query would silently drop;
			// scrub the whole query rather than emit it.
			u.RawQuery = redacted
			changed = true
		} else {
			removed := false
			for k := range q {
				if sensitiveParams[canonParam(k)] {
					q.Del(k)
					removed = true
				}
			}
			if removed {
				u.RawQuery = q.Encode()
				changed = true
			}
		}
	}
	if u.Fragment != "" && fragmentSensitive(u.Fragment) {
		u.Fragment = ""
		changed = true
	}
	if !changed {
		return raw // preserve ordinary URL exactly (order/encoding)
	}
	out := u.String()
	if isWWW {
		out = strings.TrimPrefix(out, "http://")
	}
	return out
}

func fragmentSensitive(f string) bool {
	l := strings.ToLower(f)
	for _, m := range []string{"token", "access", "credential", "signature", "security", "secret", "password"} {
		if strings.Contains(l, m) {
			return true
		}
	}
	return false
}

func canonParam(k string) string {
	var b strings.Builder
	b.Grow(len(k))
	for i := 0; i < len(k); i++ {
		c := k[i]
		switch {
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + ('a' - 'A'))
		case c == '_' || c == '-' || c == '.':
			// drop separators
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func isSensitiveMetaKey(k string) bool {
	canon := canonParam(k)
	return sensitiveMetaKeys[canon] || sensitiveParams[canon]
}

// Per-field caps keep normal messages intact while bounding an encoded event.
// Combined fields may still exceed MaxEventBytes; encodeEvent then shrinks them
// (after redaction, so no secret prefix can leak) and sets Truncated.
const (
	textCap        = 96 << 10
	captionCap     = 32 << 10
	quoteCap       = 32 << 10
	buttonLabelCap = 256
	buttonIDCap    = 256
	maxButtons     = 100
	metaKeyCap     = 128
	metaValCap     = 1 << 10
	maxMeta        = 32
	idCap          = 512
	commandCap     = 512
	outcomeCap     = 256
	errorCap       = 8 << 10
)

// sanitizeEvent redacts and caps every string field of a copy of ev.
func sanitizeEvent(ev Event) Event {
	if ev.Sensitive {
		// Drop content-bearing fields, but still sanitize the remaining
		// identifiers/outcome below.
		ev.Content = nil
		ev.Command = ""
		ev.Error = ""
		ev.Meta = nil
	}
	ev.Chat = sanitizeText(ev.Chat)
	ev.Sender = sanitizeText(ev.Sender)
	ev.RequestID = sanitizeText(ev.RequestID)
	ev.MessageID = sanitizeText(ev.MessageID)
	ev.Command = sanitizeText(ev.Command)
	ev.Outcome = sanitizeText(ev.Outcome)
	ev.Error = sanitizeText(ev.Error)
	if ev.Content != nil {
		c := *ev.Content
		c.Text = sanitizeText(c.Text)
		c.Caption = sanitizeText(c.Caption)
		if c.Quote != nil {
			q := *c.Quote
			q.Sender = sanitizeText(q.Sender)
			q.Text = sanitizeText(q.Text)
			c.Quote = &q
		}
		if len(c.Buttons) > 0 {
			btns := make([]Button, len(c.Buttons))
			for i, b := range c.Buttons {
				btns[i] = Button{ID: sanitizeText(b.ID), Label: sanitizeText(b.Label)}
			}
			c.Buttons = btns
		}
		ev.Content = &c
	}
	if ev.Meta != nil {
		m := make(map[string]string, len(ev.Meta))
		for k, v := range ev.Meta {
			if isSensitiveMetaKey(k) {
				continue // omit raw/session/token/provider/body keys entirely
			}
			m[sanitizeText(k)] = sanitizeText(v)
		}
		ev.Meta = m
	}
	return ev
}

// capFields applies per-field bounds, setting Truncated when anything is cut.
func capFields(ev Event) Event {
	ev.Chat, ev.Truncated = capStr(ev.Chat, idCap, ev.Truncated)
	ev.Sender, ev.Truncated = capStr(ev.Sender, idCap, ev.Truncated)
	ev.RequestID, ev.Truncated = capStr(ev.RequestID, idCap, ev.Truncated)
	ev.MessageID, ev.Truncated = capStr(ev.MessageID, idCap, ev.Truncated)
	ev.Command, ev.Truncated = capStr(ev.Command, commandCap, ev.Truncated)
	ev.Outcome, ev.Truncated = capStr(ev.Outcome, outcomeCap, ev.Truncated)
	ev.Error, ev.Truncated = capStr(ev.Error, errorCap, ev.Truncated)
	if ev.Content != nil {
		c := *ev.Content
		c.Text, ev.Truncated = capStr(c.Text, textCap, ev.Truncated)
		c.Caption, ev.Truncated = capStr(c.Caption, captionCap, ev.Truncated)
		if c.Quote != nil {
			q := *c.Quote
			q.Sender, ev.Truncated = capStr(q.Sender, idCap, ev.Truncated)
			q.Text, ev.Truncated = capStr(q.Text, quoteCap, ev.Truncated)
			c.Quote = &q
		}
		if len(c.Buttons) > maxButtons {
			c.Buttons = c.Buttons[:maxButtons]
			ev.Truncated = true
		}
		for i := range c.Buttons {
			c.Buttons[i].ID, ev.Truncated = capStr(c.Buttons[i].ID, buttonIDCap, ev.Truncated)
			c.Buttons[i].Label, ev.Truncated = capStr(c.Buttons[i].Label, buttonLabelCap, ev.Truncated)
		}
		ev.Content = &c
	}
	if len(ev.Meta) > 0 {
		m := make(map[string]string, len(ev.Meta))
		n := 0
		for k, v := range ev.Meta {
			if n >= maxMeta {
				ev.Truncated = true
				break
			}
			k, ev.Truncated = capStr(k, metaKeyCap, ev.Truncated)
			v, ev.Truncated = capStr(v, metaValCap, ev.Truncated)
			m[k] = v
			n++
		}
		ev.Meta = m
	}
	return ev
}

func capStr(s string, max int, truncated bool) (string, bool) {
	if v, cut := cutString(s, max); cut {
		return v, true
	}
	return s, truncated
}

// cutString truncates s to at most max bytes on a rune boundary.
func cutString(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	b := s[:max]
	for len(b) > 0 {
		r, size := utf8.DecodeLastRuneInString(b)
		if r != utf8.RuneError || size > 1 {
			break
		}
		b = b[:len(b)-1]
	}
	return b, true
}
