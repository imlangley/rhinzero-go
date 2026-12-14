// Package search ports v1's image-search providers (toolkit/providers/*.js)
// onto the Go command layer: one outbound trust boundary, one result shape,
// and per-provider parsers that mirror the REAL upstream JSON contracts
// (verified against v1 source and, where reachable, the live endpoint).
//
// Deliberate deviations from v1, recorded because parity is NOT claimed:
//   - No AI query translation. v1 sent booru/Pixiv queries through the
//     RHIN_API_KEY chat endpoint first (toolkit/providers/utils.js
//     translateBooruSearchQuery / pixiv.js translatePixivSearchQuery). Here
//     the user's own words reach the provider — v1's own
//     `usedOriginalQueryFallback` path. Indonesian/UTF-8 text is preserved
//     verbatim and url.Values does the encoding.
//   - XTerm query params are encoded once. v1 passed encodeURIComponent(query)
//     into searchParams.set (googleimage.js:5), i.e. double-encoded.
//   - Pinterest local gallery-dl scraping (pinterest.js:96-112) is not
//     ported; only the XTerm remote contract is used.
package search

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/xterm"
)

// Result is one normalized image hit (v1 provider result shape).
type Result struct {
	URL    string // direct image URL
	Source string // page the image came from
	Title  string // short title line
	Body   string // extra caption lines (rating/tags/artist/...)
}

// Pin is one Pinterest video hit (v1 pinterestvideo.js `data.pins[]`).
type Pin struct {
	Link  string
	Title string
}

// Args is the provider-facing search invocation. It carries only the query,
// the bounded amount and the page. Providers never see command flags: the
// rating decision is passed explicitly per provider signature.
type Args struct {
	Text   string // user text, whitespace-collapsed, UTF-8 preserved
	Amount int    // 1..MaxAmount
	Page   int    // 1..MaxPage
}

const (
	// DefaultAmount is v1 parseImageSearchOptions' fallbackAmount.
	DefaultAmount = 5
	// MaxAmount is v1's maxAmount (10) for every image source.
	MaxAmount = 10
	// MaxPinterestPicks is v1 pinstik's `data.slice(0, 20)` pool.
	MaxPinterestPicks = 20

	// maxJSONBytes bounds every JSON API response body. It stays local: it is a
	// parser/response bound, not a media payload size.
	maxJSONBytes = 4 << 20
	// MaxImageBytes bounds one candidate image. v1 used 8 MiB
	// (fetchGuards DEFAULT_MAX_IMAGE_BYTES); that rejected common 10-20 MB
	// Safebooru/Danbooru originals. The shared search bound is 16 MiB: bigger
	// only inflates the download plus the 4096px decode while the batch holds
	// three prepared stills at once.
	MaxImageBytes = media.MaxSearchBytes
	// MaxVideoBytes keeps one downloaded video inside the shared search bound.
	MaxVideoBytes = media.MaxSearchBytes
	// maxImageDimension rejects decompression bombs before pixel allocation.
	// 4096 keeps the bound compatible with the rest of the media pipeline
	// (maker_cmds.go DecodeBounded calls use the same 4096): a 4096x4096 RGBA
	// frame is ~64 MiB, inside the process's 150 MB / GOMEMLIMIT 120 MiB
	// budget, whereas the previous 8192 would have allowed a ~256 MiB frame.
	maxImageDimension = 4096

	// pixivSearchPageSize / pixivMaxBackfillBatches are v1 pixiv.js:10-11.
	pixivSearchPageSize     = 30
	pixivMaxBackfillBatches = 4
)

// Provider/transport errors. Callers translate these into user text.
var (
	// ErrProviderUnavailable means the provider is not configured (no XTerm
	// base URL/key, no Pixiv refresh token). Callers must fail truthfully
	// instead of reporting an empty result set.
	ErrProviderUnavailable = errors.New("search: provider not configured")
	// ErrUnsupportedMedia means a downloaded body is not an image/video the
	// guarded pipeline accepts.
	ErrUnsupportedMedia = errors.New("search: unsupported media body")
	// errMissingData is v1's "Response missing data" (googleimage.js:8): an
	// XTerm envelope without the expected field is a provider fault, not an
	// empty result set.
	errMissingData = errors.New("search: response missing data")
)

