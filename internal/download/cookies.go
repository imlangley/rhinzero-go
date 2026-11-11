package download

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
)

// Cookie sync (v1 toolkit/downloaders/galleryDl.js#syncProviderCookieFiles):
// per-provider Netscape cookie files are regenerated from the merged
// yt-dlp exports when those are newer. v1 ran this synchronously on every
// download request (Bottleneck #3); v2 keeps the cache on an atomic.Pointer
// snapshot keyed by source mtimes, so the hot path does zero blocking file
// copies — the provider files are only rewritten when a merged source's
// mtime actually changed.

const cookiesDirName = ".cookies"

// SYNCED_COOKIE_PROVIDERS are the providers regenerated from the merged
// exports. Hand-maintained login files (e.g. tiktok-cookies.txt) are
// intentionally not touched, matching v1.
var syncedCookieProviders = []struct {
	file    string
	domains []string
}{
	{file: "instagram-cookies.txt", domains: []string{".instagram.com"}},
	{file: "reddit-cookies.txt", domains: []string{".reddit.com", "www.reddit.com", ".www.reddit.com"}},
	{file: "x-cookies.txt", domains: []string{".x.com", ".twitter.com", "x.com", "twitter.com", "www.x.com", "www.twitter.com"}},
}

// mergedCookieSources are the merged yt-dlp exports feeding the sync,
// newest-first by mtime.
var mergedCookieSources = []string{"cookies-active.txt", "cookies.txt"}

// loginCookieNames detects a login session row by cookie NAME. Login sessions
// must never be downgraded to guest rows: yt-dlp rewrites these files
// (refreshing the session) and strips any custom header we add.
const loginCookieNames = "\tsessionid\t\tsessionid_ss\t\tauth_token\t\treddit_session\t\tc_user\t\tsid_tt\t\tds_user_id\t"

// cookieSnapshot caches one sync generation: the max merged-source mtime the
// provider files were built from. A nil snapshot means "never synced".
type cookieSnapshot struct {
	mergedMTime int64
}

// CookieCache keeps the per-provider cookie files in step with the merged
// exports, asynchronously and only when a source file's mtime changes.
type CookieCache struct {
	root string

	snapshot atomic.Pointer[cookieSnapshot]

	// now is injectable for tests; defaults to time-based no-op.
	now func() int64

	// mu guards the in-flight sync so concurrent submissions only trigger one.
	syncing chan struct{}
}

// NewCookieCache builds a cache over root (the directory containing .cookies).
func NewCookieCache(root string) *CookieCache {
	return &CookieCache{
		root:    root,
		now:     func() int64 { return 0 },
		syncing: make(chan struct{}, 1),
	}
}

// cookiesDir is the .cookies directory this cache manages.
func (c *CookieCache) cookiesDir() string {
	return filepath.Join(c.root, cookiesDirName)
}

// Snapshot returns the current sync generation (never nil after the first
// SyncIfNeeded; before that it is nil so callers can distinguish "no cookies
// synced yet" from "synced and unchanged").
func (c *CookieCache) Snapshot() *cookieSnapshot {
	return c.snapshot.Load()
}

// SyncIfNeeded checks the merged sources' mtimes and, when any changed since
// the last sync, rewrites the provider files. Returns whether a sync ran.
// The check itself is two os.Stat calls on the merged sources — no blocking
// copy happens on the hot path unless a source really changed.
func (c *CookieCache) SyncIfNeeded() (bool, error) {
	current := c.snapshot.Load()
	mergedMTime, err := maxMergedMTime(c.cookiesDir())
	if err != nil || mergedMTime == 0 {
		// No merged exports yet: nothing to sync from (v1 returns early too).
		return false, err
	}
	if current != nil && current.mergedMTime == mergedMTime {
		return false, nil
	}
	return c.sync(mergedMTime)
}

// sync performs one provider-file rewrite and publishes the new snapshot.
// Serialized through the syncing channel so two goroutines never race.
func (c *CookieCache) sync(mergedMTime int64) (bool, error) {
	select {
	case c.syncing <- struct{}{}:
	default:
		// Another goroutine is already syncing; let it win.
		return false, nil
	}
	defer func() { <-c.syncing }()

	// Re-check under the lock: the source may have been synced in between.
	if cur := c.snapshot.Load(); cur != nil && cur.mergedMTime == mergedMTime {
		return false, nil
	}
	if err := syncProviderFiles(c.cookiesDir(), mergedMTime); err != nil {
		return false, err
	}
	c.snapshot.Store(&cookieSnapshot{mergedMTime: mergedMTime})
	return true, nil
}

