package download

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/proctree"
)

// ExecRunner abstracts process execution so the runner arg builders are
// unit-testable without network access (v2 test mandate M5.1/M5.2).
type ExecRunner interface {
	Run(ctx context.Context, opts ExecOptions) (stdout, stderr string, err error)
}

// ExecOptions carries one subprocess invocation.
type ExecOptions struct {
	Binary    string
	Args      []string
	Dir       string
	Timeout   int64 // milliseconds, 0 = no timeout
	ProxyURL  string
	OutputCap int // max bytes of stdout/stderr to keep (default 128 KiB)
	// Env appends extra "KEY=value" entries to the inherited environment.
	Env []string
	// DisableProxy strips every inherited HTTP(S)/ALL/NO proxy variable from
	// the child environment and pins NO_PROXY=* instead. The parent environment
	// is never modified.
	DisableProxy bool
}

// Sentinel kinds for errors.Is-style classification. Every runner failure is
// wrapped around one of these, so callers classify with errors.Is and never
// depend on a concrete error type.
var (
	ErrTimeout           = errors.New("download: subprocess timeout")
	ErrRateLimited       = errors.New("download: rate limited")
	ErrFileTooLarge      = errors.New("download: file too large")
	ErrUnsupportedURL    = errors.New("download: unsupported url")
	ErrDependencyMissing = errors.New("download: dependency missing")
	ErrSubprocessFailed  = errors.New("download: subprocess failed")
	ErrOutputTruncated   = errors.New("download: subprocess output truncated")
	// Typed failure causes used by resolver fallback. Private/deleted/invalid
	// are permanent; no-video/static/access-challenge are transient hints.
	ErrNoMedia         = errors.New("download: no media found")
	ErrAccessChallenge = errors.New("download: access challenge")
	// ErrUnavailable means provider says private/deleted/no longer available;
	// v1 PRIVATE_OR_REMOVED is permanent for both retry and cross-resolver/API
	// fallback (types.js:110-120). It is never a transport condition.
	ErrUnavailable = errors.New("download: media private or unavailable")
	// A send after either sentinel would duplicate acknowledged media.
	ErrAlbumPartial = errors.New("download: album partially sent")
	ErrMediaPartial = errors.New("download: media partially sent")
)

// YTDLPBinary names the yt-dlp executable this runner drives.
const YTDLPBinary = "yt-dlp"

// GalleryDLBinary names the gallery-dl executable this runner drives.
const GalleryDLBinary = "gallery-dl"

// ytdlpMaxFileMB is the default --max-filesize (v1 YTDLP_MAX_MB=150).
const ytdlpMaxFileMB = 150

// ytdlpMaxDurationSec bounds video length (v1 YTDLP_MAX_SECONDS=1800).
const ytdlpMaxDurationSec = 1800

// ytdlpTimeoutMs is the default subprocess timeout (v1 YTDLP_TIMEOUT_MS=180000).
const ytdlpTimeoutMs = 180000

// galleryDLTimeoutMs is the default subprocess timeout (v1 DEFAULT_TIMEOUT_MS=60000).
const galleryDLTimeoutMs = 60000

// galleryDLMaxItems caps one gallery run (v1 DEFAULT_MAX_ITEMS=10).
const galleryDLMaxItems = 10

// galleryDLMaxFileMB is the default --filesize-max (v1 GALLERY_DL_MAX_MB default 150).
const galleryDLMaxFileMB = 150

// galleryDLOutputTemplate is the safe filename template (v1 safeOutputTemplate).
const galleryDLOutputTemplate = "{category}_{id}_{num}.{extension}"

// ytdlpFilePrefix is the print-after-move marker v1 uses to locate output.
const ytdlpFilePrefix = "__RHIN_YTDLP_FILE__:"

// ytdlpOutputTemplate bounds title length so Windows MAX_PATH never explodes.
const ytdlpOutputTemplate = "%(title).120B-%(id)s.%(ext)s"

// YTDLPRunner drives yt-dlp.
type YTDLPRunner struct{}

// GalleryDLRunner drives gallery-dl.
type GalleryDLRunner struct{}

