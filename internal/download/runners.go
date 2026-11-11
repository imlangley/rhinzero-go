package download

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
		"--max-filesize", fmt.Sprintf("%dM", ytdlpMaxFileMB),
		"--match-filter", fmt.Sprintf("!is_live & duration <= %d", ytdlpMaxDurationSec),
		"--paths", tempDir,
		"-o", ytdlpOutputTemplate,
		"--print", "after_move:" + ytdlpFilePrefix + "%(filepath)s",
	}

	if cookiePath := resolveCookieFile(opts); cookiePath != "" {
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
	if cookiePath := resolveCookieFile(opts.toCookieOpts()); cookiePath != "" {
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
// path wins, otherwise the first existing file in the provider's .cookies dir.
func resolveCookieFile(opts YTDLPOptions) string {
	if opts.CookieFile != "" {
		return opts.CookieFile
	}
	if opts.CookiesDir == "" {
		return ""
	}
	// Provider-specific first (v1 cookieRegistry), then the merged exports.
	candidates := []string{
		"instagram-cookies.txt", "reddit-cookies.txt", "x-cookies.txt",
		"cookies-active.txt", "cookies.txt",
	}
	for _, name := range candidates {
		p := filepath.Join(opts.CookiesDir, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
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

// VerifyBinary verifies an executable exists and, when expectedSHA256 is
// non-empty, that its SHA-256 matches the pin (v1 M5.3 provisioning checksum;
// catches a corrupt or tampered binary before it is ever executed).
func VerifyBinary(ctx context.Context, path, expectedSHA256 string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrDependencyMissing, path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("%w: %s is a directory", ErrDependencyMissing, path)
	}
	if expectedSHA256 == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%w: open %s: %v", ErrDependencyMissing, path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("download: hash %s: %w", path, err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, expectedSHA256) {
		return fmt.Errorf("download: %s sha256 mismatch: got %s want %s", path, got, expectedSHA256)
	}
	return nil
}

// SystemExec is the production ExecRunner: a plain os/exec subprocess with
// timeout, optional proxy env, and bounded output.
type SystemExec struct{}

// Run executes opts via os/exec.
func (SystemExec) Run(ctx context.Context, opts ExecOptions) (string, string, error) {
	if opts.Binary == "" {
		return "", "", errors.New("download: binary is required")
	}
	cmd := exec.CommandContext(ctx, opts.Binary, opts.Args...)
	if opts.Dir != "" {
		cmd.Dir = opts.Dir
	}
	cap := int64(opts.OutputCap)
	if cap <= 0 {
		cap = 128 * 1024
	}
	var stdout, stderr bytes.Buffer
	stdout.Grow(int(cap))
	stderr.Grow(int(cap))
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if opts.ProxyURL != "" {
		env := os.Environ()
		env = append(env, "HTTP_PROXY="+opts.ProxyURL, "HTTPS_PROXY="+opts.ProxyURL,
			"http_proxy="+opts.ProxyURL, "https_proxy="+opts.ProxyURL)
		cmd.Env = env
	}
	if err := cmd.Run(); err != nil {
		return stdout.String(), stderr.String(), err
	}
	return stdout.String(), stderr.String(), nil
}
