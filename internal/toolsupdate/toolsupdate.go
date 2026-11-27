// Package toolsupdate keeps the managed yt-dlp and gallery-dl binaries
// current. It ports v1 toolkit/downloaders/{autoUpdater,ytDlpUpdater,
// galleryDlUpdater}.js (first run after a short delay, then a periodic check,
// one update in flight per tool) with three deliberate hardening differences:
// gallery-dl comes from the standalone Codeberg binary instead of PyPI, every
// download must match a published SHA-256, and only a binary inside the
// managed bin directory is ever replaced.
package toolsupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/proctree"
)

// Tool names double as Update arguments and log fields.
const (
	ToolYTDLP     = "yt-dlp"
	ToolGalleryDL = "gallery-dl"
)

// DefaultBinDir is where deploy/provision-deps.sh installs the pinned binaries.
const DefaultBinDir = "/opt/rhinzero-go/.bin"

// DefaultUpdateHours mirrors v1's DEFAULT_UPDATE_INTERVAL_MS (24h).
const DefaultUpdateHours = 24

const (
	maxAssetBytes  int64 = 64 << 20 // hard cap on one downloaded binary
	maxMetaBytes   int64 = 1 << 20  // release JSON / checksum file cap
	updateBudget         = 5 * time.Minute
	versionTimeout       = 10 * time.Second
	maxRedirects         = 5
	// httpTimeout keeps one HTTP request well under the whole-update budget so a
	// stalled host cannot consume it. An injected client keeps its own timeout.
	httpTimeout = 4 * time.Minute
	// maxUpdateHours bounds the interval so a huge *_AUTO_UPDATE_HOURS cannot
	// overflow time.Duration when multiplied by time.Hour.
	maxUpdateHours = 24 * 366
)

// Result describes one Update call.
type Result struct {
	Tool    string
	Path    string // resolved binary path
	From    string
	To      string
	Updated bool
	Skipped bool
	Reason  string // skip or failure reason (snake_case, non-secret)
}

// Status is the per-tool snapshot a later owner command can print.
type Status struct {
	Tool       string
	Path       string
	Managed    bool
	Version    string
	LastCheck  time.Time
	LastResult string
}

// Schedule is one tool's periodic check. A tool absent from the schedules is
// not checked at all (v1 YTDLP_AUTO_UPDATE=false behaviour).
type Schedule struct {
	Tool    string
	Hours   int
	Initial time.Duration
}

// Tool describes one managed downloader binary and where its releases live.
type Tool struct {
	Name       string
	Binary     string // name handed to exec.LookPath (GALLERY_DL_BINARY may override)
	ReleaseURL string // latest-release JSON
	Asset      string // release asset filename to install
	Checksum   string // checksum asset filename
	Arch       string // required runtime.GOARCH, or "" for any
}

// DefaultTools is the production release set: the same asset names
// deploy/provision-deps.sh already trusts.
func DefaultTools() []Tool {
	return []Tool{
		{
			Name:       ToolYTDLP,
			Binary:     ToolYTDLP,
			ReleaseURL: "https://api.github.com/repos/yt-dlp/yt-dlp/releases/latest",
			Asset:      "yt-dlp_linux",
			Checksum:   "SHA2-256SUMS",
			Arch:       "amd64",
		},
		{
			Name:       ToolGalleryDL,
			Binary:     ToolGalleryDL,
			ReleaseURL: "https://codeberg.org/api/v1/repos/mikf/gallery-dl/releases/latest",
			Asset:      "gallery-dl.bin",
			Checksum:   "SHA256SUMS",
			Arch:       "amd64",
		},
	}
}

// defaultAllowHosts are the only hosts third-party release JSON may point at.
// api.github.com serves the release metadata; the download hosts serve the
// assets (GitHub redirects there) and codeberg.org serves both for gallery-dl.
var defaultAllowHosts = []string{
	"api.github.com",
	"github.com",
	"objects.githubusercontent.com",
	"release-assets.githubusercontent.com",
	"codeberg.org",
}

