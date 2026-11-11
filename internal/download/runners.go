package download

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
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
	ProxyEnv  bool // also export http_proxy/https_proxy for the child
	OutputCap int  // max bytes of stdout/stderr to keep (default 128 KiB)
	// Env appends extra "KEY=value" entries to the inherited environment.
	Env []string
}

// RunnerError classifies a failed download subprocess (v1 error taxonomy,
// mapped onto the resolver chain kinds v2 callers already know).
type RunnerError struct {
	Kind    string // "timeout" | "rate_limited" | "file_too_large" | "unsupported_url" | "dependency_missing" | "failed"
	Message string
}

func (e *RunnerError) Error() string { return e.Message }

// Sentinel kinds for errors.Is-style classification.
var (
	ErrTimeout           = errors.New("download: subprocess timeout")
	ErrRateLimited       = errors.New("download: rate limited")
	ErrFileTooLarge      = errors.New("download: file too large")
	ErrUnsupportedURL    = errors.New("download: unsupported url")
	ErrDependencyMissing = errors.New("download: dependency missing")
	ErrSubprocessFailed  = errors.New("download: subprocess failed")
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

// galleryDLFilePrefix is the print-after-move marker v1 uses to locate output.
const galleryDLFilePrefix = "__RHIN_GALLERY_DL_FILE__:"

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
	// MaxFileMB caps the download (--max-filesize). Callers that must read the
	// file into RAM pass the same (tighter) byte cap they enforce there, so
	// yt-dlp rejects an oversized file instead of writing it to disk first.
	// <= 0 falls back to ytdlpMaxFileMB (v1 YTDLP_MAX_MB=150).
	MaxFileMB int
}

// GalleryDLOptions tunes one gallery-dl invocation.
type GalleryDLOptions struct {
	CookiesDir string
	CookieFile string
	ProxyURL   string
	MaxItems   int
	MaxFileMB  int
}

// ytdlpTempRoot is the confined temp dir prefix v1 uses for downloads.
const ytdlpTempPrefix = "rhin-ytdlp-"

// galleryDLTempPrefix is the confined temp dir prefix v1 uses for galleries.
const galleryDLTempPrefix = "rhin-gallery-dl-"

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
	audioFmt := opts.AudioFmt
	if audioFmt == "" {
		audioFmt = "m4a"
	}
	isYouTube := strings.Contains(strings.ToLower(input), "youtube.com") ||
		strings.Contains(strings.ToLower(input), "youtu.be")

	args := []string{
		"--ignore-config",
		"--no-playlist",
		"--no-warnings",
		"--newline",
		"--socket-timeout", "20",
		"--retries", "2",
		"--fragment-retries", "2",
		"--max-filesize", fmt.Sprintf("%dM", maxFileMB),
		"--match-filter", fmt.Sprintf("!is_live & duration <= %d", ytdlpMaxDurationSec),
		"--paths", tempDir,
		"-o", ytdlpOutputTemplate,
		"--print", "after_move:" + ytdlpFilePrefix + "%(filepath)s",
	}

	if cookiePath := resolveCookieFile(input, opts, true); cookiePath != "" {
		args = append(args, "--cookies", cookiePath)
	}
	if opts.ProxyURL != "" {
		args = append(args, "--proxy", opts.ProxyURL)
	}
	if isYouTube {
		args = append(args, "--extractor-args", "youtube:player_client=android,web,web_safari")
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
				"b[ext=mp4][height<=%d]/bv*[ext=mp4][height<=%d]+ba[ext=m4a]/best[height<=%d]/best",
				maxHeight, maxHeight, maxHeight),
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
	args := []string{
		"--ignore-config",
		"--no-part",
		"--no-mtime",
		"--sleep", "0",
		"--sleep-request", "0",
		"--retries", "1",
		"--filesize-max", fmt.Sprintf("%dM", maxFileMB),
		"--range", fmt.Sprintf("1-%d", maxItems),
		"--directory", tempDir,
		"--filename", galleryDLOutputTemplate,
		"--write-metadata",
		"--print", "after:" + galleryDLFilePrefix + "%(path)s",
	}
	if cookiePath := resolveCookieFile(input, opts.toCookieOpts(), false); cookiePath != "" {
		args = append(args, "--cookies", cookiePath)
	}
	if opts.ProxyURL != "" {
		args = append(args, "--proxy", opts.ProxyURL)
	}
	args = append(args, input)
	return args
}