// YTDLPOptions tunes one yt-dlp invocation.
type YTDLPOptions struct {
	Kind       string // "video" | "audio" (default video)
	CookiesDir string // directory containing .cookies; "" disables cookie args
	CookieFile string // explicit cookie file path; overrides CookiesDir lookup
	ProxyURL   string
	MaxHeight  int    // video height cap (default 720)
	AudioFmt   string // audio only: m4a (default) | mp3 | opus
	// MaxFileMB caps the download (--max-filesize) in whole megabytes. <= 0
	// falls back to ytdlpMaxFileMB (v1 YTDLP_MAX_MB=150).
	MaxFileMB int
	// MaxFileBytes is an exact byte cap that takes precedence over MaxFileMB
	// when > 0, so a caller enforcing a shared byte budget rejects the same
	// file yt-dlp would. Emitted as a plain decimal --max-filesize value.
	MaxFileBytes int64
	// DisableCookies drops every cookie source, including an explicit
	// CookieFile, for callers that need a cookie-less run.
	DisableCookies bool
	// DisableProxy forces a direct run: no proxy environment is inherited and
	// yt-dlp gets --proxy "" to override any ambient setting.
	DisableProxy bool
	// NoRetry pins --retries 0 --fragment-retries 0 for a bounded one-shot run.
	NoRetry bool
}

// GalleryDLOptions tunes one gallery-dl invocation.
type GalleryDLOptions struct {
	Binary     string
	CookiesDir string
	CookieFile string
	ProxyURL   string
	MaxItems   int
	MaxFileMB  int
	// MaxFileBytes takes precedence over MaxFileMB when > 0 (exact bytes for
	// --filesize-max); MaxFileMB keeps the v1 "<n>M" behaviour otherwise.
	MaxFileBytes int64
	// DisableCookies drops every cookie source, including an explicit CookieFile.
	DisableCookies bool
	// DisableProxy forces a direct run and disables gallery-dl's proxy env lookup.
	DisableProxy bool
	// NoRetry pins --retries 0 for a bounded one-shot run.
	NoRetry bool
}

// ytdlpLookPath is a test seam for runtime/ffmpeg discovery.
var ytdlpLookPath = exec.LookPath

// ytdlpJSRuntime resolves the EJS runtime yt-dlp needs for YouTube extraction
// (v1 always passed node:<path>). An explicit env value wins; a missing runtime
// returns "", which must not fail the download.
func ytdlpJSRuntime() string {
	if v := strings.TrimSpace(os.Getenv("YTDLP_JS_RUNTIME")); v != "" {
		return v
	}
	for _, name := range []string{"node", "deno", "qjs"} {
		if p, err := ytdlpLookPath(name); err == nil && p != "" {
			return name + ":" + p
		}
	}
	return ""
}

// ytdlpConcurrentFragments returns -N when the env value is a sane count.
func ytdlpConcurrentFragments() int {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("YTDLP_CONCURRENT_FRAGMENTS")))
	if err != nil || n < 1 || n > 16 {
		return 0
	}
	return n
}

// ytdlpFFmpegDir returns the directory holding ffmpeg, or "" when absent.
func ytdlpFFmpegDir() string {
	if p, err := ytdlpLookPath("ffmpeg"); err == nil && p != "" {
		return filepath.Dir(p)
	}
	return ""
}