// Request is one bounded outbound fetch.
type Request struct {
	URL      string
	MaxBytes int
	// Method defaults to GET. A non-GET method (trace.moe's image POST) needs
	// Body/ContentType and is served by the parent-injected POST client.
	Method      string
	Body        []byte
	ContentType string
}

// FetchFunc performs one Request. Implementations MUST validate the URL and
// every redirect hop as public and MUST bound the body to MaxBytes.
type FetchFunc func(ctx context.Context, req Request) ([]byte, error)

// SafeFetch is the default FetchFunc for a client with no injected fetcher and
// no parent HTTP client. It implements NO SSRF policy of its own: GET delegates
// to ai/tools.SafeFetch and POST to postGuarded, both using the shared
// ai/tools SSRF plumbing (single URL + redirect guard, shared secured client
// factory). No pinnedDial/BlockedIP policy is duplicated here.
func SafeFetch(ctx context.Context, req Request) ([]byte, error) {
	return fetchWith(ctx, nil, req)
}

// fetchWith routes one Request through the shared SSRF plumbing, using base
// (the parent's PublicHTTPClient) when non-nil.
func fetchWith(ctx context.Context, base *http.Client, req Request) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err() // never open a request after cancel
	default:
	}
	if req.Method == "" || strings.EqualFold(req.Method, http.MethodGet) {
		body, _, err := aitools.SafeFetch(ctx, base, req.URL, req.MaxBytes)
		return body, err
	}
	return postGuarded(ctx, base, req)
}

// defaultFetch binds the parent's PublicHTTPClient into a FetchFunc.
func defaultFetch(opts ClientOptions) FetchFunc {
	return func(ctx context.Context, req Request) ([]byte, error) {
		return fetchWith(ctx, opts.PublicHTTPClient, req)
	}
}

// postGuarded is the minimal POST path used by trace.moe (its image-search
// endpoint takes a raw body). It validates the URL (ai/tools.ValidatePublicURL,
// which also rejects a URL with userinfo) and reuses the shared secured client
// factory, so the POST inherits the same dial-time DNS pin and per-hop redirect
// guard as GET. It adds NO SSRF policy of its own EXCEPT a stricter redirect
// rule for body-carrying requests.
//
// The factory returns a fresh client that owns its transport clone; this call
// closes that idle pool. Any caller settings on a shared base are never mutated
// (the factory copies before wrapping): the stricter redirect policy is set on
// the factory COPY, never on the caller's client.
func postGuarded(ctx context.Context, base *http.Client, req Request) ([]byte, error) {
	if req.MaxBytes <= 0 {
		return nil, fmt.Errorf("search: maxBytes must be positive, got %d", req.MaxBytes)
	}
	// Derive the deadline BEFORE any work, so DNS validation and the request
	// share one budget instead of leaving resolution unbounded.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	u, err := aitools.ValidatePublicURL(ctx, req.URL, nil)
	if err != nil {
		return nil, err
	}
	client := aitools.NewPublicHTTPClient(base)
	defer client.CloseIdleConnections()
	// Refuse every redirect on the copy: a 307/308 would replay the user's
	// reverse-search bytes to another origin. The 3xx surfaces as a non-2xx
	// status below, so no second request is ever issued.
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return fmt.Errorf("search: POST redirect ditolak")
	}

	httpReq, err := http.NewRequestWithContext(ctx, req.Method, u.String(), bytes.NewReader(req.Body))
	if err != nil {
		return nil, fmt.Errorf("search: request: %w", err)
	}
	if req.ContentType != "" {
		httpReq.Header.Set("Content-Type", req.ContentType)
	}
	httpReq.Header.Set("User-Agent", "rhinzero-bot/1.0")
	resp, err := client.Do(httpReq)
	if err != nil {
		// *url.Error echoes the request URL (query/key); strip it while
		// keeping the wrapped cause so errors.Is still matches ctx/sentinels.
		return nil, fmt.Errorf("search: fetch: %w", aitools.SanitizeURLError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16)) //nolint:errcheck // drain for connection reuse
		return nil, fmt.Errorf("search: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(req.MaxBytes)+1))
	if err != nil {
		return nil, fmt.Errorf("search: read: %w", err)
	}
	if len(body) > req.MaxBytes {
		// Capped read: only a floor is known, never the real object size.
		return nil, fmt.Errorf("search: response too large: %w", media.AtLeast(uint64(len(body)), int64(req.MaxBytes)))
	}
	return body, nil
}

