package download

import (
	"path/filepath"
	"strings"
	"testing"
)

func mkCookieDir(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		writeFile(t, filepath.Join(dir, n), "# netscape\n")
	}
	return dir
}

// TestCookieCandidatesURLSpecific proves a provider file is chosen only for a
// URL on that provider — never the universal first-instagram file (the old
// behavior a URL-blind lookup produced).
func TestCookieCandidatesURLSpecific(t *testing.T) {
	dir := mkCookieDir(t, "instagram-cookies.txt", "reddit-cookies.txt")

	ig := resolveCookieFile("https://www.instagram.com/p/x", YTDLPOptions{CookiesDir: dir}, true)
	if filepath.Base(ig) != "instagram-cookies.txt" {
		t.Errorf("instagram URL picked %q, want instagram-cookies.txt", filepath.Base(ig))
	}
	rd := resolveCookieFile("https://www.reddit.com/r/x", YTDLPOptions{CookiesDir: dir}, true)
	if filepath.Base(rd) != "reddit-cookies.txt" {
		t.Errorf("reddit URL picked %q, want reddit-cookies.txt", filepath.Base(rd))
	}
	// A provider with no file of its own falls through to the generic exports,
	// not to an unrelated provider's file.
	writeFile(t, filepath.Join(dir, "cookies.txt"), "# merged\n")
	other := resolveCookieFile("https://vimeo.com/1", YTDLPOptions{CookiesDir: dir}, true)
	if filepath.Base(other) != "cookies.txt" {
		t.Errorf("vimeo URL picked %q, want the generic cookies.txt fallback", filepath.Base(other))
	}
}

// TestCookieRespectsIPBoundHosts proves yt-dlp drops cookies for IP-bound hosts
// (YouTube/Facebook) even when a provider/generic file exists, while gallery-dl
// (respectIPBound=false) may still use them.
func TestCookieRespectsIPBoundHosts(t *testing.T) {
	dir := mkCookieDir(t, "cookies-active.txt")

	if got := resolveCookieFile("https://www.youtube.com/watch?v=1", YTDLPOptions{CookiesDir: dir}, true); got != "" {
		t.Errorf("yt-dlp on YouTube must skip cookies, got %q", got)
	}
	if got := resolveCookieFile("https://www.youtube.com/watch?v=1", YTDLPOptions{CookiesDir: dir}, false); got == "" {
		t.Error("gallery-dl on YouTube may still use cookies; got none")
	}
}

// TestCookiePathIsAbsolute proves the resolved --cookies path is absolute: the
// runner launches yt-dlp with Dir = tempDir, so a relative path would resolve
// under the temp dir instead of the bot root.
func TestCookiePathIsAbsolute(t *testing.T) {
	dir := mkCookieDir(t, "instagram-cookies.txt")
	got := resolveCookieFile("https://www.instagram.com/p/x", YTDLPOptions{CookiesDir: dir}, true)
	if !filepath.IsAbs(got) {
		t.Errorf("cookie path %q is not absolute", got)
	}
}

// TestCookieExplicitFileWins proves an explicit CookieFile overrides the lookup.
func TestCookieExplicitFileWins(t *testing.T) {
	dir := mkCookieDir(t, "instagram-cookies.txt")
	explicit := filepath.Join(dir, "instagram-cookies.txt")
	got := resolveCookieFile("https://example.com/x", YTDLPOptions{CookiesDir: dir, CookieFile: explicit}, true)
	if got != explicit {
		t.Errorf("explicit CookieFile = %q, want %q", got, explicit)
	}
}

// TestAudioFormatOpusForVoice proves the runner accepts the opus audio format
// the voice-note plan asks for (codec parity, not m4a re-labelled as voice).
func TestAudioFormatOpusForVoice(t *testing.T) {
	args := BuildYTDLPArgs("https://example.com/a", t.TempDir(), YTDLPOptions{Kind: "audio", AudioFmt: "opus"})
	if !contains(args, "opus") {
		t.Errorf("opus audio format missing: %v", args)
	}
	if got := args[len(args)-1]; got != "https://example.com/a" {
		t.Errorf("input must stay last, got %q", got)
	}
}

// TestMaxFileMBOverride proves the caller's RAM cap becomes yt-dlp's
// --max-filesize, overriding the v1 150M default.
func TestMaxFileMBOverride(t *testing.T) {
	args := BuildYTDLPArgs("https://example.com/v", t.TempDir(), YTDLPOptions{MaxFileMB: 32})
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--max-filesize 32M") {
		t.Errorf("--max-filesize override not applied: %s", joined)
	}
}
