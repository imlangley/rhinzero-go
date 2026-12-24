package download

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/netguard"
)

// Platform is the provider identity derived from a validated URL (v1
// platforms.js). It never derives identity from digits or opaque LIDs.
type Platform string

const (
	PlatformUnknown    Platform = ""
	PlatformYouTube    Platform = "youtube"
	PlatformTikTok     Platform = "tiktok"
	PlatformFacebook   Platform = "facebook"
	PlatformSoundCloud Platform = "soundcloud"
	PlatformBandcamp   Platform = "bandcamp"
	PlatformMixcloud   Platform = "mixcloud"
	PlatformInstagram  Platform = "instagram"
	PlatformX          Platform = "x"
	PlatformReddit     Platform = "reddit"
	PlatformPinterest  Platform = "pinterest"
	PlatformSpotify    Platform = "spotify"
	PlatformMediaFire  Platform = "mediafire"
	PlatformGitHub     Platform = "github"
	PlatformRednote    Platform = "rednote"
	PlatformThreads    Platform = "threads"
)

// Resolver names the local downloader a plan may select. ResolverNone means
// fail-closed: no local process is allowed for this URL.
type Resolver string

const (
	ResolverNone      Resolver = ""
	ResolverYTDLP     Resolver = "yt-dlp"
	ResolverGalleryDL Resolver = "gallery-dl"
	ResolverCustom    Resolver = "custom-only"
	// ResolverAPI marks an API-only platform: there is no permitted local CLI,
	// the one RhinAPI resolve is the only backend and it runs before any send.
	ResolverAPI Resolver = "api"
)

type ResolverStatus string

const (
	StatusUnknown     ResolverStatus = "unknown"
	StatusSupported   ResolverStatus = "supported"
	StatusCustomOnly  ResolverStatus = "custom-only"
	StatusUnsupported ResolverStatus = "unsupported"
)

// MediaMode is a route hint from the URL path, not proof of the bytes a
// provider will return. The final shape still comes from the downloaded file.
type MediaMode string

const (
	ModeUnknown MediaMode = ""
	ModeVideo   MediaMode = "video"
	ModeAudio   MediaMode = "audio"
	ModeImage   MediaMode = "image"
	ModeGallery MediaMode = "gallery"
	ModeMixed   MediaMode = "mixed"
)

// ErrNoResolver is returned when a URL has no permitted local resolver.
var ErrNoResolver = errors.New("download: no local resolver for this platform")

// ResolverPlan is the v1 getResolverPlan shape kept typed: primary, fallback,
// gallery preference, and a mode hint. Unknown platforms carry no resolvers.
type ResolverPlan struct {
	Platform      Platform
	Status        ResolverStatus
	Mode          MediaMode
	Primary       Resolver
	Fallback      Resolver
	PreferGallery bool
	Reason        string
}

type Target struct {
	URL     string
	Gallery bool
	Plan    ResolverPlan
}

// shortlinkTimeout bounds a HEAD expansion; a timeout keeps the original URL
// (v1 expandRedirectUrl catch) instead of failing the download command.
const shortlinkTimeout = 12 * time.Second

const maxShortlinkHops = 5

// validateHopURL is the download package's DNS-aware counterpart to
// ValidatePublicURL: every redirect hop must stay http/https, credential-free,
// on a valid port, and resolve only to public addresses. A lookup seam keeps
// tests offline; production uses the system resolver.
func validateHopURL(ctx context.Context, raw string, lookup func(context.Context, string) ([]net.IP, error)) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid url", ErrURLRejected)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("%w: scheme %q", ErrURLRejected, u.Scheme)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: credentials", ErrURLRejected)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return nil, fmt.Errorf("%w: host %q", ErrURLRejected, host)
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("%w: port %q", ErrURLRejected, port)
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		if netguard.PrivateHost(host) {
			return nil, fmt.Errorf("%w: literal %s", ErrURLRejected, host)
		}
		return u, nil
	}
	if lookup == nil {
		lookup = lookupPublicIP
	}
	addrs, err := lookup(ctx, host)
	if err != nil || len(addrs) == 0 {
		return nil, fmt.Errorf("%w: dns %s", ErrURLRejected, host)
	}
	for _, ip := range addrs {
		if netguard.BlockedIP(ip) {
			return nil, fmt.Errorf("%w: resolved %s", ErrURLRejected, host)
		}
	}
	return u, nil
}

