package tools

// Readability gate ported from v1 isLikelyUnreadableFetchedContent
// (services/ai/webTools.js:1768-1779,2184-2189): browser challenge, captcha,
// login wall, JS shell and navigation-only junk are not evidence. A long real
// article that merely mentions Cloudflare/captcha stays readable.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode"
)

// safeFetchHTML is the narrow SafeFetch variant fetchDirectHTMLFallback needs:
// same public-IP pin + redirect revalidation + bounded body, but it also
// returns Content-Type so binary/JSON/PDF responses are refused before any
// text extraction claims evidence.
func safeFetchHTML(ctx context.Context, c *Catalog, rawURL string, maxBytes int) ([]byte, string, error) {
	cleaned, err := ValidatePublicURL(ctx, rawURL, c.lookupIP)
	if err != nil {
		return nil, "", err
	}
	client := NewPublicHTTPClient(c.opts.HTTPClient)
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > MaxRedirectHops {
			return fmt.Errorf("tools: redirect chain exceeded %d hops", MaxRedirectHops)
		}
		_, err := ValidatePublicURL(req.Context(), req.URL.String(), c.lookupIP)
		return err
	}
	defer closeOwnedTransport(client.Transport)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cleaned.String(), nil)
	if err != nil {
		return nil, "", fmt.Errorf("tools: invalid request URL")
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; rhinzero-go)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("tools: fetch: %w", SanitizeURLError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		// Typed so the direct fetch keeps its origin status for diagnostics.
		return nil, "", &httpStatusError{code: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil {
		return nil, "", fmt.Errorf("tools: read: %w", err)
	}
	if len(body) > maxBytes {
		return nil, "", fmt.Errorf("tools: response exceeded %d bytes", maxBytes)
	}
	return body, resp.Header.Get("Content-Type"), nil
}

var fetchStrongBlockPhrases = []string{
	"enable javascript",
	"please enable js",
	"checking your browser",
	"just a moment",
	"verify you are human",
	"attention required",
	"turnstile",
	"captcha",
	"access denied",
	"login required",
	"sign in to continue",
	"cf-chl",
}

var fetchSoftBlockPhrases = []string{"cloudflare", "forbidden"}

var fetchShellPhrases = []string{"__next", "webpack", "vite", "app-root", "root", "<noscript"}

var fetchNavigationPhrases = []string{
	"home", "daftar novel", "bookmark", "comments", "prev chapter", "next chapter",
	"login", "register", "search menu", "genres", "popular novel", "novel updates",
}

func normalizeFetchedText(content string) string {
	if strings.IndexByte(content, '<') >= 0 {
		content = extractHTMLText(content)
	}
	return strings.Join(strings.Fields(content), " ")
}

func readableWordCount(content string) int {
	n := 0
	for _, word := range strings.Fields(normalizeFetchedText(content)) {
		hasLetter := false
		for _, r := range word {
			if unicode.IsLetter(r) || unicode.IsNumber(r) {
				hasLetter = true
				break
			}
		}
		if hasLetter {
			n++
		}
	}
	return n
}

func countPhrases(lower string, phrases []string) int {
	n := 0
	for _, p := range phrases {
		if strings.Contains(lower, p) {
			n++
		}
	}
	return n
}

func isLikelyUnreadableFetchedContent(content string) bool {
	value := normalizeFetchedText(content)
	if value == "" {
		return true
	}
	lower := strings.ToLower(value)
	words := readableWordCount(value)
	strong := countPhrases(lower, fetchStrongBlockPhrases)
	soft := countPhrases(lower, fetchSoftBlockPhrases)
	// Login/captcha/challenge phrases mark a short page as a wall. Long
	// articles can legitimately discuss captcha/Cloudflare.
	if strong > 0 && words < 200 {
		return true
	}
	if strong+soft >= 2 && words < 120 {
		return true
	}
	if soft > 0 && words < 60 {
		return true
	}
	shell := countPhrases(lower, fetchShellPhrases)
	navigation := countPhrases(lower, fetchNavigationPhrases)
	if words < 45 && navigation >= 6 {
		return true
	}
	return words < 30 && shell >= 1
}

// readableHTML extracts text and reports whether it is usable evidence.
func readableHTML(html string) (string, bool) {
	text := strings.TrimSpace(extractHTMLText(html))
	if text == "" || isLikelyUnreadableFetchedContent(text) {
		return "", false
	}
	return text, true
}
