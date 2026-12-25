// downloader_engine.go — one bounded resolver chain: at most two local CLI
// attempts and at most one RhinAPI resolve, then a single send of the winner.
// It replaces the retry storm (3 attempts × 2 transports × 2 resolvers + API)
// with one recovery choice driven by the first typed failure.
package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/download"
)

const (
	downloadModeTTL = 10 * time.Minute
	downloadModeCap = 64
)

// downloadCookieDir is the provider jar directory. A variable only so hermetic
// tests can point it at a temp dir; production keeps the v1 .cookies location.
var downloadCookieDir = downloadCookiesDir

// downloadMode is one (resolver, transport, auth) candidate.
type downloadMode struct {
	resolver download.Resolver
	proxy    bool
	jar      string // "" means anonymous (DisableCookies)
}

func (m downloadMode) cookies() bool { return m.jar != "" }

func sameDownloadAuth(a, b downloadMode) bool {
	return a.resolver == b.resolver && a.proxy == b.proxy && a.cookies() == b.cookies()
}

// downloadModeEntry is the RAM-only memory of one successful recovery mode.
type downloadModeEntry struct {
	proxy   bool
	cookies bool
	expires time.Time
}

// downloadModeCache remembers a winning proxy/cookie recovery per platform,
// URL class, resolver, output shape and available auth/proxy. It never stores
// a URL, chat, account, cookie value or raw error.
type downloadModeCache struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]downloadModeEntry
}

func newDownloadModeCache() *downloadModeCache {
	return &downloadModeCache{now: time.Now, entries: make(map[string]downloadModeEntry)}
}

func (c *downloadModeCache) get(key string) (downloadModeEntry, bool) {
	if c == nil {
		return downloadModeEntry{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return downloadModeEntry{}, false
	}
	if !c.now().Before(entry.expires) {
		delete(c.entries, key)
		return downloadModeEntry{}, false
	}
	return entry, true
}

func (c *downloadModeCache) put(key string, entry downloadModeEntry) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	for k, v := range c.entries {
		if !now.Before(v.expires) {
			delete(c.entries, k)
		}
	}
	if len(c.entries) >= downloadModeCap {
		for k := range c.entries {
			delete(c.entries, k)
			break
		}
	}
	entry.expires = now.Add(downloadModeTTL)
	c.entries[key] = entry
}

func (c *downloadModeCache) invalidate(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.entries, key)
	c.mu.Unlock()
}

func (d *Deps) downloadModeCache() *downloadModeCache {
	if d == nil {
		return nil
	}
	d.downloadModesOnce.Do(func() { d.downloadModes = newDownloadModeCache() })
	return d.downloadModes
}

// downloadResolution is a finished result that has not been sent yet. Producing
// it never touches WhatsApp; the caller cancels the chain context and sends once.
type downloadResolution struct {
	plan          downloadPlan
	ytPath        string
	galleryPaths  []string
	galleryRunErr error
	meta          download.MediaMetadata
	apiResult     *download.APIResult
	platform      download.Platform
	resolver      download.Resolver
}

// downloadEngine plans the bounded chain for one validated URL.
type downloadEngine struct {
	deps          *Deps
	raw           string
	msgID         string
	platform      download.Platform
	route         download.ResolverPlan
	plan          downloadPlan
	proxyURL      string
	galleryBinary string
	exec          download.ExecRunner
	jobDir        string
	ytExplicit    string
	galExplicit   string
	ytScoped      string
	galScoped     string

	pendingCacheKey string
	pendingCache    downloadModeEntry
	pendingCacheSet bool
}

