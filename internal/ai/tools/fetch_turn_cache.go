package tools

// fetch_turn_cache.go — bounded per-turn fetch read receipts + readable bodies.
//
// Source: v1 webTools.js createTurnFetchCache:1477-1497 and
// executeWebFetchWithTurnCache:1500-1541. Only a readable, attributed page is
// marked read; failures, blocked URLs, challenge pages and unattributed pages
// never are. Read receipts are separate from retained bodies so a body dropped
// by a bound does not turn a real read into "not read" evidence. The cache
// lives on TurnState (one per turn), never global and never across chats.

import (
	"context"
	"crypto/sha256"
	"net/url"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

const (
	// maxFetchCacheEntries bounds retained page BODIES. Bodies are large, so a
	// body dropped by this cap must not erase the read evidence.
	maxFetchCacheEntries = 48
	// maxFetchReadReceipts bounds fixed-size read receipts for one turn. It is
	// distinct from the body cap and comfortably covers the turn's attainable
	// fetch count (40 rounds * 8 URLs = 320); it is fixed metadata only.
	maxFetchReadReceipts = 512
	// maxFetchTitleRunes bounds stored titles; URL/query case is preserved by
	// the key, so titles are metadata only.
	maxFetchTitleRunes = 1024
)

// fetchPage is one readable page, already attributed to the URL it came from.
// URL is the ACTUAL source returned by the gateway/fallback, not the cache key.
type fetchPage struct {
	URL     string
	Title   string
	Content string
}

// fetchURLKey is the ONE normalization shared by cache keys, read receipts and
// page attribution. It lowercases only scheme/hostname, preserves path/query
// case and www distinction (case-sensitive resources and signed queries), keeps
// an explicit port, drops the fragment and normalizes an empty path to "/".
//
// v1 normalizeFetchUrlKey lowercases the whole URL and strips www; that source
// behavior is a correctness bug for case-sensitive paths/queries and is NOT
// copied here.
func fetchURLKey(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" {
		host += ":" + port
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	key := scheme + "://" + host + path
	if u.RawQuery != "" {
		key += "?" + u.RawQuery
	}
	return key
}

// fetchCacheKey is the body map key (same helper as attribution).
func fetchCacheKey(raw string) string { return fetchURLKey(raw) }

// fetchReceiptKey is a fixed 32-byte receipt key. Hashing the normalized URL
// keeps receipts small even for very long signed queries; ok=false means the
// URL is not a usable http(s) URL.
func fetchReceiptKey(raw string) ([32]byte, bool) {
	key := fetchURLKey(raw)
	if key == "" {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(key)), true
}

func (s *TurnState) cachedFetch(rawURL string) (fetchPage, bool) {
	if s == nil || len(s.fetchCache) == 0 {
		return fetchPage{}, false
	}
	key := fetchCacheKey(rawURL)
	if key == "" {
		return fetchPage{}, false
	}
	page, ok := s.fetchCache[key]
	if !ok || strings.TrimSpace(page.Content) == "" {
		return fetchPage{}, false
	}
	return page, true
}

// MarkFetchRead records that a readable, attributed page was obtained for
// rawURL, even when its body is too large to retain. Fixed-size metadata only.
func (s *TurnState) MarkFetchRead(rawURL string) {
	if s == nil {
		return
	}
	key, ok := fetchReceiptKey(rawURL)
	if !ok {
		return
	}
	if s.fetchRead == nil {
		s.fetchRead = make(map[[32]byte]bool)
	}
	if len(s.fetchRead) >= maxFetchReadReceipts {
		return
	}
	s.fetchRead[key] = true
}

func (s *TurnState) fetchWasRead(rawURL string) bool {
	if s == nil || len(s.fetchRead) == 0 {
		return false
	}
	key, ok := fetchReceiptKey(rawURL)
	return ok && s.fetchRead[key]
}

// putFetchPage caches one readable page under its actual URL. The read receipt
// is recorded first and survives any body/aggregate/metadata bound. perEntry
// and aggregate are budgets; aggregate counts body + title + URL overhead.
func (s *TurnState) putFetchPage(page fetchPage, perEntry, aggregate int) {
	if s == nil || strings.TrimSpace(page.Content) == "" {
		return
	}
	key := fetchCacheKey(page.URL)
	if key == "" {
		return
	}
	s.MarkFetchRead(page.URL)
	if s.fetchCache == nil {
		s.fetchCache = make(map[string]fetchPage)
	}
	if _, exists := s.fetchCache[key]; exists {
		return
	}
	if len(s.fetchCache) >= maxFetchCacheEntries {
		return
	}
	content := fitContentToBudget(page.Content, perEntry)
	if strings.TrimSpace(content) == "" {
		return
	}
	title := ai.CutUTF16(page.Title, maxFetchTitleRunes)
	bytes := len(content) + len(title) + len(page.URL)
	if aggregate > 0 && s.fetchCacheBytes+bytes > aggregate {
		return
	}
	page.Content = content
	page.Title = title
	s.fetchCache[key] = page
	s.fetchCacheBytes += bytes
}

// MissingFetchURLs returns the distinct trusted URLs with no read receipt in
// this turn, preserving caller order. A body dropped by a bound is still read.
// It performs no network I/O.
func (s *TurnState) MissingFetchURLs(urls []string) []string {
	if len(urls) == 0 {
		return nil
	}
	out := make([]string, 0, len(urls))
	seen := make(map[string]bool, len(urls))
	for _, raw := range urls {
		key := fetchCacheKey(raw)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		if !s.fetchWasRead(raw) {
			out = append(out, raw)
		}
	}
	return out
}

// turnStateKey carries the per-turn state into tool execution without changing
// the ai.Tool interface or the shared ToolContext contract.
type turnStateKey struct{}

func withTurnState(ctx context.Context, state *TurnState) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, turnStateKey{}, state)
}

func turnStateFromContext(ctx context.Context) *TurnState {
	state, _ := ctx.Value(turnStateKey{}).(*TurnState)
	return state
}