func lookupPublicIP(ctx context.Context, host string) ([]net.IP, error) {
	records, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(records))
	for _, record := range records {
		ips = append(ips, record.IP)
	}
	return ips, nil
}

// shortlinkHosts mirrors v1 resolverChain.js SHORTLINK_HOSTS. ig.me is a Go
// extension, not v1 parity: it is only followed when its redirect stays on a
// supported public host.
var shortlinkHosts = map[string]struct{}{
	"vt.tiktok.com":     {},
	"vm.tiktok.com":     {},
	"fb.watch":          {},
	"pin.it":            {},
	"t.co":              {},
	"on.soundcloud.com": {},
	"redd.it":           {},
	"ig.me":             {}, // extension, as are the four below
	"instagr.am":        {},
	"fb.me":             {},
	"pic.twitter.com":   {},
	"pic.x.com":         {},
}

// ResolveTarget validates every redirect hop with download's public-URL guard
// and performs the request through a connect-time pinned transport, so a DNS
// answer that changes between validation and dial cannot reach a private host.
func ResolveTarget(ctx context.Context, raw string) (Target, error) {
	return resolveTargetWithLookup(ctx, &http.Client{Transport: pinnedTransport(nil, nil)}, nil, raw)
}

func resolveTargetWithLookup(ctx context.Context, client *http.Client, lookup func(context.Context, string) ([]net.IP, error), raw string) (Target, error) {
	if err := ctx.Err(); err != nil {
		return Target{}, fmt.Errorf("download: resolve share link: %w", err)
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return Target{}, ErrURLRejected
	}
	if !shouldExpandRedirect(u) {
		return classifyTarget(raw), nil
	}

	// Even an injected client must not follow an unvalidated redirect itself.
	copyClient := *client
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client = &copyClient
	ctx, cancel := context.WithTimeout(ctx, shortlinkTimeout)
	defer cancel()

	current := raw
	for hop := 0; hop <= maxShortlinkHops; hop++ {
		cleaned, err := validateHopURL(ctx, current, lookup)
		if err != nil {
			return Target{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, cleaned.String(), nil)
		if err != nil {
			return classifyTarget(raw), nil
		}
		req.Header.Set("User-Agent", "Mozilla/5.0")
		resp, err := client.Do(req)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return Target{}, fmt.Errorf("download: resolve share link: %w", ctxErr)
			}
			return classifyTarget(raw), nil
		}
		// No body is needed: do not read or buffer a provider page.
		_ = resp.Body.Close()
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			location, err := resp.Location()
			if err != nil || location.String() == "" {
				return classifyTarget(raw), nil
			}
			if isLoginWall(location) {
				return classifyTarget(current), nil
			}
			current = location.String()
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return classifyTarget(raw), nil
		}
		if isFacebookShareURL(current) {
			// Facebook sometimes answers a share link with a 200 page instead
			// of a redirect. That page carries the canonical post URL, which is
			// the only form the local extractors understand.
			if canonical := facebookCanonical(ctx, client, current); canonical != "" {
				if cu, err := url.Parse(canonical); err == nil &&
					hostMatches(strings.ToLower(strings.TrimSuffix(cu.Hostname(), ".")), []string{"facebook.com", "fb.com"}) {
					if cleaned, err := validateHopURL(ctx, canonical, lookup); err == nil {
						return classifyTarget(cleaned.String()), nil
					}
				}
			}
		}
		return classifyTarget(current), nil
	}
	return classifyTarget(raw), nil
}

func shouldExpandRedirect(u *url.URL) bool {
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if _, ok := shortlinkHosts[host]; ok {
		return true
	}
	path := strings.ToLower(u.EscapedPath())
	switch {
	case hostMatches(host, []string{"tiktok.com"}) && strings.HasPrefix(path, "/t/"):
		return true
	case hostMatches(host, []string{"facebook.com"}) && strings.HasPrefix(path, "/share/"):
		return true
	case hostMatches(host, []string{"reddit.com"}) && isRedditSharePath(path):
		return true
	case hostMatches(host, []string{"instagram.com"}) && strings.HasPrefix(path, "/share/"):
		return true
	}
	return false
}