func (d *Deps) newDownloadEngine(jobDir, raw, msgID string, route download.ResolverPlan, plan downloadPlan, platform download.Platform) *downloadEngine {
	e := &downloadEngine{
		deps: d, raw: raw, msgID: msgID, platform: platform,
		route: route, plan: plan, jobDir: jobDir, exec: d.downloadRunner(),
	}
	if d.Env != nil {
		e.ytExplicit = d.Env.YTDLPCookies
		e.galExplicit = d.Env.GalleryDLCookies
		e.proxyURL = d.Env.DownloaderProxy
		e.galleryBinary = d.Env.GalleryDLBinary
	}
	// Resolve both auth candidates once, with respectIPBound=false: the
	// command decides per attempt, never the runner's default host policy.
	e.ytScoped = download.ResolveCookieFile(raw, download.YTDLPOptions{
		CookiesDir: downloadCookieDir, CookieFile: e.ytExplicit,
	}, false)
	e.galScoped = download.ResolveCookieFile(raw, download.YTDLPOptions{
		CookiesDir: downloadCookieDir, CookieFile: e.galExplicit,
	}, false)
	return e
}

func (e *downloadEngine) explicitJar(resolver download.Resolver) string {
	if resolver == download.ResolverGalleryDL {
		return e.galExplicit
	}
	return e.ytExplicit
}