// maxMergedMTime returns the newest mtime among the merged sources, or 0 when
// none exists. A missing source is not an error (v1 catches and continues).
func maxMergedMTime(dir string) (int64, error) {
	var latest int64
	for _, name := range mergedCookieSources {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		if m := info.ModTime().UnixMilli(); m > latest {
			latest = m
		}
	}
	return latest, nil
}

// syncProviderFiles regenerates each synced provider file from the merged
// sources. Provider files carrying login-session rows are skipped, matching
// v1; identical content is not rewritten.
func syncProviderFiles(dir string, mergedMTime int64) error {
	merged, err := readMergedLines(dir)
	if err != nil {
		return err
	}
	for _, provider := range syncedCookieProviders {
		target := filepath.Join(dir, provider.file)
		current, err := os.ReadFile(target)
		if err == nil {
			if containsLoginCookieRow(string(current)) {
				continue // never downgrade a login session to guest rows
			}
		}
		// err != nil: missing file -> generate fresh. This sync only runs when
		// a merged source's mtime changed, so a content comparison (not an
		// mtime race) decides whether the provider file is rewritten.
		body := providerBody(merged, provider.domains)
		if body == "" || body == string(current) {
			continue // nothing to write; leave any existing file alone
		}
		if err := os.WriteFile(target, []byte(body), 0o600); err != nil {
			return fmt.Errorf("download: write %s: %w", provider.file, err)
		}
	}
	return nil
}

// readMergedLines concatenates the merged sources' cookie rows, skipping
// comments and duplicates, matching v1's read order.
func readMergedLines(dir string) ([]string, error) {
	var lines []string
	seen := make(map[string]bool)
	for _, name := range mergedCookieSources {
		text, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		for _, line := range splitLines(string(text)) {
			if line == "" || seen[line] || isCommentLine(line) {
				continue
			}
			seen[line] = true
			lines = append(lines, line)
		}
	}
	return lines, nil
}

// isCommentLine reports whether a cookie row is a Netscape comment header.
func isCommentLine(line string) bool {
	return len(line) > 0 && line[0] == '#'
}

// splitLines splits on \n, trimming \r for Windows-edited exports.
func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			line := s[start:i]
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
			out = append(out, line)
			start = i + 1
		}
	}
	if start < len(s) {
		line := s[start:]
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		out = append(out, line)
	}
	return out
}

// providerBody builds one provider file's Netscape body from the merged rows,
// filtered to the provider's domains and de-duplicated by (domain, name).
func providerBody(merged []string, domains []string) string {
	allowed := make(map[string]bool, len(domains))
	for _, d := range domains {
		allowed[d] = true
	}
	var rows []string
	seen := make(map[string]bool)
	for _, line := range merged {
		fields := splitTabs(line)
		if len(fields) < 6 {
			continue
		}
		if !allowed[fields[0]] {
			continue
		}
		key := fields[0] + "\t" + fields[5]
		if seen[key] {
			continue
		}
		seen[key] = true
		rows = append(rows, line)
	}
	if len(rows) == 0 {
		return ""
	}
	return "# Netscape HTTP Cookie File\n# Auto-synced from cookies-active.txt + cookies.txt - do not edit.\n" +
		joinLines(rows) + "\n"
}

// containsLoginCookieRow reports whether any cookie row is a login-session
// row (matched by cookie NAME, not by a comment marker).
func containsLoginCookieRow(text string) bool {
	for _, line := range splitLines(text) {
		if isCommentLine(line) {
			continue
		}
		fields := splitTabs(line)
		if len(fields) < 6 {
			continue
		}
		switch fields[5] {
		case "sessionid", "sessionid_ss", "auth_token", "reddit_session", "c_user", "sid_tt", "ds_user_id":
			return true
		}
	}
	return false
}

func splitTabs(line string) []string {
	var out []string
	start := 0
	for i := 0; i < len(line); i++ {
		if line[i] == '\t' {
			out = append(out, line[start:i])
			start = i + 1
		}
	}
	out = append(out, line[start:])
	return out
}

func joinLines(rows []string) string {
	out := ""
	for i, r := range rows {
		if i > 0 {
			out += "\n"
		}
		out += r
	}
	return out
}
