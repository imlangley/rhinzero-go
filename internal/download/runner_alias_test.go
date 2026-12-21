package download

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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

	ig := ResolveCookieFile("https://www.instagram.com/p/x", YTDLPOptions{CookiesDir: dir}, true)
	if filepath.Base(ig) != "instagram-cookies.txt" {
		t.Errorf("instagram URL picked %q, want instagram-cookies.txt", filepath.Base(ig))
	}
	rd := ResolveCookieFile("https://www.reddit.com/r/x", YTDLPOptions{CookiesDir: dir}, true)
	if filepath.Base(rd) != "reddit-cookies.txt" {
		t.Errorf("reddit URL picked %q, want reddit-cookies.txt", filepath.Base(rd))
	}
	// A provider with no file of its own falls through to the generic exports,
	// not to an unrelated provider's file.
	writeFile(t, filepath.Join(dir, "cookies.txt"), "# merged\n")
	other := ResolveCookieFile("https://bandcamp.com/1", YTDLPOptions{CookiesDir: dir}, true)
	if filepath.Base(other) != "cookies.txt" {
		t.Errorf("bandcamp URL picked %q, want the generic cookies.txt fallback", filepath.Base(other))
	}
}

// TestCookieRespectsIPBoundHosts proves yt-dlp drops cookies for IP-bound hosts
// (YouTube/Facebook) even when a provider/generic file exists, while gallery-dl
// (respectIPBound=false) may still use them.
func TestCookieRespectsIPBoundHosts(t *testing.T) {
	dir := mkCookieDir(t, "youtube-cookies.txt", "cookies-active.txt")

	if got := ResolveCookieFile("https://www.youtube.com/watch?v=1", YTDLPOptions{CookiesDir: dir}, true); got != "" {
		t.Errorf("yt-dlp on YouTube must skip cookies, got %q", got)
	}
	got := ResolveCookieFile("https://www.youtube.com/watch?v=1", YTDLPOptions{CookiesDir: dir}, false)
	if filepath.Base(got) != "youtube-cookies.txt" {
		t.Errorf("gallery-dl on YouTube picked %q, want youtube-cookies.txt", filepath.Base(got))
	}
}

// TestCookiePathIsAbsolute proves the resolved --cookies path is absolute: the
// runner launches yt-dlp with Dir = tempDir, so a relative path would resolve
// under the temp dir instead of the bot root.
func TestCookiePathIsAbsolute(t *testing.T) {
	dir := mkCookieDir(t, "instagram-cookies.txt")
	got := ResolveCookieFile("https://www.instagram.com/p/x", YTDLPOptions{CookiesDir: dir}, true)
	if !filepath.IsAbs(got) {
		t.Errorf("cookie path %q is not absolute", got)
	}
}

// TestCookieExplicitFileWins proves an explicit CookieFile overrides the lookup.
func TestCookieExplicitFileWins(t *testing.T) {
	dir := mkCookieDir(t, "instagram-cookies.txt")
	explicit := filepath.Join(dir, "instagram-cookies.txt")
	got := ResolveCookieFile("https://example.com/x", YTDLPOptions{CookiesDir: dir, CookieFile: explicit}, true)
	if got != explicit {
		t.Errorf("explicit CookieFile = %q, want %q", got, explicit)
	}
}

// TestCookieMissingExplicitFallsBack mirrors v1 resolveCookieFileFor: a
// configured override that is not on disk must never be passed to --cookies,
// otherwise yt-dlp rejects every download. A real generic jar wins instead.
func TestCookieMissingExplicitFallsBack(t *testing.T) {
	dir := mkCookieDir(t, "cookies.txt")
	missing := filepath.Join(dir, "overrides", "ytdlp.txt")
	got := ResolveCookieFile("https://example.com/x", YTDLPOptions{CookiesDir: dir, CookieFile: missing}, true)
	want := filepath.Join(dir, "cookies.txt")
	if got != want {
		t.Errorf("cookie path = %q, want existing fallback %q", got, want)
	}
}