func (e *downloadEngine) scopedJar(resolver download.Resolver) string {
	if resolver == download.ResolverGalleryDL {
		return e.galScoped
	}
	return e.ytScoped
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// initialJar is the least-privilege starting auth: an existing explicit jar
// always wins, then provider-scoped defaults, except YouTube/Facebook which
// start anonymous (this deployment's local policy, not a universal rule).
func (e *downloadEngine) initialJar(resolver download.Resolver) string {
	scoped := e.scopedJar(resolver)
	if explicit := e.explicitJar(resolver); explicit != "" && fileExists(explicit) {
		return scoped
	}
	if e.platform == download.PlatformYouTube || e.platform == download.PlatformFacebook {
		return ""
	}
	return scoped
}

// toggleJar returns the distinct auth candidate for a challenge recovery.
func (e *downloadEngine) toggleJar(m downloadMode) (string, bool) {
	if m.jar != "" {
		return "", true
	}
	if scoped := e.scopedJar(m.resolver); scoped != "" {
		return scoped, true
	}
	return "", false
}

// planForResolver keeps the intentional cross-resolver shapes: gallery always
// delivers stills, and a gallery-primary URL that falls back to yt-dlp becomes
// a video. The upgrade never widens the per-file staging cap: a job that was
// admitted as bulk keeps the bulk cap (the smaller of the two), so a fallback
// cannot smuggle a document-sized staging into a slot the job never claimed.
func (e *downloadEngine) planForResolver(resolver download.Resolver) downloadPlan {
	if resolver == download.ResolverGalleryDL {
		return planImage
	}
	if e.plan.kind == dlImage {
		plan := planVideo
		if e.plan.maxBytes < plan.maxBytes {
			plan.maxBytes = e.plan.maxBytes
		}
		return plan
	}
	return e.plan
}

// urlClass is the coarse cache/log class: media mode + photo-like preference.
// It deliberately excludes the URL, path values, chat and account.
func (e *downloadEngine) urlClass() string {
	return string(e.route.Mode) + "/" + fmt.Sprintf("%t", e.route.PreferGallery)
}

func shapeName(kind dlKind) string {
	switch kind {
	case dlAudio:
		return "audio"
	case dlAudioDoc:
		return "audio_doc"
	case dlAudioVN:
		return "audio_vn"
	case dlImage:
		return "image"
	default:
		return "video"
	}
}

func (e *downloadEngine) cacheKey(resolver download.Resolver) string {
	explicit, scoped, proxy := "0", "0", "0"
	if e.explicitJar(resolver) != "" {
		explicit = "1"
	}
	if e.scopedJar(resolver) != "" {
		scoped = "1"
	}
	if e.proxyURL != "" {
		proxy = "1"
	}
	return strings.Join([]string{
		string(e.platform), string(e.route.Mode), fmt.Sprintf("%t", e.route.PreferGallery),
		string(resolver), shapeName(e.planForResolver(resolver).kind),
		explicit, scoped, proxy,
	}, "|")
}

// initialMode prefers a recently proven recovery for this exact class, else
// starts direct with the least-privilege auth.
func (e *downloadEngine) initialMode(resolver download.Resolver) (downloadMode, bool) {
	def := downloadMode{resolver: resolver, jar: e.initialJar(resolver)}
	entry, ok := e.deps.downloadModeCache().get(e.cacheKey(resolver))
	if !ok {
		return def, false
	}
	if entry.proxy && e.proxyURL == "" {
		return def, false
	}
	jar := ""
	if entry.cookies {
		jar = e.scopedJar(resolver)
		if jar == "" {
			return def, false
		}
	} else if e.explicitJar(resolver) != "" {
		// Never start cookie-off over an explicit operator jar.
		return def, false
	}
	mode := downloadMode{resolver: resolver, proxy: entry.proxy, jar: jar}
	if sameDownloadAuth(mode, def) {
		return def, false
	}
	return mode, true
}

// runLocal performs exactly one CLI invocation in a fresh private subdir.
func (e *downloadEngine) runLocal(ctx context.Context, mode downloadMode) (downloadResolution, error) {
	dir, err := os.MkdirTemp(e.jobDir, "try-")
	if err != nil {
		return downloadResolution{}, err
	}
	plan := e.planForResolver(mode.resolver)
	switch mode.resolver {
	case download.ResolverYTDLP:
		opts := download.YTDLPOptions{
			Kind: ytdlpKind(plan), AudioFmt: plan.audioFmt,
			CookieFile: mode.jar, MaxFileBytes: plan.maxBytes,
			NoRetry: true, DisableProxy: !mode.proxy, DisableCookies: mode.jar == "",
		}
		if mode.proxy {
			opts.ProxyURL = e.proxyURL
		}
		path, runErr := (download.YTDLPRunner{}).Run(ctx, e.exec, e.raw, dir, opts)
		if runErr != nil {
			return downloadResolution{}, runErr
		}
		return downloadResolution{
			plan: plan, ytPath: path, platform: e.platform, resolver: mode.resolver,
		}, nil
	case download.ResolverGalleryDL:
		opts := download.GalleryDLOptions{
			Binary: e.galleryBinary, CookieFile: mode.jar,
			MaxFileBytes: plan.maxBytes, NoRetry: true,
			DisableProxy: !mode.proxy, DisableCookies: mode.jar == "",
		}
		if mode.proxy {
			opts.ProxyURL = e.proxyURL
		}
		paths, meta, runErr := e.deps.downloadGallery(ctx, e.exec, e.raw, dir, opts)
		if len(paths) == 0 {
			if runErr == nil {
				runErr = fmt.Errorf("download: no gallery media found")
			}
			return downloadResolution{}, runErr
		}
		return downloadResolution{
			plan: plan, galleryPaths: paths, galleryRunErr: runErr, meta: meta,
			platform: e.platform, resolver: mode.resolver,
		}, nil
	default:
		return downloadResolution{}, fmt.Errorf("%w: %s", download.ErrNoResolver, mode.resolver)
	}
}

// engineFatal covers causes that no second local attempt or API can fix.
// ErrTimeout is deliberately not fatal: it skips local recovery but may still
// use the API while the chain budget lasts.
func engineFatal(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	if errors.Is(err, download.ErrTimeout) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	for _, permanent := range []error{
		download.ErrURLRejected, download.ErrNoResolver, download.ErrUnavailable,
		download.ErrFileTooLarge, download.ErrRateLimited, download.ErrDependencyMissing,
		download.ErrOutputTruncated, errAlbumPartial, errMediaPartial,
	} {
		if errors.Is(err, permanent) {
			return true
		}
	}
	return false
}

// recoveryMode makes ONE change based on the first failure: no duplicated
// (resolver, proxy, cookies) candidate, no sleep, no retry storm.
func (e *downloadEngine) recoveryMode(err error, initial downloadMode) (downloadMode, bool) {
	if errors.Is(err, download.ErrTimeout) {
		return downloadMode{}, false
	}
	if !resolverAlternativeAllowed(err) {
		return downloadMode{}, false
	}
	if errors.Is(err, download.ErrUnsupportedURL) || errors.Is(err, download.ErrNoMedia) {
		return e.alternateResolver(initial)
	}
	if errors.Is(err, download.ErrAccessChallenge) {
		// YouTube bot-challenge (2026-12-20 evidence): the proxied repeat of the
		// same resolver answers the same "not a bot" challenge and only burns
		// the chain budget. Keep the one distinct-auth retry (cookies toggle),
		// then go straight to the alternate resolver or the API fallback.
		if e.platform == download.PlatformYouTube && !initial.proxy {
			if jar, ok := e.toggleJar(initial); ok {
				return e.sameResolver(initial, false, jar)
			}
			return e.alternateResolver(initial)
		}
		if initial.proxy {
			return e.sameResolver(initial, false, initial.jar)
		}
		if jar, ok := e.toggleJar(initial); ok {
			return e.sameResolver(initial, false, jar)
		}
		if e.proxyURL != "" {
			return e.sameResolver(initial, true, initial.jar)
		}
		return e.alternateResolver(initial)
	}
	// Generic subprocess/network failure: flip the transport once, else the
	// other configured local resolver.
	if initial.proxy {
		return e.sameResolver(initial, false, initial.jar)
	}
	if e.proxyURL != "" {
		return e.sameResolver(initial, true, initial.jar)
	}
	return e.alternateResolver(initial)
}

func (e *downloadEngine) sameResolver(initial downloadMode, proxy bool, jar string) (downloadMode, bool) {
	mode := downloadMode{resolver: initial.resolver, proxy: proxy, jar: jar}
	if sameDownloadAuth(mode, initial) {
		return downloadMode{}, false
	}
	return mode, true
}

func (e *downloadEngine) alternateResolver(initial downloadMode) (downloadMode, bool) {
	alt := e.route.Fallback
	if alt == download.ResolverNone || alt == download.ResolverCustom || alt == initial.resolver {
		return downloadMode{}, false
	}
	mode := downloadMode{resolver: alt, jar: e.initialJar(alt)}
	if sameDownloadAuth(mode, initial) {
		return downloadMode{}, false
	}
	return mode, true
}

func (e *downloadEngine) canCache(mode downloadMode, res downloadResolution) bool {
	if mode.resolver != e.route.Primary || res.galleryRunErr != nil {
		return false
	}
	if sameDownloadAuth(mode, downloadMode{resolver: e.route.Primary, jar: e.initialJar(e.route.Primary)}) {
		return false // no recovery happened; nothing to remember
	}
	if mode.jar == "" && e.explicitJar(mode.resolver) != "" {
		return false
	}
	return !mode.proxy || e.proxyURL != ""
}

// commitPendingCache records the winning recovery only after the send really
// succeeded. A failed send must not teach the next request a mode.
func (e *downloadEngine) commitPendingCache() {
	if e.pendingCacheSet {
		e.deps.downloadModeCache().put(e.pendingCacheKey, e.pendingCache)
		e.pendingCacheSet = false
	}
}

func (e *downloadEngine) dropPendingCache() { e.pendingCacheSet = false }

// resolveAPI uses the shared RhinAPI client injected into Deps; nil stays
// unconfigured (APIClient returns ErrAPINoEndpoint + rhinapi.ErrNotConfigured)
// with no xterm/Termai fallback and no extra client construction per call.
func (e *downloadEngine) resolveAPI(ctx context.Context, dir string) (downloadResolution, error) {
	api := newDownloadAPI(e.deps.RhinAPI)
	// Single-media plans materialize one best item for the requested shape so
	// API format variants never become a WhatsApp album; gallery plans and
	// API-only mixed-post platforms (Threads) keep all items.
	single := e.plan.kind != dlImage &&
		(e.route.Primary != download.ResolverAPI || e.route.Mode != download.ModeMixed)
	result, err := api.Resolve(ctx, e.raw, e.platform, apiRequestedMode(e.plan), single, dir)
	if err != nil {
		return downloadResolution{}, fmt.Errorf("download: API: %w", err)
	}
	return downloadResolution{plan: e.plan, apiResult: &result, platform: e.platform}, nil
}

// apiEligible keeps the permanent/unsupported veto but lets a subprocess
// timeout use the API. A timeout wraps context.DeadlineExceeded internally, so
// the generic retry predicate alone would wrongly veto it.
func apiEligible(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, download.ErrTimeout) {
		for _, veto := range []error{
			context.Canceled, download.ErrURLRejected, download.ErrNoResolver,
			download.ErrUnsupportedURL, download.ErrUnavailable, download.ErrFileTooLarge,
			download.ErrRateLimited, download.ErrDependencyMissing,
			download.ErrOutputTruncated, errAlbumPartial, errMediaPartial,
		} {
			if errors.Is(err, veto) {
				return false
			}
		}
		return true
	}
	return resolverFallbackAllowed(err)
}