// ClientOptions is the copyable input for NewClient (Client itself carries a
// mutex, so it is never passed by value).
type ClientOptions struct {
	Fetch FetchFunc
	// PublicHTTPClient is the parent-owned SSRF-safe HTTP client (the future
	// shared pinned client). Every outbound provider call routes through it:
	// GET via ai/tools.SafeFetch and POST via postGuarded, plus pixiv's
	// fixed-host header-bearing calls. nil uses the stdlib default (still
	// guarded by ai/tools.ValidatePublicURL in the fetch wrappers).
	PublicHTTPClient  *http.Client
	XTermURL          string
	XTermKey          string
	PixivRefreshToken string
	PixivAPIBase      string
	PixivAuthURL      string
	Now               func() time.Time
}

// Client is the shared outbound surface for every provider. Build one with
// NewClient.
type Client struct {
	// Fetch is the SSRF-guarded fetch used for every user/provider URL.
	Fetch FetchFunc
	// XTerm is the v1 `api.xterm` base URL + key (config.json api.xterm,
	// overridden by XTERM_API_URL / XTERM_API_KEY in v1's global.js:77-80).
	XTermURL string
	XTermKey string

	// PixivRefreshToken is PIXIV_REFRESH_TOKEN. It is never hardcoded.
	PixivRefreshToken string
	// PixivAPIBase / PixivAuthURL default to the real v1 endpoints
	// (pixiv.js:225-226) and are overridable for tests.
	PixivAPIBase string
	PixivAuthURL string
	// httpClient serves pixiv only: token refresh is a signed POST and
	// search/image reads need Authorization/Referer headers. Every pixiv URL is
	// a fixed allowlisted host, so no user-controlled URL reaches it. It is the
	// parent's PublicHTTPClient when supplied, otherwise a client derived from
	// the shared secured factory (ownedHTTP then true).
	httpClient *http.Client
	// ownedHTTP is true when httpClient was created here (not the parent's
	// shared client), so Close may release its idle pool.
	ownedHTTP bool

	// Now is the clock (tests). nil → time.Now.
	Now func() time.Time

	// pixivHosts restricts the fixed-host pixiv client (see pixiv.go). nil
	// uses the production allowlist; tests point it at an httptest server.
	pixivHosts map[string]bool

	tokenMu     sync.Mutex
	token       string
	tokenExpiry time.Time
}