func (o GalleryDLOptions) toCookieOpts() YTDLPOptions {
	return YTDLPOptions{CookiesDir: o.CookiesDir, CookieFile: o.CookieFile}
}

// resolveCookieFile picks the cookie file for one invocation: an explicit
// path wins, otherwise the provider file for the download URL, then the merged
// exports (v1 cookieRegistry#cookieCandidatesFor: provider-specific first,
// generic last — never a blanket first-instagram file for an unrelated host).
// Only file existence is consulted; cookie contents are never read.
//
// respectIPBound mirrors v1's per-resolver opt-out: yt-dlp drops cookies for
// IP-bound hosts, gallery-dl keeps them as a last resort (different transport).
func resolveCookieFile(input string, opts YTDLPOptions, respectIPBound bool) string {
	if opts.CookieFile != "" {
		return opts.CookieFile
	}
	if opts.CookiesDir == "" {
		return ""
	}
	// The runner launches yt-dlp with Dir = tempDir, so a relative --cookies
	// path would resolve under the temp dir instead of the bot root. Anchor it.
	dir, err := filepath.Abs(opts.CookiesDir)
	if err != nil {
		dir = opts.CookiesDir
	}
	for _, name := range cookieCandidatesFor(input, respectIPBound) {
		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

// cookieCandidatesFor lists the cookie file names to try for a URL, ordered
// provider-specific first then the merged exports (v1 PROVIDER_COOKIE_FILES +
// GENERIC_COOKIE_FILES). With respectIPBound set, IP-bound hosts (YouTube,
// Facebook) get NO candidates: replaying a session bound to the exporter's IP
// makes extraction fail on content that downloads fine cookie-less (v1
// IP_BOUND_HOSTS / respectIpBound).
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

// providerCookieFileFor maps a host to its provider cookie file name, or ""
// when the host has none (v1 providerCookieFileFor).
func providerCookieFileFor(input string) string {
	host := hostnameOf(input)
	for _, entry := range []struct {
		file   string
		suffix []string
	}{
		{"tiktok-cookies.txt", []string{"tiktok.com", "douyin.com"}},
		{"instagram-cookies.txt", []string{"instagram.com"}},
		{"reddit-cookies.txt", []string{"reddit.com", "redd.it"}},
		{"x-cookies.txt", []string{"x.com", "twitter.com"}},
		{"pinterest-cookies.txt", []string{"pinterest.com", "pin.it"}},
		{"vimeo-cookies.txt", []string{"vimeo.com"}},
		{"facebook-cookies.txt", []string{"facebook.com", "fb.watch", "fb.com"}},
	} {
		if hostMatches(host, entry.suffix) {
			return entry.file
		}
	}
	return ""
}

// isIPBoundCookieHost reports whether a URL's host is in the IP-bound set
// (v1 IP_BOUND_HOSTS). A bare non-URL input falls back to a substring check,
// matching v1's hostnameOf-empty branch.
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

// Run executes one yt-dlp download. input must already be SSRF-validated by
// the caller (Queue.Submit does this); tempDir is the confined output dir.
func (YTDLPRunner) Run(ctx context.Context, exec ExecRunner, input, tempDir string, opts YTDLPOptions) (string, error) {
	args := BuildYTDLPArgs(input, tempDir, opts)
	out, _, err := exec.Run(ctx, ExecOptions{
		Binary:   YTDLPBinary,
		Args:     args,
		Dir:      tempDir,
		Timeout:  ytdlpTimeoutMs,
		ProxyURL: opts.ProxyURL,
	})
	if err != nil {
		return "", classifyYTDLPError(err)
	}
	p := extractPrintedFile(out, ytdlpFilePrefix, tempDir)
	if p == "" {
		return "", fmt.Errorf("%w: yt-dlp finished but no output file found", ErrSubprocessFailed)
	}
	return p, nil
}

// Run executes one gallery-dl download.
func (GalleryDLRunner) Run(ctx context.Context, exec ExecRunner, input, tempDir string, opts GalleryDLOptions) (string, error) {
	args := BuildGalleryDLArgs(input, tempDir, opts)
	out, _, err := exec.Run(ctx, ExecOptions{
		Binary:   GalleryDLBinary,
		Args:     args,
		Dir:      tempDir,
		Timeout:  galleryDLTimeoutMs,
		ProxyURL: opts.ProxyURL,
	})
	if err != nil {
		return "", classifyGalleryDLError(err)
	}
	p := extractPrintedFile(out, galleryDLFilePrefix, tempDir)
	if p == "" {
		return "", fmt.Errorf("%w: gallery-dl finished but no output file found", ErrSubprocessFailed)
	}
	return p, nil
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

// classifyYTDLPError maps a failed yt-dlp run onto the shared error kinds.
func classifyYTDLPError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %v", ErrTimeout, err)
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "timeout"):
		return fmt.Errorf("%w: %v", ErrTimeout, err)
	case strings.Contains(msg, "max-filesize") || strings.Contains(msg, "file too large") ||
		strings.Contains(msg, "file terlalu besar") || strings.Contains(msg, "larger than max"):
		return fmt.Errorf("%w: %v", ErrFileTooLarge, err)
	case strings.Contains(msg, "unsupported url"):
		return fmt.Errorf("%w: %v", ErrUnsupportedURL, err)
	case strings.Contains(msg, "enoent") || strings.Contains(msg, "executable file not found"):
		return fmt.Errorf("%w: %v", ErrDependencyMissing, err)
	default:
		return fmt.Errorf("%w: %v", ErrSubprocessFailed, err)
	}
}