// resolve runs the bounded chain and returns an unsent result.
func (e *downloadEngine) resolve(ctx context.Context) (downloadResolution, error) {
	start := time.Now()
	res, err := e.resolveFirst(ctx)
	if e.deps != nil && e.deps.OnDownload != nil && !errors.Is(err, context.Canceled) {
		e.deps.OnDownload(string(e.platform), err == nil, time.Since(start))
	}
	return res, err
}

func (e *downloadEngine) resolveFirst(ctx context.Context) (downloadResolution, error) {
	// API-only platforms (Threads) have no permitted local CLI. The single
	// RhinAPI resolve is the sole backend and runs before any send; a failed
	// resolve never replays as a local attempt or a second API call.
	if e.route.Primary == download.ResolverAPI {
		apiDir, err := os.MkdirTemp(e.jobDir, "api-")
		if err != nil {
			return downloadResolution{}, err
		}
		start := time.Now()
		res, apiErr := e.resolveAPI(ctx, apiDir)
		e.logAttempt(ctx, "api", false, false, 1, res, apiErr, start)
		return res, apiErr
	}
	attempt := 0
	initial, cached := e.initialMode(e.route.Primary)
	key := e.cacheKey(e.route.Primary)

	start := time.Now()
	attempt++
	res, err := e.runLocal(ctx, initial)
	e.logAttempt(ctx, string(initial.resolver), initial.proxy, initial.cookies(), attempt, res, err, start)
	if err == nil {
		return res, nil
	}
	if cached {
		e.deps.downloadModeCache().invalidate(key)
	}
	if ctx.Err() != nil {
		return downloadResolution{}, errors.Join(err, ctx.Err())
	}
	if engineFatal(err) {
		return downloadResolution{}, err
	}

	causes := []error{fmt.Errorf("download: %s: %w", initial.resolver, err)}
	if recovery, ok := e.recoveryMode(err, initial); ok {
		start = time.Now()
		attempt++
		res, err = e.runLocal(ctx, recovery)
		e.logAttempt(ctx, string(recovery.resolver), recovery.proxy, recovery.cookies(), attempt, res, err, start)
		if err == nil {
			if e.canCache(recovery, res) {
				e.pendingCacheKey = key
				e.pendingCache = downloadModeEntry{proxy: recovery.proxy, cookies: recovery.cookies()}
				e.pendingCacheSet = true
			}
			return res, nil
		}
		causes = append(causes, fmt.Errorf("download: %s: %w", recovery.resolver, err))
		if ctx.Err() != nil {
			return downloadResolution{}, errors.Join(errors.Join(causes...), ctx.Err())
		}
	}
	lastErr := errors.Join(causes...)

	if !download.APIPlatformSupported(e.platform) || !apiEligible(lastErr) {
		return downloadResolution{}, lastErr
	}
	apiDir, err := os.MkdirTemp(e.jobDir, "api-")
	if err != nil {
		return downloadResolution{}, errors.Join(lastErr, err)
	}
	start = time.Now()
	attempt++
	res, apiErr := e.resolveAPI(ctx, apiDir)
	e.logAttempt(ctx, "api", false, false, attempt, res, apiErr, start)
	if apiErr != nil {
		return downloadResolution{}, errors.Join(lastErr, apiErr)
	}
	return res, nil
}