// xtermFallback applies v1's public defaults when a field is unset
// (xtermApi.js:8 config default), so an unconfigured install still resolves.
func xtermFallback(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

// NewClient fills the documented defaults.
func NewClient(opts ClientOptions) *Client {
	c := &Client{
		XTermURL:          xtermFallback(opts.XTermURL, xterm.DefaultURL),
		XTermKey:          xtermFallback(opts.XTermKey, xterm.DefaultKey),
		PixivRefreshToken: opts.PixivRefreshToken,
		PixivAPIBase:      opts.PixivAPIBase,
		PixivAuthURL:      opts.PixivAuthURL,
		httpClient:        opts.PublicHTTPClient,
		Now:               opts.Now,
	}
	c.Fetch = opts.Fetch
	if c.Fetch == nil {
		c.Fetch = defaultFetch(opts)
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.PixivAPIBase == "" {
		c.PixivAPIBase = "https://app-api.pixiv.net"
	}
	if c.PixivAuthURL == "" {
		c.PixivAuthURL = "https://oauth.secure.pixiv.net/auth/token"
	}
	if c.httpClient == nil {
		// No parent client supplied: derive one from the shared secured
		// factory so the fixed-host pixiv calls still get the dial-time DNS
		// pin. The factory copies, so the default transport is never mutated.
		c.httpClient = aitools.NewPublicHTTPClient(nil)
		c.httpClient.Timeout = 20 * time.Second
		c.ownedHTTP = true
	}
	return c
}

func (c *Client) now() time.Time {
	if c.Now == nil {
		return time.Now()
	}
	return c.Now()
}

// Close releases the idle pool of a client this package created. It is a no-op
// when the parent supplied (and owns) the shared PublicHTTPClient; a shared
// trusted client is never closed here. Safe to call once at shutdown.
func (c *Client) Close() {
	if c != nil && c.ownedHTTP && c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
}

// get performs one bounded GET through the injected FetchFunc.
func (c *Client) get(ctx context.Context, rawURL string, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = maxJSONBytes
	}
	body, err := c.Fetch(ctx, Request{URL: rawURL, MaxBytes: maxBytes})
	if err != nil {
		return nil, c.redact(err)
	}
	return body, nil
}

// post performs one bounded guarded POST (trace.moe image search).
func (c *Client) post(ctx context.Context, rawURL, contentType string, body []byte, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = maxJSONBytes
	}
	out, err := c.Fetch(ctx, Request{
		URL: rawURL, Method: http.MethodPost, Body: body,
		ContentType: contentType, MaxBytes: maxBytes,
	})
	if err != nil {
		return nil, c.redact(err)
	}
	return out, nil
}

// getJSON fetches and decodes one JSON document. Empty bodies are an error
// (v1 fetchJsonWithTimeout: "Empty response body").
func (c *Client) getJSON(ctx context.Context, rawURL string, out any) error {
	body, err := c.get(ctx, rawURL, maxJSONBytes)
	if err != nil {
		return err
	}
	return unmarshalJSON(body, out)
}

// unmarshalJSON decodes a JSON document, rejecting empty bodies.
func unmarshalJSON(body []byte, out any) error {
	if len(bytes.TrimSpace(body)) == 0 {
		return errors.New("search: empty response body")
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("search: invalid JSON response: %w", err)
	}
	return nil
}

// Image downloads one candidate image, bounded by MaxImageBytes.
func (c *Client) Image(ctx context.Context, rawURL string) ([]byte, error) {
	return c.get(ctx, rawURL, MaxImageBytes)
}

// Video downloads one candidate video, bounded by MaxVideoBytes. Callers must
// still run ValidateVideoInput before forwarding it.
func (c *Client) Video(ctx context.Context, rawURL string) ([]byte, error) {
	return c.get(ctx, rawURL, MaxVideoBytes)
}

