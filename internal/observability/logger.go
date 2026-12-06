// Package observability provides structured logging with panel/PII redaction
// and command timing instrumentation.
package observability

import (
	"io"
	"log/slog"
	"os"
	"regexp"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/buildinfo"
)

// Redacted is the placeholder written for masked values and sensitive keys.
const Redacted = "[REDACTED]"

// Options configures NewLogger.
type Options struct {
	// Handler selects the output format: "json" (default) or "text".
	Handler string
	// Level is the initial level: debug|info|warn|error (default info).
	Level string
	// Out is the write target (default os.Stderr).
	Out io.Writer
	// RedactionEnabled defaults to true when nil; pass &bool to disable PII
	// redaction explicitly (not recommended outside tests).
	RedactionEnabled *bool
	// LevelVar, when non-nil, is used as the dynamic level so callers can
	// change verbosity at runtime. A new one is created when nil.
	LevelVar *slog.LevelVar
}

// ParseLevel maps debug|info|warn|error onto slog levels (info on empty).
func ParseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, nil
	case "", "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, //nolint:goerr113 // sentinel
			&LevelError{Input: s}
	}
}

// LevelError reports an unknown log level string.
type LevelError struct{ Input string }

func (e *LevelError) Error() string { return "unknown log level: " + e.Input }

// NewLogger builds a slog.Logger with build metadata and, by default, PII
// redaction (JIDs, phone numbers, bearer/API tokens, sensitive attr keys).
func NewLogger(opts Options) *slog.Logger {
	out := opts.Out
	if out == nil {
		out = os.Stderr
	}
	level, err := ParseLevel(opts.Level)
	if err != nil {
		level = slog.LevelInfo
	}
	lv := opts.LevelVar
	if lv == nil {
		lv = new(slog.LevelVar)
	}
	lv.Set(level)

	redact := opts.RedactionEnabled == nil || *opts.RedactionEnabled
	ho := &slog.HandlerOptions{
		Level:       lv,
		ReplaceAttr: redactAttrFn(redact),
	}

	var h slog.Handler
	switch strings.ToLower(strings.TrimSpace(opts.Handler)) {
	case "text":
		h = slog.NewTextHandler(out, ho)
	default:
		h = slog.NewJSONHandler(out, ho)
	}

	ver, commit, goVer := buildinfo.Summary()
	return slog.New(h).With(
		slog.String("version", ver),
		slog.String("commit", commit),
		slog.String("go", goVer),
	)
}

// redactAttrFn returns the ReplaceAttr hook applied to every handler record.
// Sensitive keys become [REDACTED]; string values are scrubbed. Errors logged
// via slog.Any keep their text but are normalized to a scrubbed string, so the
// text handler and JSON handler both see redacted content instead of bypassing
// the string-only path.
func redactAttrFn(enabled bool) func(groups []string, a slog.Attr) slog.Attr {
	if !enabled {
		return nil
	}
	return func(_ []string, a slog.Attr) slog.Attr {
		if isSensitiveKey(a.Key) {
			return slog.Attr{Key: a.Key, Value: slog.StringValue(Redacted)}
		}
		switch a.Value.Kind() {
		case slog.KindString:
			return slog.Attr{Key: a.Key, Value: slog.StringValue(RedactString(a.Value.String()))}
		case slog.KindAny:
			if err, ok := a.Value.Any().(error); ok && err != nil {
				return slog.Attr{Key: a.Key, Value: slog.StringValue(RedactString(err.Error()))}
			}
		}
		return a
	}
}

// sensitiveKeys mirrors v1 SECRET_KEY_RE semantics: credentials that must
// never reach log files. Keys are matched after lowercasing and stripping
// common separators (api_key -> apikey, refresh-token -> refreshtoken).
var sensitiveKeys = map[string]bool{
	"apikey":        true,
	"token":         true,
	"accesstoken":   true,
	"refreshtoken":  true,
	"secret":        true,
	"password":      true,
	"passwd":        true,
	"cookie":        true,
	"authorization": true,
	"session":       true,
	"creds":         true,
	"credentials":   true,
	"pairingcode":   true,
}