func (e *downloadEngine) logAttempt(ctx context.Context, resolver string, proxy, cookies bool, attempt int, res downloadResolution, err error, start time.Time) {
	if e.deps == nil || e.deps.Logger == nil {
		return
	}
	cause := coarseCause(err)
	diagErr := err
	if err == nil && res.galleryRunErr != nil {
		cause = "partial"
		diagErr = res.galleryRunErr
	}
	shape := e.plan.kind
	if r := download.Resolver(resolver); r == download.ResolverYTDLP || r == download.ResolverGalleryDL {
		shape = e.planForResolver(r).kind
	}
	items := 0
	if res.ytPath != "" {
		items = 1
	}
	if len(res.galleryPaths) > 0 {
		items = len(res.galleryPaths)
	}
	if res.apiResult != nil {
		items = len(res.apiResult.Items)
	}
	attrs := []any{
		"msg_id", e.msgID,
		"platform", string(e.platform),
		"class", e.urlClass(),
		"resolver", resolver,
		"shape", shapeName(shape),
		"proxy", proxy,
		"cookies", cookies,
		"attempt", attempt,
		"cause", cause,
		"ms", time.Since(start).Milliseconds(),
		"items", items,
	}
	// Both values are sanitized at the download boundary: this log stays safe
	// even under a raw handler with no redaction ReplaceAttr.
	if code, ok := download.SubprocessExitCode(diagErr); ok {
		attrs = append(attrs, "exit", code)
	}
	if summary := download.SubprocessSummary(diagErr); summary != "" {
		attrs = append(attrs, "stderr", summary)
	}
	e.deps.Logger.InfoContext(ctx, "download_attempt", attrs...)
}