// xtermURL builds an XTerm endpoint URL the way v1 does
// (`new URL("/api/search/...", api.xterm.url)`), then attaches the key.
func (c *Client) xtermURL(path string, params url.Values) (string, error) {
	base := strings.TrimSpace(c.XTermURL)
	if base == "" {
		return "", fmt.Errorf("%w: api.xterm.url kosong", ErrProviderUnavailable)
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("%w: api.xterm.url tidak valid", ErrProviderUnavailable)
	}
	u.Path = path
	u.RawPath = ""
	q := url.Values{}
	for k, vs := range params {
		q[k] = append([]string(nil), vs...)
	}
	q.Set("key", c.XTermKey)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// xterm calls one XTerm endpoint. Errors are redacted: the key rides in the
// query string, so a raw transport error would leak it.
func (c *Client) xterm(ctx context.Context, path string, params url.Values, out any) error {
	rawURL, err := c.xtermURL(path, params)
	if err != nil {
		return err
	}
	return c.getJSON(ctx, rawURL, out)
}

// redact strips configured secrets out of an error message. Provider errors
// are surfaced to users, so a key or refresh token must never survive.
//
// The immutable config secrets (XTermKey / PixivRefreshToken) are safe to read
// without the mutex. The CACHED access token is deliberately NOT inspected:
// accessToken holds tokenMu while calling pixivDo → redact, so locking here
// would deadlock, and the token only ever rides an Authorization header that a
// transport *url.Error* never echoes (the URL itself is sanitized before this).
func (c *Client) redact(err error) error {
	if err == nil {
		return nil
	}
	for _, sentinel := range []error{ErrProviderUnavailable, ErrUnsupportedMedia} {
		if errors.Is(err, sentinel) {
			return err
		}
	}
	msg := err.Error()
	changed := false
	for _, secret := range []string{c.XTermKey, c.PixivRefreshToken} {
		if len(secret) >= 6 && strings.Contains(msg, secret) {
			msg = strings.ReplaceAll(msg, secret, "[redacted]")
			changed = true
		}
	}
	if !changed {
		return err
	}
	return errors.New(msg)
}

// ── pixiv fixed-host HTTP (see pixiv.go) ───────────────────────────────────

// pixivDo performs one request against an allowlisted pixiv host and reads at
// most maxBytes+1. No user-controlled URL can reach it: callers pass either a
// constant endpoint or an i.pximg.net image URL. Before the request each URL is
// validated for https scheme, absence of userinfo, an allowed (default) port,
// and membership in the fixed allowlist; every redirect hop is re-checked with
// the SAME rules PLUS same-origin against the initial host, so a credential-
// bearing request (Authorization bearer / refresh-token form / Referer) can
// never be replayed to a different origin on the allowlist. The base client
// comes from the shared secured factory (dial-time DNS pin); a shallow copy
// carries the origin-locked redirect policy so the parent's shared client is
// never mutated.
//
// Errors never carry the URL or the token: ai/tools.SanitizeURLError strips the
// *url.Error URL (and redact removes any secret that slipped through).
func (c *Client) pixivDo(ctx context.Context, method, rawURL string, headers map[string]string, body io.Reader, maxBytes int) ([]byte, int, error) {
	if maxBytes <= 0 {
		return nil, 0, fmt.Errorf("search: maxBytes must be positive, got %d", maxBytes)
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, 0, fmt.Errorf("%w: pixiv url tidak valid", ErrUnsupportedMedia)
	}
	if err := c.validatePixivURL(u); err != nil {
		return nil, 0, err
	}
	// For a real (socket-opening) transport, also require the initial host to
	// resolve to a public address. The trusted offline fake seam skips this so
	// tests stay offline; same-origin redirects below reuse this validated
	// origin, so no second DNS probe is needed.
	if c.realTransport() {
		if _, err := aitools.ValidatePublicURL(ctx, u.String(), nil); err != nil {
			return nil, 0, err
		}
	}
	origin := strings.ToLower(u.Host)
	client := *c.httpClient
	client.CheckRedirect = c.pixivRedirectPolicy(origin)
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, 0, fmt.Errorf("search: pixiv request: %w", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, c.redact(fmt.Errorf("search: pixiv transport: %w", aitools.SanitizeURLError(err)))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil {
		return nil, resp.StatusCode, c.redact(fmt.Errorf("search: pixiv read: %w", err))
	}
	if len(data) > maxBytes {
		// Capped read: only a floor is known, never the real object size.
		return nil, resp.StatusCode, fmt.Errorf("search: pixiv response too large: %w", media.AtLeast(uint64(len(data)), int64(maxBytes)))
	}
	return data, resp.StatusCode, nil
}

// validatePixivURL enforces the fixed-host guard on one URL: no userinfo, an
// allowlisted hostname, and — in production — https on the default port. An
// allowlist match alone is not enough: pixiv hosts share a DNS name, not an
// origin, so scheme/userinfo/port must also hold.
//
// The pixivHosts map is the test-only seam (httptest loopback servers speak
// http on a random port); production never sets it, so the strict https/443
// rule always applies there.
func (c *Client) validatePixivURL(u *url.URL) error {
	if u.User != nil {
		return fmt.Errorf("%w: pixiv url dengan kredensial ditolak", ErrUnsupportedMedia)
	}
	if !c.pixivHostAllowed(u.Hostname()) {
		return fmt.Errorf("%w: pixiv host %q tidak diizinkan", ErrUnsupportedMedia, u.Hostname())
	}
	if c.pixivHosts != nil {
		if u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("%w: pixiv scheme %q ditolak", ErrUnsupportedMedia, u.Scheme)
		}
		return nil
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("%w: pixiv scheme %q ditolak", ErrUnsupportedMedia, u.Scheme)
	}
	if p := u.Port(); p != "" && p != "443" {
		return fmt.Errorf("%w: pixiv port %q ditolak", ErrUnsupportedMedia, p)
	}
	return nil
}

// pixivRedirectPolicy refuses any redirect that leaves the initial origin
// (scheme+host+port), fails the URL guard, or exceeds MaxRedirectHops, so a
// signed auth POST or a key-bearing request is never replayed to another host
// — even one on the same allowlist.
func (c *Client) pixivRedirectPolicy(origin string) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= aitools.MaxRedirectHops {
			return fmt.Errorf("search: pixiv redirect chain exceeded %d hops", aitools.MaxRedirectHops)
		}
		if err := c.validatePixivURL(req.URL); err != nil {
			return err
		}
		if !strings.EqualFold(req.URL.Host, origin) {
			return fmt.Errorf("%w: pixiv redirect ke origin %q ditolak", ErrUnsupportedMedia, req.URL.Host)
		}
		return nil
	}
}