// Failure reasons surfaced in logs and Status.
var (
	ErrVersionProbe     = errors.New("version_probe_failed")
	ErrReleaseFetch     = errors.New("release_fetch_failed")
	ErrDownload         = errors.New("download_failed")
	ErrChecksumMissing  = errors.New("checksum_missing")
	ErrChecksumMismatch = errors.New("checksum_mismatch")
	ErrAssetTooLarge    = errors.New("asset_too_large")
	ErrSmokeTest        = errors.New("smoke_test_failed")
	ErrRotation         = errors.New("rotation_failed")
)

// Options configures New.
type Options struct {
	BinDir    string
	Logger    *slog.Logger
	Tools     []Tool // nil -> DefaultTools()
	Schedules []Schedule
	// GalleryDLBinary mirrors config.Env.GalleryDLBinary so the updater
	// resolves the exact binary the downloaders execute.
	GalleryDLBinary string
	HTTPClient      *http.Client  // base client (tests use httptest's TLS client)
	AllowHosts      []string      // extra allowed hosts (tests use loopback)
	Arch            string        // runtime.GOARCH override (tests)
	AssetCap        int64         // hard download cap (tests)
	Budget          time.Duration // per-update ceiling (default updateBudget)
	Now             func() time.Time
	After           func(time.Duration) <-chan time.Time // delays (tests)
	Rename          func(old, new string) error          // rotation seam (tests)
}

// Updater owns the per-tool guards, status and schedule.
type Updater struct {
	binDir    string
	logger    *slog.Logger
	client    *http.Client
	allow     map[string]bool
	arch      string
	assetCap  int64
	budget    time.Duration
	now       func() time.Time
	after     func(time.Duration) <-chan time.Time
	rename    func(old, new string) error
	tools     map[string]Tool
	schedules []Schedule

	mu       sync.Mutex
	inflight map[string]bool
	status   map[string]Status
	cancel   context.CancelFunc
	done     chan struct{}
	wg       sync.WaitGroup
}

// New builds an Updater; Start begins the schedules.
func New(opts Options) *Updater {
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	binDir := opts.BinDir
	if binDir == "" {
		binDir = DefaultBinDir
	}
	tools := opts.Tools
	if tools == nil {
		tools = DefaultTools()
	}
	allow := make(map[string]bool, len(defaultAllowHosts)+len(opts.AllowHosts))
	for _, h := range defaultAllowHosts {
		allow[h] = true
	}
	for _, h := range opts.AllowHosts {
		allow[strings.ToLower(h)] = true
	}
	arch := opts.Arch
	if arch == "" {
		arch = runtime.GOARCH
	}
	u := &Updater{
		binDir:    binDir,
		logger:    logger,
		allow:     allow,
		arch:      arch,
		assetCap:  opts.AssetCap,
		budget:    opts.Budget,
		now:       opts.Now,
		after:     opts.After,
		rename:    opts.Rename,
		tools:     make(map[string]Tool, len(tools)),
		schedules: opts.Schedules,
		inflight:  make(map[string]bool, len(tools)),
		status:    make(map[string]Status, len(tools)),
	}
	if u.assetCap <= 0 {
		u.assetCap = maxAssetBytes
	}
	if u.budget <= 0 {
		u.budget = updateBudget
	}
	if u.now == nil {
		u.now = time.Now
	}
	if u.after == nil {
		u.after = time.After
	}
	if u.rename == nil {
		u.rename = os.Rename
	}
	for _, t := range tools {
		if t.Name == ToolGalleryDL && opts.GalleryDLBinary != "" {
			t.Binary = opts.GalleryDLBinary
		}
		u.tools[t.Name] = t
		u.status[t.Name] = Status{Tool: t.Name}
	}
	u.client = &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return errors.New("toolsupdate: too many redirects")
		}
		return u.checkURL(req.URL.String())
	}}
	if opts.HTTPClient != nil {
		u.client.Transport = opts.HTTPClient.Transport
		u.client.Timeout = opts.HTTPClient.Timeout
	} else {
		u.client.Timeout = httpTimeout
	}
	return u
}