func coarseCause(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, download.ErrTimeout):
		return "timeout"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, download.ErrRateLimited):
		return "rate_limited"
	case errors.Is(err, download.ErrFileTooLarge):
		return "too_large"
	case errors.Is(err, download.ErrUnavailable):
		return "unavailable"
	case errors.Is(err, download.ErrUnsupportedURL):
		return "unsupported"
	case errors.Is(err, download.ErrNoMedia):
		return "no_media"
	case errors.Is(err, download.ErrAccessChallenge):
		return "challenge"
	case errors.Is(err, download.ErrDependencyMissing):
		return "dependency"
	case errors.Is(err, download.ErrOutputTruncated):
		return "truncated"
	case errors.Is(err, errAlbumPartial), errors.Is(err, errMediaPartial):
		return "partial"
	case errors.Is(err, download.ErrURLRejected):
		return "url_rejected"
	case errors.Is(err, download.ErrAPINoEndpoint):
		return "api_no_endpoint"
	case errors.Is(err, download.ErrAPIBadResponse):
		return "api_bad_response"
	case errors.Is(err, download.ErrAPINoMedia):
		return "api_no_media"
	case errors.Is(err, download.ErrAPIMediaRejected):
		return "api_media_rejected"
	case errors.Is(err, download.ErrAPITransient):
		return "api_transient"
	default:
		return "subprocess"
	}
}

func (d *Deps) downloadGallery(ctx context.Context, runner download.ExecRunner, url, dir string, opts download.GalleryDLOptions) ([]string, download.MediaMetadata, error) {
	paths, runErr := (download.GalleryDLRunner{}).RunAll(ctx, runner, url, dir, opts)
	if len(paths) == 0 {
		return nil, download.MediaMetadata{}, runErr
	}
	meta, _ := download.ReadGalleryMetadata(dir)
	return paths, meta, runErr
}

func resolutionResolver(res downloadResolution) string {
	if res.apiResult != nil {
		return "api"
	}
	return string(res.resolver)
}

func resolutionItems(res downloadResolution) int {
	if res.apiResult != nil {
		return len(res.apiResult.Items)
	}
	if len(res.galleryPaths) > 0 {
		return len(res.galleryPaths)
	}
	if res.ytPath != "" {
		return 1
	}
	return 0
}

func (d *Deps) logDownloadSend(ctx context.Context, msgID string, res downloadResolution, platform download.Platform, err error, start time.Time) {
	if d == nil || d.Logger == nil {
		return
	}
	outcome := "ok"
	if err != nil {
		outcome = "failed"
	}
	d.Logger.InfoContext(ctx, "download_send",
		"msg_id", msgID,
		"platform", string(platform),
		"resolver", resolutionResolver(res),
		"shape", shapeName(res.plan.kind),
		"outcome", outcome,
		"ms", time.Since(start).Milliseconds(),
		"items", resolutionItems(res),
	)
}