// pixivHostAllowed is the v1 trust set for pixiv traffic (pixiv.js:225-230,
// utils.js PIXIV_REFERER + helpers/Events/search.js PIXIV_CDN_HOST), overridable
// for tests that point at an httptest server.
func (c *Client) pixivHostAllowed(host string) bool {
	if c.pixivHosts != nil {
		return c.pixivHosts[strings.ToLower(host)]
	}
	return pixivHostAllowed(host)
}

// realTransport reports whether the pixiv client opens real sockets (the
// shared factory or the stdlib transport). A trusted non-*http.Transport fake
// (the offline test seam) is not a real dialer, so the DNS public-address
// probe is skipped for it — the production guard is never weakened.
func (c *Client) realTransport() bool {
	if c.httpClient == nil || c.httpClient.Transport == nil {
		return true
	}
	_, ok := c.httpClient.Transport.(*http.Transport)
	return ok
}

func pixivHostAllowed(host string) bool {
	switch strings.ToLower(host) {
	case "oauth.secure.pixiv.net", "app-api.pixiv.net", "i.pximg.net":
		return true
	default:
		return false
	}
}

// pixivSign returns the md5(clientTime + hashSecret) pair pixiv's iOS app
// requires on auth calls (v1 pixiv.js:236-246).
func pixivSign(now time.Time) (clientTime, clientHash string) {
	clientTime = now.UTC().Format("2006-01-02T15:04:05+00:00")
	sum := md5.Sum([]byte(clientTime + pixivHashSecret))
	return clientTime, hex.EncodeToString(sum[:])
}