// isRedditSharePath matches the /r/<sub>/s/<token> (or /u/, /user/) share form that only
// gallery-dl understands; resolving it first gives yt-dlp a canonical URL.
func isRedditSharePath(path string) bool {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	return len(parts) == 4 && (parts[0] == "r" || parts[0] == "u" || parts[0] == "user") && parts[2] == "s"
}

func isFacebookShareURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return false
	}
	return hostMatches(strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")), []string{"facebook.com"}) &&
		strings.HasPrefix(strings.ToLower(u.EscapedPath()), "/share/")
}

var (
	canonicalLinkTag = regexp.MustCompile(`(?i)<link[^>]*\brel=["']canonical["'][^>]*>`)
	ogURLMetaTag     = regexp.MustCompile(`(?i)<meta[^>]*\bproperty=["']og:url["'][^>]*>`)
	hrefAttr         = regexp.MustCompile(`(?i)\bhref=["']([^"']+)["']`)
	contentAttr      = regexp.MustCompile(`(?i)\bcontent=["']([^"']+)["']`)
)

// facebookCanonical reads one bounded share page and returns its canonical
// post URL. The caller re-validates the result before use.
func facebookCanonical(ctx context.Context, client *http.Client, shareURL string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, shareURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return ""
	}
	for _, probe := range []struct {
		tag  *regexp.Regexp
		attr *regexp.Regexp
	}{{canonicalLinkTag, hrefAttr}, {ogURLMetaTag, contentAttr}} {
		tag := probe.tag.Find(body)
		if tag == nil {
			continue
		}
		if m := probe.attr.FindSubmatch(tag); len(m) == 2 {
			return string(m[1])
		}
	}
	return ""
}