// classifyGalleryDLError maps a failed gallery-dl run onto the shared kinds.
func classifyGalleryDLError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %v", ErrTimeout, err)
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "timeout"):
		return fmt.Errorf("%w: %v", ErrTimeout, err)
	case strings.Contains(msg, "429 too many requests") || strings.Contains(msg, "rate limit"):
		return fmt.Errorf("%w: %v", ErrRateLimited, err)
	case strings.Contains(msg, "filesize-max") || strings.Contains(msg, "file too large"):
		return fmt.Errorf("%w: %v", ErrFileTooLarge, err)
	case strings.Contains(msg, "unsupported url"):
		return fmt.Errorf("%w: %v", ErrUnsupportedURL, err)
	case strings.Contains(msg, "enoent") || strings.Contains(msg, "executable file not found"):
		return fmt.Errorf("%w: %v", ErrDependencyMissing, err)
	default:
		return fmt.Errorf("%w: %v", ErrSubprocessFailed, err)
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
	if opts.ProxyURL != "" || len(opts.Env) > 0 {
		env := os.Environ()
		if opts.ProxyURL != "" {
			env = append(env, "HTTP_PROXY="+opts.ProxyURL, "HTTPS_PROXY="+opts.ProxyURL,
				"http_proxy="+opts.ProxyURL, "https_proxy="+opts.ProxyURL)
		}
		env = append(env, opts.Env...)
		cmd.Env = env
	}
	err := cmd.Run()
	if err != nil {
		// exec.CommandContext reports the kill as an ExitError; surface the
		// context cause too so error classification sees the real reason.
		if ctxErr := runCtx.Err(); ctxErr != nil {
			err = errors.Join(err, ctxErr)
		}
	}
	return stdout.String(), stderr.String(), err
}