// accessToken returns a cached pixiv access token, refreshing at most once
// under the mutex so concurrent commands never stampede the auth endpoint.
func (c *Client) accessToken(ctx context.Context, force bool) (string, error) {
	if strings.TrimSpace(c.PixivRefreshToken) == "" {
		return "", fmt.Errorf("%w: PIXIV_REFRESH_TOKEN kosong", ErrProviderUnavailable)
	}
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if !force && c.token != "" && c.now().Before(c.tokenExpiry) {
		return c.token, nil
	}
	clientTime, clientHash := pixivSign(c.now())
	form := url.Values{
		"client_id":      {pixivClientID},
		"client_secret":  {pixivClientSecret},
		"get_secure_url": {"1"},
		"grant_type":     {"refresh_token"},
		"refresh_token":  {c.PixivRefreshToken},
	}
	headers := map[string]string{
		"x-client-time":  clientTime,
		"x-client-hash":  clientHash,
		"app-os":         "ios",
		"app-os-version": "16.4.1",
		"user-agent":     pixivUserAgent,
		"Content-Type":   "application/x-www-form-urlencoded",
	}
	data, status, err := c.pixivDo(ctx, http.MethodPost, c.PixivAuthURL, headers, strings.NewReader(form.Encode()), maxJSONBytes)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("search: pixiv token refresh gagal (HTTP %d)", status)
	}
	var parsed struct {
		Response struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int    `json:"expires_in"`
		} `json:"response"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return "", fmt.Errorf("search: pixiv token response tidak valid: %w", err)
	}
	if parsed.Response.AccessToken == "" {
		return "", errors.New("search: pixiv token refresh tidak mengembalikan access_token")
	}
	ttl := time.Duration(parsed.Response.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = time.Hour
	}
	c.token = parsed.Response.AccessToken
	// v1 PIXIV_TOKEN_SKEW_MS: refresh 60s before expiry.
	c.tokenExpiry = c.now().Add(ttl - time.Minute)
	return c.token, nil
}

// pixivSearchIllust calls /v1/search/illust, retrying once on 401 with a
// forced refresh (v1 pixiv.js:283-303).
func (c *Client) pixivSearchIllust(ctx context.Context, params url.Values) ([]byte, error) {
	for attempt := 0; attempt < 2; attempt++ {
		token, err := c.accessToken(ctx, attempt > 0)
		if err != nil {
			return nil, err
		}
		rawURL := strings.TrimRight(c.PixivAPIBase, "/") + "/v1/search/illust?" + params.Encode()
		headers := map[string]string{
			"App-OS":          "ios",
			"App-OS-Version":  "14.6",
			"User-Agent":      pixivUserAgent,
			"Accept-Language": "ja",
			"Authorization":   "Bearer " + token,
		}
		data, status, err := c.pixivDo(ctx, http.MethodGet, rawURL, headers, nil, maxJSONBytes)
		if err != nil {
			return nil, err
		}
		if status == http.StatusUnauthorized && attempt == 0 {
			c.tokenMu.Lock()
			c.token = ""
			c.tokenMu.Unlock()
			continue
		}
		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("search: pixiv search gagal (HTTP %d)", status)
		}
		return data, nil
	}
	return nil, errors.New("search: pixiv search gagal (HTTP 401)")
}

// pixivImage downloads one i.pximg.net image with the Referer v1 requires
// (utils.js createPixivImageFetchOptions).
func (c *Client) pixivImage(ctx context.Context, rawURL string) ([]byte, error) {
	headers := map[string]string{
		"Referer":    pixivReferer,
		"User-Agent": pixivUserAgent,
	}
	data, status, err := c.pixivDo(ctx, http.MethodGet, rawURL, headers, nil, MaxImageBytes)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("search: pixiv image gagal (HTTP %d)", status)
	}
	return data, nil
}

// ── shared helpers ─────────────────────────────────────────────────────────

// compactText mirrors v1 compactText (utils.js:33-37): collapse whitespace,
// cut to max with a single-character ellipsis.
func compactText(value string, max int) string {
	text := strings.Join(strings.Fields(value), " ")
	if max < 2 {
		if len(text) <= max {
			return text
		}
		return text[:max]
	}
	if len([]rune(text)) <= max {
		return text
	}
	runes := []rune(text)
	return string(runes[:max-1]) + "…"
}

// dedupeResults drops repeated URLs, keeping first-seen order.
func dedupeResults(in []Result) []Result {
	seen := make(map[string]struct{}, len(in))
	out := make([]Result, 0, len(in))
	for _, r := range in {
		if r.URL == "" {
			continue
		}
		if _, dup := seen[r.URL]; dup {
			continue
		}
		seen[r.URL] = struct{}{}
		out = append(out, r)
	}
	return out
}

// trimResults bounds a provider result set to n (n <= 0 keeps everything).
func trimResults(in []Result, n int) []Result {
	if n <= 0 || len(in) <= n {
		return in
	}
	return in[:n]
}

// httpURL reports whether raw is an absolute http(s) URL.
func httpURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}
