// subprocess_diagnostic.go — bounded, sanitized stderr for downloader failures.
//
// Raw CLI stderr can carry proxy credentials, cookie/authorization headers,
// operator paths and terminal control bytes. It never reaches a log or an
// error string: everything below is masked before the bounded tail is kept.
// observability.RedactString covers URLs/phones/tokens but not socks proxies,
// headers or cookie/key=value pairs, so those are masked here first.
package download

import (
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/observability"
)

// maxSubprocessDiagnostic bounds one sanitized summary carried by an error.
const maxSubprocessDiagnostic = 1024

const (
	redactedURL  = "[REDACTED_URL]"
	redactedPath = "[REDACTED_PATH]"
	truncatedTag = "...[truncated] "
)

// Patterns run in order: escape/control strip, headers, URL userinfo, proxy
// schemes, key=value credentials, then observability's token/URL scrub.
var (
	ansiEscapeRe = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07]*\x07|[@-_])`)
	headerRe     = regexp.MustCompile(`(?i)\b((?:set-)?cookie|authorization|proxy-authorization|x-api-key)\s*:\s*[^\n]+`)
	userinfoRe   = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/\s"'<>@]+@`)
	proxyURLRe   = regexp.MustCompile(`(?i)\b(?:socks5h?|socks4a?|http|https)://[^\s"'<>]+`)
	credentialRe = regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|refresh[_-]?token|token|secret|password|passwd|pwd|cookie|session|sid|signature|sig|auth|authorization|key)\s*[:=]\s*([^\s&"',;<>]+)`)
	windowsPath  = regexp.MustCompile(`(?i)\b[a-z]:\\[^\s"'<>|]+`)
	uncPath      = regexp.MustCompile(`\\\\[^\s"'<>|]+`)
	unixPath     = regexp.MustCompile(`(?:/[^\s"'<>/]+){2,}`)
)

// stripTerminalCtl drops ANSI escapes and C0 controls except newline/tab so a
// header regex can still see line boundaries before the final one-line fold.
func stripTerminalCtl(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r < 0x20 || r == 0x7f:
			return -1
		default:
			return r
		}
	}, ansiEscapeRe.ReplaceAllString(s, ""))
}

// sanitizeSubprocessStderr returns a one-line, credential-free tail. The input
// is already bounded by SystemExec; this bounds the log/error copy further.
// Free-form secrets without a recognizable token shape remain best-effort —
// that is why the raw stream is never logged.
func sanitizeSubprocessStderr(stderr string) string {
	s := stripTerminalCtl(stderr)
	s = headerRe.ReplaceAllString(s, "$1: "+observability.Redacted)
	s = userinfoRe.ReplaceAllString(s, "$1"+observability.Redacted+"@")
	s = proxyURLRe.ReplaceAllLiteralString(s, redactedURL)
	s = credentialRe.ReplaceAllStringFunc(s, func(m string) string {
		i := strings.IndexAny(m, ":=")
		if i < 0 || strings.TrimSpace(m[i+1:]) == observability.Redacted {
			return m // already masked by headerRe
		}
		return m[:i] + "=" + observability.Redacted
	})
	s = observability.RedactString(s)
	s = windowsPath.ReplaceAllLiteralString(s, redactedPath)
	s = uncPath.ReplaceAllLiteralString(s, redactedPath)
	s = unixPath.ReplaceAllLiteralString(s, redactedPath)
	s = strings.Join(strings.Fields(s), " ")
	return truncateDiagnostic(s)
}

// truncateDiagnostic keeps the tail, where CLIs print their final error, and
// never splits a UTF-8 rune. Redaction ran on the full text before this.
func truncateDiagnostic(s string) string {
	if len(s) <= maxSubprocessDiagnostic {
		return s
	}
	start := len(s) - (maxSubprocessDiagnostic - len(truncatedTag))
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return truncatedTag + s[start:]
}

// subprocessDiagnosticError decorates a classified failure with sanitized text
// and the sanitized stderr tail. Unwrap keeps errors.Is/As (including the real
// *exec.ExitError) intact.
type subprocessDiagnosticError struct {
	err     error
	text    string
	summary string
}

func (e *subprocessDiagnosticError) Error() string {
	if e.summary == "" {
		return e.text
	}
	return e.text + ": " + e.summary
}

func (e *subprocessDiagnosticError) Unwrap() error { return e.err }

// withSubprocessDiagnostic sanitizes both the cause text and the stderr tail.
// The caller classifies first so added text never changes the coarse outcome.
func withSubprocessDiagnostic(err error, stderr string) error {
	if err == nil {
		return nil
	}
	return &subprocessDiagnosticError{
		err:     err,
		text:    sanitizeSubprocessStderr(err.Error()),
		summary: sanitizeSubprocessStderr(stderr),
	}
}

// SubprocessSummary returns the sanitized stderr tail carried by a runner
// failure, or "" when the failure produced no diagnostic. Never log raw stderr
// instead: this is the only supported form.
func SubprocessSummary(err error) string {
	var diag *subprocessDiagnosticError
	if errors.As(err, &diag) {
		return diag.summary
	}
	return ""
}

// SubprocessExitCode reports the real child status when the error chain still
// carries one (os/exec ExitError or a compatible seam). It never invents a code
// for a failure that has none.
func SubprocessExitCode(err error) (int, bool) {
	var exit interface{ ExitCode() int }
	if errors.As(err, &exit) {
		return exit.ExitCode(), true
	}
	return 0, false
}