// Start launches one goroutine per schedule. Idempotent, like the janitor.
func (u *Updater) Start(ctx context.Context) {
	u.mu.Lock()
	if u.cancel != nil || len(u.schedules) == 0 {
		u.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	u.cancel = cancel
	u.done = done
	schedules := append([]Schedule{}, u.schedules...)
	u.mu.Unlock()

	for _, s := range schedules {
		u.wg.Add(1)
		go func(s Schedule) {
			defer u.wg.Done()
			u.loop(runCtx, s)
		}(s)
	}
	go func() {
		u.wg.Wait()
		close(done)
	}()
}

// StopContext cancels the schedule and waits for in-flight updates to exit so
// no .new file or half rotation outlives shutdown.
func (u *Updater) StopContext(ctx context.Context) error {
	u.mu.Lock()
	cancel, done := u.cancel, u.done
	u.mu.Unlock()
	if done == nil {
		return nil
	}
	if cancel != nil {
		cancel()
	}
	select {
	case <-done:
		u.mu.Lock()
		if u.done == done {
			u.cancel, u.done = nil, nil
		}
		u.mu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// loop runs the first check after Initial, then every Hours.
// shortcut: one goroutine per tool instead of the 1-minute janitor sweep,
// because the janitor cannot express an arbitrary first delay or interval.
func (u *Updater) loop(ctx context.Context, s Schedule) {
	initial, interval := scheduleDelays(s)
	if initial > 0 {
		select {
		case <-u.after(initial):
		case <-ctx.Done():
			return
		}
	}
	for {
		_, _ = u.Update(ctx, s.Tool) // Update logs its own outcome
		if ctx.Err() != nil {
			return
		}
		select {
		case <-u.after(interval):
		case <-ctx.Done():
			return
		}
	}
}

// scheduleDelays applies v1's fallbacks: a negative Initial means the per-tool
// default (not immediate; zero still means immediate), a non-positive interval
// means 24h, and a huge interval is clamped so it cannot overflow.
func scheduleDelays(s Schedule) (initial, interval time.Duration) {
	initial = s.Initial
	if initial < 0 {
		initial = defaultInitial(s.Tool)
	}
	hours := s.Hours
	if hours < 1 {
		hours = DefaultUpdateHours
	}
	if hours > maxUpdateHours {
		hours = maxUpdateHours
	}
	return initial, time.Duration(hours) * time.Hour
}

// defaultInitial is v1's first-check delay, used when a Schedule carries a
// negative Initial (zero still means "check immediately").
func defaultInitial(tool string) time.Duration {
	if tool == ToolGalleryDL {
		return 180 * time.Second
	}
	return 120 * time.Second
}

// Update checks one tool. Concurrent calls for the same tool return a skip
// with Reason "in_flight"; the scheduler therefore drops a tick instead of
// stacking work.
func (u *Updater) Update(ctx context.Context, name string) (Result, error) {
	tool, ok := u.tools[name]
	if !ok {
		return Result{Tool: name}, fmt.Errorf("toolsupdate: unknown tool %q", name)
	}
	if !u.claim(name) {
		u.logger.Info("tool_update_skipped", "tool", name, "reason", "in_flight")
		return Result{Tool: name, Skipped: true, Reason: "in_flight"}, nil
	}
	defer u.release(name)

	ctx, cancel := context.WithTimeout(ctx, u.budget)
	defer cancel()
	res, err := u.run(ctx, tool)
	u.finish(tool, res, err)
	if err != nil {
		u.logger.Warn("tool_update_failed", "tool", name, "reason", reasonOf(err))
	}
	return res, err
}

func (u *Updater) run(ctx context.Context, tool Tool) (Result, error) {
	res := Result{Tool: tool.Name}
	if tool.Arch != "" && tool.Arch != u.arch {
		u.logger.Info("tool_update_skipped", "tool", tool.Name, "reason", "unsupported_arch")
		res.Skipped, res.Reason = true, "unsupported_arch"
		return res, nil
	}
	path, err := u.resolve(tool)
	if err != nil {
		return res, fmt.Errorf("%w: %v", ErrVersionProbe, err)
	}
	res.Path = path
	if !u.managed(path) {
		u.logger.Info("tool_update_skipped", "tool", tool.Name, "reason", "not_managed")
		res.Skipped, res.Reason = true, "not_managed"
		return res, nil
	}
	cur, err := u.version(ctx, path)
	if err != nil {
		return res, fmt.Errorf("%w: %v", ErrVersionProbe, err)
	}
	res.From = cur
	rel, err := u.fetchRelease(ctx, tool)
	if err != nil {
		return res, err
	}
	if rel.Version == cur {
		u.logger.Info("tool_update_skipped", "tool", tool.Name, "reason", "up_to_date")
		res.Skipped, res.Reason = true, "up_to_date"
		return res, nil
	}
	if err := u.install(ctx, tool, path, rel); err != nil {
		return res, err
	}
	res.Updated, res.To = true, rel.Version
	u.logger.Info("tool_updated", "tool", tool.Name, "from", cur, "to", rel.Version)
	return res, nil
}

func (u *Updater) claim(name string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.inflight[name] {
		return false
	}
	u.inflight[name] = true
	return true
}

func (u *Updater) release(name string) {
	u.mu.Lock()
	delete(u.inflight, name)
	u.mu.Unlock()
}

// finish records the observable state for Status and never panics on a
// partial Result.
func (u *Updater) finish(tool Tool, res Result, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	s := u.status[tool.Name]
	s.Tool = tool.Name
	if res.Path != "" {
		s.Path = res.Path
		s.Managed = u.managed(res.Path)
	}
	s.LastCheck = u.now()
	switch {
	case err != nil:
		s.LastResult = "failed: " + reasonOf(err)
	case res.Updated:
		s.Version, s.LastResult = res.To, "updated"
	case res.Reason == "up_to_date":
		s.Version, s.LastResult = res.From, "up_to_date"
	default:
		s.LastResult = "skipped: " + res.Reason
	}
	u.status[tool.Name] = s
}

// Status returns a snapshot sorted by tool name.
func (u *Updater) Status() []Status {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([]Status, 0, len(u.tools))
	for _, t := range u.tools {
		s := u.status[t.Name]
		if s.Path == "" {
			if p, err := u.resolve(t); err == nil {
				s.Path = p
				s.Managed = u.managed(p)
			}
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tool < out[j].Tool })
	return out
}

// install downloads, verifies and promotes one release into place. The staged
// release is fully verified and smoke-tested BEFORE the current binary is
// touched, so every failure leaves the old (or the new valid) binary usable.
func (u *Updater) install(ctx context.Context, tool Tool, path string, rel release) error {
	// Stage in the same directory (atomic rename needs one filesystem) under an
	// unpredictable CreateTemp name — never the predictable ".new" name, which
	// an attacker with dir write could swap for a symlink before we open it.
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".new-*")
	if err != nil {
		return fmt.Errorf("%w: %v", ErrDownload, err)
	}
	newPath := f.Name()
	defer func() { _ = f.Close(); _ = os.Remove(newPath) }()

	digest, err := u.download(ctx, rel.AssetURL, f)
	if err != nil {
		return err
	}
	if err := u.verifySum(ctx, tool, rel, digest); err != nil {
		return err
	}
	if err := f.Chmod(0o755); err != nil {
		return fmt.Errorf("%w: chmod: %v", ErrRotation, err)
	}
	// Persist the staged bytes before they can become the current binary.
	if err := f.Sync(); err != nil {
		return fmt.Errorf("%w: sync: %v", ErrRotation, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("%w: close: %v", ErrRotation, err)
	}
	// Smoke-test the staged release BEFORE promotion, so a bad download never
	// reaches the executable path.
	got, err := u.version(ctx, newPath)
	if err != nil || got != rel.Version {
		return fmt.Errorf("%w: staged printed %q, want %q", ErrSmokeTest, got, rel.Version)
	}
	return u.promote(path, newPath)
}

// promote swaps the staged release in while keeping a usable binary at path at
// every instant: the current file is never removed first, the staged file is
// renamed over it atomically on Linux, and any failure either leaves the old
// binary in place or restores it from the backup.
func (u *Updater) promote(path, newPath string) error {
	bak := path + ".bak"
	_ = os.Remove(bak) // stale leftover from a crash; current is untouched
	if err := backupFile(path, bak); err != nil {
		return fmt.Errorf("%w: backup: %v", ErrRotation, err)
	}
	if err := u.replace(newPath, path); err != nil {
		// On Linux the rename failed without touching current; on Windows the
		// developer-only fallback already dropped it, so restore from backup.
		var restoreErr error
		if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
			restoreErr = u.rename(bak, path)
		} else {
			_ = os.Remove(bak)
		}
		return fmt.Errorf("%w: replace: %v", ErrRotation, errors.Join(err, restoreErr))
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("%w: dir sync: %v", ErrRotation, err)
	}
	_ = os.Remove(bak)
	return nil
}

// replace renames newPath over path. On Linux os.Rename overwrites atomically,
// so path always names a valid binary; Windows cannot overwrite, so this falls
// back to remove-then-rename (developer-only: production is Linux/amd64).
func (u *Updater) replace(newPath, path string) error {
	if runtime.GOOS == "windows" {
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return u.rename(newPath, path)
}

// backupFile keeps the current binary's content restorable without removing it:
// a same-directory hardlink where possible, else a bounded copy.
func backupFile(path, bak string) error {
	if err := os.Link(path, bak); err == nil {
		return nil
	} else if copyErr := copyFileBounded(path, bak, maxAssetBytes); copyErr != nil {
		_ = os.Remove(bak)
		return errors.Join(err, copyErr)
	}
	return nil
}

// copyFileBounded copies src to a fresh dst, preserving the source permission
// bits (so the fallback backup stays executable), fsyncing the bytes, and
// failing closed if the source exceeds the cap.
func copyFileBounded(src, dst string, limit int64) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("backup source is not a regular file")
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(out, io.LimitReader(in, limit+1))
	if copyErr == nil && n > limit {
		copyErr = errors.New("backup copy exceeds cap")
	}
	if copyErr == nil {
		// O_CREATE is subject to umask; force the original permission bits so
		// the backup keeps its execute bit even if the umask tightened it.
		copyErr = out.Chmod(info.Mode().Perm())
	}
	if copyErr == nil {
		// Durable backup: a crash after this must still leave a usable copy.
		copyErr = out.Sync()
	}
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(dst)
		return copyErr
	}
	return closeErr
}

// syncDir persists directory entries; production is Linux, where the atomic
// promotion and the backup removal both need it.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// resolve mirrors the downloaders' exec.LookPath resolution and returns the
// real path, so the managed-directory check sees symlinks resolved.
func (u *Updater) resolve(tool Tool) (string, error) {
	p, err := exec.LookPath(tool.Binary)
	if err != nil {
		return "", fmt.Errorf("binary %q not found: %w", tool.Binary, err)
	}
	if !filepath.IsAbs(p) {
		if abs, absErr := filepath.Abs(p); absErr == nil {
			p = abs
		}
	}
	if real, realErr := filepath.EvalSymlinks(p); realErr == nil {
		p = real
	}
	return p, nil
}

func (u *Updater) managed(path string) bool {
	dir := u.binDir
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	} else if abs, absErr := filepath.Abs(dir); absErr == nil {
		dir = abs
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// version runs "<bin> --version" under a 10s tree-killed deadline.
func (u *Updater) version(ctx context.Context, path string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, path, "--version")
	proctree.Configure(cmd, proctree.DefaultGrace)
	var out cappedBuffer
	cmd.Stdout = &out
	err := cmd.Run()
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(strings.TrimSpace(out.String()), "\n")
	return strings.TrimSpace(line), nil
}

// cappedBuffer keeps at most 4 KiB of a chatty child's output.
type cappedBuffer struct {
	buf bytes.Buffer
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := 4096 - c.buf.Len(); room > 0 {
		if len(p) > room {
			c.buf.Write(p[:room])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string { return c.buf.String() }

// release is the parsed latest-release metadata (GitHub and Gitea share these
// JSON field names).
type release struct {
	Version     string
	AssetURL    string
	ChecksumURL string
}

type releaseJSON struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

func (u *Updater) fetchRelease(ctx context.Context, tool Tool) (release, error) {
	body, err := u.get(ctx, tool.ReleaseURL, maxMetaBytes)
	if err != nil {
		return release{}, fmt.Errorf("%w: %v", ErrReleaseFetch, err)
	}
	var meta releaseJSON
	if err := json.Unmarshal(body, &meta); err != nil {
		return release{}, fmt.Errorf("%w: %v", ErrReleaseFetch, err)
	}
	rel := release{Version: strings.TrimPrefix(strings.TrimSpace(meta.TagName), "v")}
	if rel.Version == "" {
		return release{}, fmt.Errorf("%w: no tag_name", ErrReleaseFetch)
	}
	for _, a := range meta.Assets {
		switch a.Name {
		case tool.Asset:
			rel.AssetURL = a.URL
		case tool.Checksum:
			rel.ChecksumURL = a.URL
		}
	}
	if rel.AssetURL == "" {
		return release{}, fmt.Errorf("%w: asset %q missing", ErrReleaseFetch, tool.Asset)
	}
	if rel.ChecksumURL == "" {
		return release{}, fmt.Errorf("%w: asset %q missing", ErrReleaseFetch, tool.Checksum)
	}
	// Reject a hostile asset URL here so the failure is release metadata, not a
	// download transport error.
	for _, raw := range []string{rel.AssetURL, rel.ChecksumURL} {
		if err := u.checkURL(raw); err != nil {
			return release{}, fmt.Errorf("%w: %v", ErrReleaseFetch, err)
		}
	}
	return rel, nil
}

// get fetches a small metadata body with the same url/host guard as the asset.
func (u *Updater) get(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	if err := u.checkURL(rawURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	if err := u.checkURL(resp.Request.URL.String()); err != nil {
		return nil, err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errors.New("metadata too large")
	}
	return body, nil
}

// download streams one asset into w, enforcing the size cap and returning the
// SHA-256 of exactly the bytes written. The caller owns w (an O_EXCL temp), so
// a predictable name is never opened here.
func (u *Updater) download(ctx context.Context, rawURL string, w io.Writer) (string, error) {
	if err := u.checkURL(rawURL); err != nil {
		return "", fmt.Errorf("%w: %v", ErrDownload, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrDownload, err)
	}
	resp, err := u.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrDownload, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: status %d", ErrDownload, resp.StatusCode)
	}
	if err := u.checkURL(resp.Request.URL.String()); err != nil {
		return "", fmt.Errorf("%w: %v", ErrDownload, err)
	}
	if resp.ContentLength > u.assetCap {
		return "", ErrAssetTooLarge
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(w, h), io.LimitReader(resp.Body, u.assetCap+1))
	if copyErr != nil {
		return "", fmt.Errorf("%w: %v", ErrDownload, copyErr)
	}
	if n > u.assetCap {
		return "", ErrAssetTooLarge
	}
	if n == 0 {
		return "", fmt.Errorf("%w: empty asset", ErrDownload)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// verifySum fails closed: no published entry or a mismatch aborts the update.
func (u *Updater) verifySum(ctx context.Context, tool Tool, rel release, digest string) error {
	body, err := u.get(ctx, rel.ChecksumURL, maxMetaBytes)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrChecksumMissing, err)
	}
	want, ok := checksumFor(string(body), tool.Asset)
	if !ok {
		return fmt.Errorf("%w: no entry for %s", ErrChecksumMissing, tool.Asset)
	}
	if !strings.EqualFold(want, digest) {
		return ErrChecksumMismatch
	}
	return nil
}

// checksumFor finds the single "<sha256>  <name>" (GNU sha256sum) entry for
// name. A matching line whose hash is not exactly 64 hex chars, or two matching
// lines with different hashes, fail closed as malformed/ambiguous.
func checksumFor(body, name string) (string, bool) {
	var found string
	for _, line := range strings.Split(body, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		if strings.TrimPrefix(fields[1], "*") != name {
			continue
		}
		if !isSHA256Hex(fields[0]) {
			return "", false
		}
		if found != "" && !strings.EqualFold(found, fields[0]) {
			return "", false
		}
		found = fields[0]
	}
	return found, found != ""
}

// isSHA256Hex reports whether s is exactly 64 hexadecimal characters.
func isSHA256Hex(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (u *Updater) checkURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if parsed.Scheme != "https" {
		return fmt.Errorf("scheme %q not allowed", parsed.Scheme)
	}
	if !u.allow[strings.ToLower(parsed.Hostname())] {
		return fmt.Errorf("host %q not allowed", parsed.Hostname())
	}
	return nil
}

func reasonOf(err error) string {
	for _, known := range []error{
		ErrVersionProbe, ErrReleaseFetch, ErrDownload, ErrChecksumMissing,
		ErrChecksumMismatch, ErrAssetTooLarge, ErrSmokeTest, ErrRotation,
	} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "update_failed"
}