func hasSharePath(path string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func classifyTarget(raw string) Target {
	plan := PlanForURL(raw)
	return Target{URL: raw, Gallery: plan.Primary == ResolverGalleryDL, Plan: plan}
}

// PlanForURL classifies a URL without any network call. Unknown and custom-only
// hosts get no local resolver: callers must fail closed instead of handing a
// guessed URL to yt-dlp or gallery-dl.
func PlanForURL(raw string) ResolverPlan {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return ResolverPlan{Status: StatusUnknown, Reason: "unknown-platform"}
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	path := strings.ToLower(u.EscapedPath() + "?" + u.RawQuery)
	platform := platformForHost(host)
	if platform == PlatformUnknown {
		return ResolverPlan{Status: StatusUnknown, Reason: "unknown-platform"}
	}
	if platform == PlatformRednote {
		return ResolverPlan{Platform: platform, Status: StatusUnsupported, Reason: "unsupported-or-removed"}
	}
	switch platform {
	case PlatformSpotify, PlatformMediaFire, PlatformGitHub:
		return ResolverPlan{Platform: platform, Status: StatusCustomOnly, Reason: "custom-only", Mode: customMode(platform)}
	case PlatformThreads:
		// API-only: no local CLI may claim success for a Threads URL. The
		// single RhinAPI download.social resolve is the sole backend.
		return ResolverPlan{Platform: platform, Status: StatusSupported, Mode: ModeMixed, Primary: ResolverAPI, Reason: "api-only"}
	}

	primary, fallback := ResolverYTDLP, ResolverNone
	if platform == PlatformPinterest {
		primary = ResolverGalleryDL
	}
	if socialPlatform(platform) {
		fallback = ResolverYTDLP
		if primary == ResolverYTDLP {
			fallback = ResolverGalleryDL
		}
	}
	mode, preferGallery, reason := pathMode(platform, path)
	if preferGallery && primary == ResolverYTDLP && fallback == ResolverGalleryDL {
		primary, fallback = fallback, primary
	}
	return ResolverPlan{
		Platform: platform, Status: StatusSupported, Mode: mode,
		Primary: primary, Fallback: fallback, PreferGallery: preferGallery, Reason: reason,
	}
}

func platformForHost(host string) Platform {
	switch {
	case hostMatches(host, []string{"youtube.com", "youtu.be", "youtube-nocookie.com"}):
		return PlatformYouTube
	case hostMatches(host, []string{"tiktok.com", "douyin.com"}):
		return PlatformTikTok
	case hostMatches(host, []string{"facebook.com", "fb.watch", "fb.com"}):
		return PlatformFacebook
	case hostMatches(host, []string{"soundcloud.com"}):
		return PlatformSoundCloud
	case hostMatches(host, []string{"bandcamp.com"}):
		return PlatformBandcamp
	case hostMatches(host, []string{"mixcloud.com"}):
		return PlatformMixcloud
	case hostMatches(host, []string{"instagram.com"}):
		return PlatformInstagram
	case hostMatches(host, []string{"x.com", "twitter.com", "t.co"}):
		return PlatformX
	case hostMatches(host, []string{"reddit.com", "redd.it"}):
		return PlatformReddit
	case hostMatches(host, pinterestDomains):
		return PlatformPinterest
	case hostMatches(host, []string{"spotify.com"}):
		return PlatformSpotify
	case hostMatches(host, []string{"mediafire.com"}):
		return PlatformMediaFire
	case hostMatches(host, []string{"github.com"}):
		return PlatformGitHub
	case hostMatches(host, []string{"threads.net", "threads.com"}):
		return PlatformThreads
	case hostMatches(host, []string{"xiaohongshu.com", "xhslink.com"}):
		return PlatformRednote
	}
	return PlatformUnknown
}

func socialPlatform(platform Platform) bool {
	switch platform {
	case PlatformTikTok, PlatformFacebook, PlatformInstagram, PlatformX, PlatformReddit:
		return true
	}
	return false
}

func customMode(platform Platform) MediaMode {
	if platform == PlatformSpotify {
		return ModeAudio
	}
	return ModeUnknown
}

// pathMode mirrors v1 preferGalleryDlPrimary and adds the mode hint used by
// captions. A path hint never bypasses the final MIME/magic check on bytes.
func pathMode(platform Platform, path string) (MediaMode, bool, string) {
	switch platform {
	case PlatformTikTok:
		if strings.Contains(path, "/photo/") || strings.Contains(path, "/image/") || strings.Contains(path, "/slideshow/") {
			return ModeGallery, true, "photo-like-url"
		}
		return ModeMixed, false, ""
	case PlatformInstagram:
		if hasSharePath(path, "/p/", "/stories/", "/share/") {
			return ModeGallery, true, "photo-like-url"
		}
		return ModeMixed, false, ""
	case PlatformFacebook:
		if hasSharePath(path, "/video/", "/videos/", "/watch/", "/reel/", "/share/v/") {
			return ModeVideo, false, ""
		}
		// Canonical share targets use /groups/<g>/posts/<id>,
		// /<user>/posts/<id> or /groups/<g>/permalink/<id>; treat them like
		// other photo/post paths so gallery-dl (and its cookie jar) starts
		// first instead of a video-only yt-dlp attempt.
		if hasSharePath(path, "/post/", "/posts/", "/photo/", "/photos/", "/share/p/") ||
			strings.Contains(path, "/posts/") || strings.Contains(path, "/permalink/") ||
			strings.Contains(path, "story_fbid=") || strings.Contains(path, "fbid=") {
			return ModeGallery, true, "photo-like-url"
		}
		return ModeMixed, false, ""
	case PlatformX:
		if strings.Contains(path, "/photo/") || strings.Contains(path, "/media/") {
			return ModeGallery, true, "photo-like-url"
		}
		return ModeMixed, false, ""
	case PlatformPinterest:
		return ModeGallery, true, "gallery-platform"
	case PlatformSoundCloud, PlatformBandcamp, PlatformMixcloud, PlatformSpotify:
		return ModeAudio, false, ""
	case PlatformReddit:
		return ModeMixed, false, ""
	default:
		return ModeVideo, false, ""
	}
}