func isSensitiveKey(key string) bool {
	canon := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		default:
			return -1
		}
	}, key)
	return sensitiveKeys[canon]
}

// Redaction patterns are precompiled once at package init; strings that
// cannot match any pattern skip the regexes entirely via a fast ASCII scan.
var (
	jidRe    = regexp.MustCompile(`(\d{3})\d{2,10}(\d{3})@s\.whatsapp\.net\b`)
	groupRe  = regexp.MustCompile(`(\d{3})\d{2,12}(\d{3})@g\.us\b`)
	phoneRe  = regexp.MustCompile(`\+?\d[\d .-]{7,18}\d`)
	skRe     = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}\b`)
	ghpRe    = regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{16,}\b`)
	jwtRe    = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{4,}\b`)
	bearerRe = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]+`)
	// urlRe masks whole URLs, including invite links and query tokens. Logs must
	// not carry user-supplied URLs; caller-side stripping of WhatsApp protocol
	// nodes remains the WA lane's job because arbitrary attribute names are not
	// distinguishable from ordinary text here.
	urlRe = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s"'<>]+|\b(?:chat\.whatsapp\.com|wa\.me)/[^\s"'<>]+`)
)

// urlRedacted is the placeholder written for a masked URL.
const urlRedacted = "[REDACTED_URL]"

// needsScrub is the fast ASCII pre-scan: if the string lacks the digits or
// prefix characters any pattern requires, skip all regex work on the hot path.
func needsScrub(s string) bool {
	digits := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			digits++
			if digits >= 8 {
				return true
			}
		case c == '@' || c == '+', // jid / phone
			c == '-': // sk- / ghp_ never, but phoneRe allows '-'; cheap to include
			return true
		}
	}
	// Token patterns have no digits requirement: probe their fixed prefixes.
	lower := strings.ToLower(s)
	return strings.Contains(s, "sk-") ||
		strings.Contains(s, "eyJ") ||
		strings.Contains(s, "ghp_") ||
		strings.Contains(s, "ghu_") ||
		strings.Contains(s, "gho_") ||
		strings.Contains(s, "ghs_") ||
		strings.Contains(s, "ghr_") ||
		strings.Contains(lower, "bearer") ||
		strings.Contains(lower, "://") ||
		strings.Contains(lower, "www.") ||
		strings.Contains(lower, "chat.whatsapp.com") ||
		strings.Contains(lower, "wa.me/")
}

// RedactString masks WhatsApp JIDs, phone numbers, bearer/API tokens, JWTs and
// whole URLs in free text. JIDs and phones keep their first/last three digits.
// URLs are replaced entirely because invite codes and query values are opaque
// secrets; ordinary non-URL text is left untouched.
func RedactString(s string) string {
	if !needsScrub(s) {
		return s
	}
	s = urlRe.ReplaceAllLiteralString(s, urlRedacted)
	s = jwtRe.ReplaceAllLiteralString(s, Redacted)
	s = skRe.ReplaceAllLiteralString(s, Redacted)
	s = ghpRe.ReplaceAllLiteralString(s, Redacted)
	s = bearerRe.ReplaceAllStringFunc(s, func(m string) string {
		// Preserve the "Bearer " scheme, mask the credential after it.
		i := strings.IndexAny(m, " \t")
		return m[:i+1] + "***"
	})
	s = jidRe.ReplaceAllString(s, "$1***$2@s.whatsapp.net")
	s = groupRe.ReplaceAllString(s, "$1***$2@g.us")
	return phoneRe.ReplaceAllStringFunc(s, maskPhoneMatch)
}

func maskPhoneMatch(m string) string {
	plus := m[0] == '+'
	var b strings.Builder
	if plus {
		b.WriteByte('+')
	}
	digits := make([]byte, 0, len(m))
	for i := 0; i < len(m); i++ {
		if m[i] >= '0' && m[i] <= '9' {
			digits = append(digits, m[i])
		}
	}
	n := len(digits)
	if n <= 6 {
		for range digits {
			b.WriteByte('*')
		}
	} else {
		b.Write(digits[:3])
		b.WriteString("***")
		b.Write(digits[n-3:])
	}
	return b.String()
}