// TestAudioFormatOpusForVoice proves the runner accepts the opus audio format
// the voice-note plan asks for (codec parity, not m4a re-labelled as voice).
func TestAudioFormatOpusForVoice(t *testing.T) {
	args := BuildYTDLPArgs("https://example.com/a", t.TempDir(), YTDLPOptions{Kind: "audio", AudioFmt: "opus"})
	if !slices.Contains(args, "opus") {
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

// TestYouTubeClientOverride pins the YTDLP_YOUTUBE_CLIENT override: the value
// is the full extractor-args string, and the default leaves client selection to
// yt-dlp (2026-12-21: forcing the old list with cookies returned only
// storyboards, so no media format was available).
func TestYouTubeClientOverride(t *testing.T) {
	const url = "https://www.youtube.com/watch?v=fixture"
	t.Setenv("YTDLP_YOUTUBE_CLIENT", "youtube:player_client=default,-web")
	args := strings.Join(BuildYTDLPArgs(url, t.TempDir(), YTDLPOptions{}), " ")
	if !strings.Contains(args, "--extractor-args youtube:player_client=default,-web") {
		t.Fatalf("override not applied: %s", args)
	}
	t.Setenv("YTDLP_YOUTUBE_CLIENT", "")
	args = strings.Join(BuildYTDLPArgs(url, t.TempDir(), YTDLPOptions{}), " ")
	if strings.Contains(args, "--extractor-args") {
		t.Fatalf("default must not force a client list: %s", args)
	}
}

// TestSystemExecHelper is not a test: it is the body of the local helper
// subprocess the SystemExec tests re-exec into (see systemExecHelper). It only
// runs when the env flag is set, so the normal test process never blocks here.
func TestSystemExecHelper(t *testing.T) {
	switch os.Getenv("RHIN_EXEC_HELPER") {
	case "":
		return
	case "hang":
		// Block far longer than any test deadline; SystemExec must kill us.
		time.Sleep(30 * time.Second)
	case "noise":
		// Stream far more than any cap; the parent must bound memory and the
		// pipe must keep draining (otherwise this Write would block).
		chunk := bytes.Repeat([]byte("x"), 64*1024)
		for i := 0; i < 512; i++ { // 32 MiB
			if _, err := os.Stdout.Write(chunk); err != nil {
				return
			}
		}
	case "env":
		// Print the proxy variables the child actually received so the parent
		// can prove DisableProxy stripped inherited values.
		for _, k := range []string{
			"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
			"http_proxy", "https_proxy", "all_proxy", "no_proxy",
		} {
			_, _ = os.Stdout.WriteString(k + "=" + os.Getenv(k) + "\n")
		}
	}
	os.Exit(0)
}

// systemExecHelper re-executes this test binary as a standalone subprocess
// running TestSystemExecHelper with the given mode, so SystemExec drives a real
// OS process instead of the in-process fakeExec.
func systemExecHelper(mode string) ExecOptions {
	return ExecOptions{
		Binary: os.Args[0],
		Args:   []string{"-test.run=TestSystemExecHelper"},
		Dir:    ".",
		Env:    []string{"RHIN_EXEC_HELPER=" + mode},
	}
}

// TestSystemExecKillsOnTimeout proves opts.Timeout is honoured against a real
// hanging subprocess: the child is killed at the deadline (not after its own
// 30s sleep) and the error classifies as a timeout.
func TestSystemExecKillsOnTimeout(t *testing.T) {
	opts := systemExecHelper("hang")
	opts.Timeout = 300 // ms
	start := time.Now()
	_, _, err := SystemExec{}.Run(context.Background(), opts)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected a timeout error from a hanging child")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if got := classifyYTDLPError(err); !errors.Is(got, ErrTimeout) {
		t.Fatalf("classify = %v, want ErrTimeout", got)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("deadline not enforced: child ran %v", elapsed)
	}
}

// TestSystemExecCapsNoisyOutput proves a real noisy subprocess cannot grow the
// parent's buffers past OutputCap, and is not deadlocked by a full pipe.
func TestSystemExecCapsNoisyOutput(t *testing.T) {
	const cap = 64 * 1024
	opts := systemExecHelper("noise")
	opts.OutputCap = cap
	opts.Timeout = 30_000

	done := make(chan struct{})
	var stdout, stderr string
	var err error
	go func() {
		stdout, stderr, err = SystemExec{}.Run(context.Background(), opts)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("SystemExec deadlocked on a noisy child (pipe not drained)")
	}
	if !errors.Is(err, ErrOutputTruncated) {
		t.Fatalf("truncated subprocess output must be a failure: %v (stderr: %s)", err, stderr)
	}
	if len(stdout) > cap {
		t.Fatalf("stdout kept %d bytes, want <= %d", len(stdout), cap)
	}
	if len(stdout) == 0 {
		t.Fatal("expected some captured output")
	}
}