// BuildYTDLPArgs builds the discrete CLI args for one yt-dlp download.
// tempDir must be a confined per-job temp directory (the output template
// inside it is the only writable target). Audio vs video vs platform flags
// mirror v1 ytDlp.js#buildArgs.
func BuildYTDLPArgs(input, tempDir string, opts YTDLPOptions) []string {
	maxHeight := opts.MaxHeight
	if maxHeight <= 0 {
		maxHeight = 720
	}
	maxFileMB := opts.MaxFileMB
	if maxFileMB <= 0 {
		maxFileMB = ytdlpMaxFileMB
	}
	maxFileSize := fmt.Sprintf("%dM", maxFileMB)
	if opts.MaxFileBytes > 0 {
		maxFileSize = strconv.FormatInt(opts.MaxFileBytes, 10)
	}
	audioFmt := opts.AudioFmt
	if audioFmt == "" {
		audioFmt = "m4a"
	}
	isYouTube := strings.Contains(strings.ToLower(input), "youtube.com") ||
		strings.Contains(strings.ToLower(input), "youtu.be")

	retries := "2"
	if opts.NoRetry {
		retries = "0"
	}
	args := []string{
		"--ignore-config",
		"--no-playlist",
		"--no-warnings",
		"--newline",
		"--socket-timeout", "20",
		"--retries", retries,
		"--fragment-retries", retries,
		"--max-filesize", maxFileSize,
		// A live stream stops yt-dlp with its own exit code, see ytdlpExitLive.
		"--break-match-filters", "!is_live",
		"--match-filter", fmt.Sprintf("duration <= %d", ytdlpMaxDurationSec),
		"--paths", tempDir,
		"-o", ytdlpOutputTemplate,
		"--write-info-json",
		"--print", "after_move:" + ytdlpFilePrefix + "%(filepath)s",
	}
	if opts.NoRetry {
		// Extractor retries default to 3 and would outlive the zero CLI retries.
		args = append(args, "--extractor-retries", "0")
	}

	// YouTube extraction needs an external JS runtime plus EJS scripts; v1
	// passed both unconditionally. Missing pieces are skipped, never fatal.
	if rt := ytdlpJSRuntime(); rt != "" {
		args = append(args, "--js-runtimes", rt)
	}
	if rc := strings.TrimSpace(os.Getenv("YTDLP_REMOTE_COMPONENTS")); rc != "" {
		args = append(args, "--remote-components", rc)
	}
	if n := ytdlpConcurrentFragments(); n > 0 {
		args = append(args, "-N", strconv.Itoa(n))
	}
	if dir := ytdlpFFmpegDir(); dir != "" {
		args = append(args, "--ffmpeg-location", dir)
	}

	if cookiePath := ResolveCookieFile(input, opts, true); cookiePath != "" {
		args = append(args, "--cookies", cookiePath)
	}
	switch {
	case opts.DisableProxy:
		// An explicit empty value overrides any proxy inherited via env.
		args = append(args, "--proxy", "")
	case opts.ProxyURL != "":
		args = append(args, "--proxy", opts.ProxyURL)
	}
	if isYouTube {
		// Only an explicit operator override forces a client list. yt-dlp
		// 2026.12.12's own selection works with the cookie jar, while forcing
		// v1's old android,web,web_safari list with cookies returns only
		// storyboards (2026-12-21 production evidence), so no media format is
		// ever available. Let yt-dlp choose unless YTDLP_YOUTUBE_CLIENT is set.
		if clientArgs := strings.TrimSpace(os.Getenv("YTDLP_YOUTUBE_CLIENT")); clientArgs != "" {
			args = append(args, "--extractor-args", clientArgs)
		}
	}

	switch {
	case opts.Kind == "audio":
		args = append(args,
			"-f", "bestaudio/best",
			"-x",
			"--audio-format", audioFmt,
			"--audio-quality", "5",
		)
	case isYouTube:
		args = append(args,
			"-f", fmt.Sprintf(
				"bv*[ext=mp4][vcodec^=avc1][height<=%d]+ba[ext=m4a]/bv*[ext=mp4][height<=%d]+ba[ext=m4a]/bv*[height<=%d]+ba/b[height<=%d]/best",
				maxHeight, maxHeight, maxHeight, maxHeight),
			"--merge-output-format", "mp4",
			"--fixup", "never",
		)
	default:
		args = append(args,
			"-f", fmt.Sprintf("b[height<=%d]/bv*[height<=%d]+ba/best[height<=%d]/best", maxHeight, maxHeight, maxHeight),
		)
	}

	args = append(args, input)
	return args
}

// BuildGalleryDLArgs builds the discrete CLI args for one gallery-dl download.
// tempDir must be a confined per-job temp directory (the output template
// inside it is the only writable target). Mirrors v1 galleryDl.js#buildDownloadArgs.
func BuildGalleryDLArgs(input, tempDir string, opts GalleryDLOptions) []string {
	maxItems := opts.MaxItems
	if maxItems <= 0 {
		maxItems = galleryDLMaxItems
	}
	maxFileMB := opts.MaxFileMB
	if maxFileMB <= 0 {
		maxFileMB = galleryDLMaxFileMB
	}
	maxFileSize := fmt.Sprintf("%dM", maxFileMB)
	if opts.MaxFileBytes > 0 {
		maxFileSize = strconv.FormatInt(opts.MaxFileBytes, 10)
	}
	retries := "1"
	if opts.NoRetry {
		retries = "0"
	}
	args := []string{
		"--ignore-config",
		"--no-mtime",
		"--sleep", "0",
		"--sleep-request", "0",
		"--retries", retries,
		"--filesize-max", maxFileSize,
		"--range", fmt.Sprintf("1-%d", maxItems),
		"--directory", tempDir,
		"--filename", galleryDLOutputTemplate,
		"--write-metadata",
	}
	if cookiePath := ResolveCookieFile(input, opts.toCookieOpts(), false); cookiePath != "" {
		args = append(args, "--cookies", cookiePath)
	}
	switch {
	case opts.DisableProxy:
		args = append(args, "-o", "extractor.proxy-env=false")
	case opts.ProxyURL != "":
		args = append(args, "--proxy", opts.ProxyURL)
	}
	args = append(args, input)
	return args
}

func (o GalleryDLOptions) toCookieOpts() YTDLPOptions {
	return YTDLPOptions{CookiesDir: o.CookiesDir, CookieFile: o.CookieFile, DisableCookies: o.DisableCookies}
}

// ResolveCookieFile picks the cookie file for one invocation: an explicit
// path wins, otherwise the provider file for the download URL, then the merged
// exports (v1 cookieRegistry#cookieCandidatesFor: provider-specific first,
// generic last — never a blanket first-instagram file for an unrelated host).
// Only file existence is consulted; cookie contents are never read.
//
// DisableCookies drops every candidate, including an explicit CookieFile.
//
// respectIPBound is this deployment's local policy, not a universal provider
// fact: yt-dlp opts out of replaying IP-bound sessions, while gallery-dl keeps
// them as a last resort (different transport).
func ResolveCookieFile(input string, opts YTDLPOptions, respectIPBound bool) string {
	if opts.DisableCookies {
		return ""
	}
	var candidates []string
	// v1 filters every candidate by existsSync: a configured-but-missing jar
	// falls through instead of making --cookies point at a nonexistent path.
	if opts.CookieFile != "" {
		p, err := filepath.Abs(opts.CookieFile)
		if err != nil {
			p = opts.CookieFile
		}
		candidates = append(candidates, p)
	}
	if opts.CookiesDir != "" {
		// The runner launches yt-dlp with Dir = tempDir, so a relative --cookies
		// path would resolve under the temp dir instead of the bot root. Anchor it.
		dir, err := filepath.Abs(opts.CookiesDir)
		if err != nil {
			dir = opts.CookiesDir
		}
		for _, name := range cookieCandidatesFor(input, respectIPBound) {
			candidates = append(candidates, filepath.Join(dir, name))
		}
	}
	for _, p := range candidates {
		if p == "" {
			continue
		}
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

// cookieCandidatesFor lists the cookie file names to try for a URL, ordered
// provider-specific first then the merged exports (v1 PROVIDER_COOKIE_FILES +
// GENERIC_COOKIE_FILES). With respectIPBound set, this deployment skips
// IP-bound hosts (YouTube, Facebook): replaying a session bound to the
// exporter's IP makes extraction fail on content that downloads fine
// cookie-less. That skip is a local policy, not a universal provider rule.
func cookieCandidatesFor(input string, respectIPBound bool) []string {
	if respectIPBound && isIPBoundCookieHost(input) {
		return nil
	}
	var names []string
	if provider := providerCookieFileFor(input); provider != "" {
		names = append(names, provider)
	}
	return append(names, "cookies-active.txt", "cookies.txt")
}

// providerCookies names the cookie file of each site.
var providerCookies = []struct {
	file   string
	suffix []string
}{
	{"tiktok-cookies.txt", []string{"tiktok.com", "douyin.com"}},
	{"instagram-cookies.txt", []string{"instagram.com"}},
	{"reddit-cookies.txt", []string{"reddit.com", "redd.it"}},
	{"x-cookies.txt", []string{"x.com", "twitter.com"}},
	{"pinterest-cookies.txt", []string{"pinterest.com", "pin.it"}},
	{"youtube-cookies.txt", []string{"youtube.com", "youtu.be", "music.youtube.com"}},
	{"facebook-cookies.txt", []string{"facebook.com", "fb.watch", "fb.com"}},
}

// providerCookieFileFor maps a host to its provider cookie file name, or ""
// when the host has none (v1 providerCookieFileFor).
func providerCookieFileFor(input string) string {
	host := hostnameOf(input)
	for _, entry := range providerCookies {
		if hostMatches(host, entry.suffix) {
			return entry.file
		}
	}
	return ""
}

// isIPBoundCookieHost reports whether a URL's host is in this deployment's
// IP-bound set (v1 IP_BOUND_HOSTS, kept as a local policy). A bare non-URL input
// falls back to a substring check, matching v1's hostnameOf-empty branch.
func isIPBoundCookieHost(input string) bool {
	host := hostnameOf(input)
	if host != "" {
		return hostMatches(host, []string{"youtube.com", "youtu.be", "music.youtube.com", "facebook.com", "fb.watch", "fb.com"})
	}
	lower := strings.ToLower(input)
	return strings.Contains(lower, "youtube.com") || strings.Contains(lower, "youtu.be")
}

// hostnameOf extracts the lowercased host from a URL, or "" when input is not
// a parseable URL (v1 hostnameOf).
func hostnameOf(input string) string {
	u, err := url.Parse(strings.TrimSpace(input))
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// hostMatches reports whether host equals, or is a subdomain of, any suffix.
func hostMatches(host string, suffixes []string) bool {
	for _, s := range suffixes {
		if host == s || strings.HasSuffix(host, "."+s) {
			return true
		}
	}
	return false
}

// maxCookieJarBytes caps the opaque jar copied into a job temp dir.
const maxCookieJarBytes = 1 << 20

// errCookieNotRegular rejects a symlink/device/directory cookie source.
var errCookieNotRegular = errors.New("download: cookie file is not a regular file")

// prepareCookies resolves the source jar for one invocation and copies it into
// tempDir so the CLI can rewrite its own copy without touching the master jar.
func prepareCookies(input, tempDir string, opts YTDLPOptions, respectIPBound bool) (string, error) {
	return copyCookieJar(ResolveCookieFile(input, opts, respectIPBound), tempDir)
}

// copyCookieJar copies src (opaque bytes, never inspected) to a fresh 0600 file
// in tempDir. An empty src means "no cookie". Invalid sources are rejected
// rather than silently dropped, and the size cap is checked before writing.
func copyCookieJar(src, tempDir string) (string, error) {
	if src == "" {
		return "", nil
	}
	info, err := os.Lstat(src)
	if err != nil {
		return "", fmt.Errorf("download: cookie file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: %s", errCookieNotRegular, filepath.Base(src))
	}
	f, err := os.Open(src)
	if err != nil {
		return "", fmt.Errorf("download: cookie file: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxCookieJarBytes+1))
	if err != nil {
		return "", fmt.Errorf("download: cookie file: %w", err)
	}
	if len(data) > maxCookieJarBytes {
		return "", fmt.Errorf("%w: cookie file exceeds %d bytes", ErrFileTooLarge, maxCookieJarBytes)
	}
	out, err := os.CreateTemp(tempDir, ".rhin-cookies-*")
	if err != nil {
		return "", fmt.Errorf("download: cookie copy: %w", err)
	}
	name := out.Name()
	if _, err := out.Write(data); err != nil {
		_ = out.Close()
		_ = os.Remove(name)
		return "", fmt.Errorf("download: cookie copy: %w", err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(name)
		return "", fmt.Errorf("download: cookie copy: %w", err)
	}
	if err := os.Chmod(name, 0o600); err != nil {
		_ = os.Remove(name)
		return "", fmt.Errorf("download: cookie copy: %w", err)
	}
	return name, nil
}

// Run executes one yt-dlp download. input must already be SSRF-validated by
// the caller (Queue.Submit does this); tempDir is the confined output dir.
func (YTDLPRunner) Run(ctx context.Context, exec ExecRunner, input, tempDir string, opts YTDLPOptions) (string, error) {
	cookiePath, err := prepareCookies(input, tempDir, opts, true)
	if err != nil {
		return "", err
	}
	// Point at the private copy only: clearing CookiesDir prevents the arg
	// builder from resolving a different fallback candidate.
	opts.CookieFile, opts.CookiesDir = cookiePath, ""
	args := BuildYTDLPArgs(input, tempDir, opts)
	execOpts := ExecOptions{
		Binary:       YTDLPBinary,
		Args:         args,
		Dir:          tempDir,
		Timeout:      ytdlpTimeoutMs,
		DisableProxy: opts.DisableProxy,
	}
	if !opts.DisableProxy {
		execOpts.ProxyURL = opts.ProxyURL
	}
	out, stderr, err := exec.Run(ctx, execOpts)
	if err != nil {
		return "", withSubprocessDiagnostic(classifyYTDLPError(err), stderr)
	}
	p := extractPrintedFile(out, ytdlpFilePrefix, tempDir)
	if p == "" {
		return "", fmt.Errorf("%w: yt-dlp finished but no output file found", ErrSubprocessFailed)
	}
	// --max-filesize only skips formats whose size is known before the
	// download; an unknown size is checked here so an over-cap staging file is
	// deleted instead of being classified or sent.
	if err := rejectOversizedOutput(p, opts.MaxFileBytes); err != nil {
		return "", err
	}
	return p, nil
}

// rejectOversizedOutput deletes a finished staging file above cap and returns
// the shared size failure, so neither the classifier nor a send ever sees it.
func rejectOversizedOutput(path string, cap int64) error {
	if cap <= 0 {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("download: output: %w", err)
	}
	if info.Size() <= cap {
		return nil
	}
	_ = os.Remove(path)
	return fmt.Errorf("%w: %w", ErrFileTooLarge, media.TooLarge(uint64(info.Size()), cap))
}

// RunAll reads finished files, not stdout: gallery-dl --print disables actual
// downloading. Keep .part files enabled so interrupted bytes cannot look done.
func (GalleryDLRunner) RunAll(ctx context.Context, runner ExecRunner, input, tempDir string, opts GalleryDLOptions) ([]string, error) {
	cookiePath, prepErr := prepareCookies(input, tempDir, opts.toCookieOpts(), false)
	if prepErr != nil {
		return nil, prepErr
	}
	// Point at the private copy only: clearing CookiesDir prevents the arg
	// builder from resolving a different fallback candidate.
	opts.CookieFile, opts.CookiesDir = cookiePath, ""
	args := BuildGalleryDLArgs(input, tempDir, opts)
	bin := opts.Binary
	if bin == "" {
		bin = GalleryDLBinary
	}
	execOpts := ExecOptions{
		Binary:       bin,
		Args:         args,
		Dir:          tempDir,
		Timeout:      galleryDLTimeoutMs,
		DisableProxy: opts.DisableProxy,
	}
	if !opts.DisableProxy {
		execOpts.ProxyURL = opts.ProxyURL
	}
	_, stderr, runErr := runner.Run(ctx, execOpts)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var paths []string
	var skippedOverCap uint64
	err := filepath.WalkDir(tempDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != tempDir && strings.HasPrefix(entry.Name(), ".") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".jpg", ".jpeg", ".png", ".webp", ".gif", ".mp4", ".webm", ".mov":
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if opts.MaxFileBytes > 0 && info.Size() > opts.MaxFileBytes {
				// Postflight per-file cap, like v1's galleryDl size skip: an
				// unknown pre-download size can still land a file over the cap.
				// A mixed batch keeps the under-cap files; if nothing survives,
				// the caller gets the real size and cap below.
				if size := uint64(info.Size()); size > skippedOverCap {
					skippedOverCap = size
				}
				_ = os.Remove(path)
				return nil
			}
			if info.Size() > 0 {
				paths = append(paths, path)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("download: collect gallery files: %w", err)
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		partial := errors.As(runErr, &exitErr) && exitErr.ExitCode() == 4
		if !partial || len(paths) == 0 || errors.Is(runErr, ErrOutputTruncated) || errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) {
			return nil, withSubprocessDiagnostic(classifyGalleryDLError(runErr), stderr)
		}
		// Return the finished files AND the error: callers may deliver useful
		// partial media, but must not claim a complete download or charge success.
		runErr = withSubprocessDiagnostic(classifyGalleryDLError(runErr), stderr)
	}
	if len(paths) == 0 {
		if skippedOverCap > 0 {
			// Everything downloaded was above the per-file cap: report the real
			// size and limit instead of pretending no file was produced.
			return nil, fmt.Errorf("%w: %w", ErrFileTooLarge, media.TooLarge(skippedOverCap, opts.MaxFileBytes))
		}
		return nil, fmt.Errorf("%w: gallery-dl finished but no output file found", ErrSubprocessFailed)
	}
	// Stable media order even for galleries containing item 2 and item 10.
	sort.SliceStable(paths, func(i, j int) bool { return naturalPathLess(paths[i], paths[j]) })
	limit := opts.MaxItems
	if limit <= 0 {
		limit = galleryDLMaxItems
	}
	if len(paths) > limit {
		paths = paths[:limit]
	}
	return paths, runErr
}

func naturalPathLess(a, b string) bool {
	for a != "" && b != "" {
		if a[0] >= '0' && a[0] <= '9' && b[0] >= '0' && b[0] <= '9' {
			i, j := 0, 0
			for i < len(a) && a[i] >= '0' && a[i] <= '9' {
				i++
			}
			for j < len(b) && b[j] >= '0' && b[j] <= '9' {
				j++
			}
			x, y := strings.TrimLeft(a[:i], "0"), strings.TrimLeft(b[:j], "0")
			if len(x) != len(y) {
				return len(x) < len(y)
			}
			if x != y {
				return x < y
			}
			a, b = a[i:], b[j:]
			continue
		}
		if a[0] != b[0] {
			return a[0] < b[0]
		}
		a, b = a[1:], b[1:]
	}
	return a == "" && b != ""
}

// extractPrintedFile finds the last printed output path inside tempDir.
func extractPrintedFile(stdout, prefix, tempDir string) string {
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		p := strings.TrimSpace(strings.TrimPrefix(line, prefix))
		if p == "" {
			continue
		}
		// Confined to tempDir: a printed path outside it is never trusted.
		if rel, err := filepath.Rel(tempDir, p); err == nil && !strings.HasPrefix(rel, "..") {
			return p
		}
	}
	return ""
}

// ytdlpExitLive is yt-dlp's exit code when --break-match-filters stops it.
const ytdlpExitLive = 101

// classifyYTDLPError maps a failed yt-dlp run onto the shared error kinds.
func classifyYTDLPError(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == ytdlpExitLive {
		return fmt.Errorf("%w: %w", ErrLive, err)
	}
	for _, kind := range []error{ErrUnsupportedURL, ErrRateLimited, ErrFileTooLarge, ErrDependencyMissing, ErrUnavailable, ErrNoMedia, ErrAccessChallenge} {
		if errors.Is(err, kind) {
			return fmt.Errorf("download: yt-dlp: %w", err)
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, ErrOutputTruncated) {
		return fmt.Errorf("%w: %w", ErrSubprocessFailed, err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrTimeout, err)
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "timeout"):
		return fmt.Errorf("%w: %w", ErrTimeout, err)
	case strings.Contains(msg, "max-filesize") || strings.Contains(msg, "file too large") ||
		strings.Contains(msg, "file terlalu besar") || strings.Contains(msg, "larger than max"):
		return fmt.Errorf("%w: %w", ErrFileTooLarge, err)
	case strings.Contains(msg, "unsupported url"):
		return fmt.Errorf("%w: %w", ErrUnsupportedURL, err)
	case strings.Contains(msg, "private") || strings.Contains(msg, "deleted") ||
		strings.Contains(msg, "no longer available"):
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	case strings.Contains(msg, "no video") || strings.Contains(msg, "no media") ||
		strings.Contains(msg, "static") || strings.Contains(msg, "photo post"):
		return fmt.Errorf("%w: %w", ErrNoMedia, err)
	case strings.Contains(msg, "challenge") || strings.Contains(msg, "rehydration") ||
		strings.Contains(msg, "captcha") || strings.Contains(msg, "403 forbidden"):
		return fmt.Errorf("%w: %w", ErrAccessChallenge, err)
	case strings.Contains(msg, "enoent") || strings.Contains(msg, "executable file not found"):
		return fmt.Errorf("%w: %w", ErrDependencyMissing, err)
	default:
		return fmt.Errorf("%w: %w", ErrSubprocessFailed, err)
	}
}

// classifyGalleryDLError maps a failed gallery-dl run onto the shared kinds.
func classifyGalleryDLError(err error) error {
	for _, kind := range []error{ErrUnsupportedURL, ErrRateLimited, ErrFileTooLarge, ErrDependencyMissing, ErrUnavailable, ErrNoMedia, ErrAccessChallenge} {
		if errors.Is(err, kind) {
			return fmt.Errorf("download: gallery-dl: %w", err)
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, ErrOutputTruncated) {
		return fmt.Errorf("%w: %w", ErrSubprocessFailed, err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrTimeout, err)
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "timeout"):
		return fmt.Errorf("%w: %w", ErrTimeout, err)
	case strings.Contains(msg, "429 too many requests") || strings.Contains(msg, "rate limit"):
		return fmt.Errorf("%w: %w", ErrRateLimited, err)
	case strings.Contains(msg, "filesize-max") || strings.Contains(msg, "file too large"):
		return fmt.Errorf("%w: %w", ErrFileTooLarge, err)
	case strings.Contains(msg, "unsupported url") || strings.Contains(msg, "no extractor"):
		return fmt.Errorf("%w: %w", ErrUnsupportedURL, err)
	case strings.Contains(msg, "private") || strings.Contains(msg, "deleted") ||
		strings.Contains(msg, "no longer available"):
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	case strings.Contains(msg, "no video") || strings.Contains(msg, "no media") ||
		strings.Contains(msg, "static") || strings.Contains(msg, "photo post"):
		return fmt.Errorf("%w: %w", ErrNoMedia, err)
	case strings.Contains(msg, "challenge") || strings.Contains(msg, "rehydration") ||
		strings.Contains(msg, "captcha") || strings.Contains(msg, "403 forbidden") ||
		strings.Contains(msg, "authrequired") || strings.Contains(msg, "must be logged in") ||
		strings.Contains(msg, "blocked by network security"):
		return fmt.Errorf("%w: %w", ErrAccessChallenge, err)
	case strings.Contains(msg, "enoent") || strings.Contains(msg, "executable file not found"):
		return fmt.Errorf("%w: %w", ErrDependencyMissing, err)
	default:
		return fmt.Errorf("%w: %w", ErrSubprocessFailed, err)
	}
}

// SystemExec is the production ExecRunner: a plain os/exec subprocess with a
// real deadline, optional proxy env, and bounded output.
type SystemExec struct{}

// cappedWriter keeps at most limit bytes and discards the rest, so a runaway or
// noisy subprocess can never grow the parent's memory. The write always reports
// the full length so the exec copy loop keeps draining the pipe — a child that
// wrote past the cap keeps running instead of blocking on a full pipe.
type cappedWriter struct {
	buf   bytes.Buffer
	limit int
	trunc bool
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	if remaining := w.limit - w.buf.Len(); remaining > 0 {
		if len(p) <= remaining {
			w.buf.Write(p)
		} else {
			w.buf.Write(p[:remaining])
			w.trunc = true
		}
	} else if len(p) > 0 {
		w.trunc = true
	}
	return len(p), nil
}

func (w *cappedWriter) String() string { return w.buf.String() }

// stripProxyEnv removes every HTTP(S)/ALL/NO proxy entry (any case) so a child
// started with DisableProxy cannot pick up an ambient proxy.
func stripProxyEnv(env []string) []string {
	out := env[:0]
	for _, kv := range env {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if strings.EqualFold(key, "http_proxy") || strings.EqualFold(key, "https_proxy") ||
			strings.EqualFold(key, "all_proxy") || strings.EqualFold(key, "no_proxy") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// Run executes opts via os/exec. opts.Timeout (ms) bounds the run in addition
// to ctx; when it elapses the child is killed and the returned error wraps the
// context error so callers classify it as a timeout.
func (SystemExec) Run(ctx context.Context, opts ExecOptions) (string, string, error) {
	if opts.Binary == "" {
		return "", "", errors.New("download: binary is required")
	}
	runCtx := ctx
	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, time.Duration(opts.Timeout)*time.Millisecond)
		defer cancel()
	}
	cmd := exec.CommandContext(runCtx, opts.Binary, opts.Args...)
	proctree.Configure(cmd, proctree.DefaultGrace)
	if opts.Dir != "" {
		cmd.Dir = opts.Dir
	}
	limit := opts.OutputCap
	if limit <= 0 {
		limit = 128 * 1024
	}
	stdout := &cappedWriter{limit: limit}
	stderr := &cappedWriter{limit: limit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if opts.DisableProxy || opts.ProxyURL != "" || len(opts.Env) > 0 {
		env := append(os.Environ(), opts.Env...)
		switch {
		case opts.DisableProxy:
			// Direct mode: no inherited proxy may reach the child, and the
			// wildcard NO_PROXY keeps any tool from finding a bypass. The
			// parent environment stays untouched because os.Environ returns a copy.
			env = stripProxyEnv(env)
			env = append(env, "NO_PROXY=*", "no_proxy=*")
		case opts.ProxyURL != "":
			// Explicit proxy: strip every ambient proxy first so an inherited
			// ALL_PROXY/NO_PROXY cannot bypass or override the configured one.
			env = stripProxyEnv(env)
			env = append(env,
				"HTTP_PROXY="+opts.ProxyURL, "HTTPS_PROXY="+opts.ProxyURL, "ALL_PROXY="+opts.ProxyURL,
				"http_proxy="+opts.ProxyURL, "https_proxy="+opts.ProxyURL, "all_proxy="+opts.ProxyURL,
				"NO_PROXY=", "no_proxy=")
		}
		cmd.Env = env
	}
	err := cmd.Run()
	if stdout.trunc || stderr.trunc {
		err = errors.Join(err, ErrOutputTruncated)
	}
	if err != nil {
		// Classify diagnostic text without returning it: stderr may include
		// private URLs or cookies. Preserve the process cause for errors.As.
		diagnostic := strings.ToLower(stderr.String())
		switch {
		case strings.Contains(diagnostic, "not currently live") || strings.Contains(diagnostic, "live stream recording is not available") || strings.Contains(diagnostic, "live event will begin"):
			err = errors.Join(err, ErrLive)
		case strings.Contains(diagnostic, "unsupported url") || strings.Contains(diagnostic, "no extractor"):
			err = errors.Join(err, ErrUnsupportedURL)
		case strings.Contains(diagnostic, "429") || strings.Contains(diagnostic, "rate limit"):
			err = errors.Join(err, ErrRateLimited)
		case strings.Contains(diagnostic, "max-filesize") || strings.Contains(diagnostic, "filesize-max"):
			err = errors.Join(err, ErrFileTooLarge)
		case strings.Contains(diagnostic, "private") || strings.Contains(diagnostic, "deleted") || strings.Contains(diagnostic, "no longer available"):
			err = errors.Join(err, ErrUnavailable)
		case strings.Contains(diagnostic, "no video") || strings.Contains(diagnostic, "no media") || strings.Contains(diagnostic, "static"):
			err = errors.Join(err, ErrNoMedia)
		case strings.Contains(diagnostic, "challenge") || strings.Contains(diagnostic, "rehydration") ||
			strings.Contains(diagnostic, "captcha") || strings.Contains(diagnostic, "403 forbidden") ||
			strings.Contains(diagnostic, "sign in to confirm") || strings.Contains(diagnostic, "not a bot") ||
			strings.Contains(diagnostic, "cookies") || strings.Contains(diagnostic, "authrequired") ||
			strings.Contains(diagnostic, "must be logged in") || strings.Contains(diagnostic, "blocked by network security"):
			err = errors.Join(err, ErrAccessChallenge)
		}
	}
	if err != nil {
		// exec.CommandContext reports the kill as an ExitError; surface the
		// context cause too so error classification sees the real reason.
		if ctxErr := runCtx.Err(); ctxErr != nil {
			err = errors.Join(err, ctxErr)
		}
	}
	return stdout.String(), stderr.String(), err
}
