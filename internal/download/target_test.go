package download

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

type targetTransport func(*http.Request) (*http.Response, error)

func (f targetTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func publicTargetLookup(context.Context, string) ([]net.IP, error) {
	return []net.IP{net.ParseIP("93.184.216.34")}, nil
}

func TestClassifyTarget(t *testing.T) {
	for _, tc := range []struct {
		url     string
		gallery bool
	}{
		{"https://www.tiktok.com/@fixture/photo/1", true},
		{"https://www.tiktok.com/@fixture/video/1", false},
		{"https://www.instagram.com/p/fixture/", true},
		{"https://www.instagram.com/reel/fixture/", false},
		{"https://www.pinterest.com/pin/1", true},
		{"https://www.youtube.com/watch?v=fixture", false},
		{"https://notinstagram.com/p/fixture", false},
	} {
		if got := classifyTarget(tc.url); got.URL != tc.url || got.Gallery != tc.gallery {
			t.Errorf("classify %s: %+v", tc.url, got)
		}
	}
}

// TestResolverPlanMatrix pins every v1 platform host, the photo-like path
// rules, and fail-closed custom/unknown routes. Vimeo, Dailymotion and Twitch
// support was removed by operator request: their hosts must stay unknown with
// no resolver, so a stale alias or raw URL cannot reach a subprocess.
func TestResolverPlanMatrix(t *testing.T) {
	for _, tc := range []struct {
		raw      string
		platform Platform
		status   ResolverStatus
		mode     MediaMode
		primary  Resolver
		fallback Resolver
		prefer   bool
	}{
		{"https://youtube.com/watch?v=x", PlatformYouTube, StatusSupported, ModeVideo, ResolverYTDLP, ResolverNone, false},
		{"https://youtu.be/x", PlatformYouTube, StatusSupported, ModeVideo, ResolverYTDLP, ResolverNone, false},
		{"https://music.youtube.com/watch?v=x", PlatformYouTube, StatusSupported, ModeVideo, ResolverYTDLP, ResolverNone, false},
		{"https://www.tiktok.com/@a/video/1", PlatformTikTok, StatusSupported, ModeMixed, ResolverYTDLP, ResolverGalleryDL, false},
		{"https://www.tiktok.com/@a/photo/1", PlatformTikTok, StatusSupported, ModeGallery, ResolverGalleryDL, ResolverYTDLP, true},
		{"https://www.tiktok.com/@a/slideshow/1", PlatformTikTok, StatusSupported, ModeGallery, ResolverGalleryDL, ResolverYTDLP, true},
		{"https://www.facebook.com/watch/?v=1", PlatformFacebook, StatusSupported, ModeVideo, ResolverYTDLP, ResolverGalleryDL, false},
		{"https://www.facebook.com/share/p/1/", PlatformFacebook, StatusSupported, ModeGallery, ResolverGalleryDL, ResolverYTDLP, true},
		{"https://www.facebook.com/groups/g/posts/42/", PlatformFacebook, StatusSupported, ModeGallery, ResolverGalleryDL, ResolverYTDLP, true},
		{"https://www.facebook.com/groups/g/permalink/42/", PlatformFacebook, StatusSupported, ModeGallery, ResolverGalleryDL, ResolverYTDLP, true},
		{"https://www.facebook.com/100003048559306/posts/42/", PlatformFacebook, StatusSupported, ModeGallery, ResolverGalleryDL, ResolverYTDLP, true},
		{"https://fb.watch/x/", PlatformFacebook, StatusSupported, ModeMixed, ResolverYTDLP, ResolverGalleryDL, false},
		{"https://vimeo.com/1", PlatformUnknown, StatusUnknown, ModeUnknown, ResolverNone, ResolverNone, false},
		{"https://dai.ly/x", PlatformUnknown, StatusUnknown, ModeUnknown, ResolverNone, ResolverNone, false},
		{"https://twitch.tv/videos/1", PlatformUnknown, StatusUnknown, ModeUnknown, ResolverNone, ResolverNone, false},
		{"https://on.soundcloud.com/x", PlatformSoundCloud, StatusSupported, ModeAudio, ResolverYTDLP, ResolverNone, false},
		{"https://bandcamp.com/x", PlatformBandcamp, StatusSupported, ModeAudio, ResolverYTDLP, ResolverNone, false},
		{"https://mixcloud.com/x", PlatformMixcloud, StatusSupported, ModeAudio, ResolverYTDLP, ResolverNone, false},
		{"https://www.instagram.com/reel/x/", PlatformInstagram, StatusSupported, ModeMixed, ResolverYTDLP, ResolverGalleryDL, false},
		{"https://www.instagram.com/share/x/", PlatformInstagram, StatusSupported, ModeGallery, ResolverGalleryDL, ResolverYTDLP, true},
		{"https://x.com/a/status/1", PlatformX, StatusSupported, ModeMixed, ResolverYTDLP, ResolverGalleryDL, false},
		{"https://twitter.com/a/status/1/photo/1", PlatformX, StatusSupported, ModeGallery, ResolverGalleryDL, ResolverYTDLP, true},
		{"https://redd.it/x", PlatformReddit, StatusSupported, ModeMixed, ResolverYTDLP, ResolverGalleryDL, false},
		{"https://pin.it/x", PlatformPinterest, StatusSupported, ModeGallery, ResolverGalleryDL, ResolverNone, true},
		{"https://open.spotify.com/track/x", PlatformSpotify, StatusCustomOnly, ModeAudio, ResolverNone, ResolverNone, false},
		{"https://mediafire.com/x", PlatformMediaFire, StatusCustomOnly, ModeUnknown, ResolverNone, ResolverNone, false},
		{"https://github.com/a/b", PlatformGitHub, StatusCustomOnly, ModeUnknown, ResolverNone, ResolverNone, false},
		{"https://www.threads.net/@a/post/x", PlatformThreads, StatusSupported, ModeMixed, ResolverAPI, ResolverNone, false},
		{"https://threads.com/@a/post/x", PlatformThreads, StatusSupported, ModeMixed, ResolverAPI, ResolverNone, false},
		{"https://threads.net.evil.example/@a", PlatformUnknown, StatusUnknown, ModeUnknown, ResolverNone, ResolverNone, false},
		{"https://notthreads.net/@a", PlatformUnknown, StatusUnknown, ModeUnknown, ResolverNone, ResolverNone, false},
		{"https://xhslink.com/x", PlatformRednote, StatusUnsupported, ModeUnknown, ResolverNone, ResolverNone, false},
		{"https://example.com/x", PlatformUnknown, StatusUnknown, ModeUnknown, ResolverNone, ResolverNone, false},
	} {
		got := PlanForURL(tc.raw)
		if got.Platform != tc.platform || got.Status != tc.status || got.Mode != tc.mode ||
			got.Primary != tc.primary || got.Fallback != tc.fallback || got.PreferGallery != tc.prefer {
			t.Errorf("PlanForURL(%q) = %+v, want %s/%s/%s primary=%s fallback=%s prefer=%v",
				tc.raw, got, tc.platform, tc.status, tc.mode, tc.primary, tc.fallback, tc.prefer)
		}
	}
}

func TestRemovedPlatformsFailClosedWithoutNetwork(t *testing.T) {
	client := &http.Client{Transport: targetTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("removed platform URL was fetched")
		return nil, nil
	})}
	for _, raw := range []string{"https://vimeo.com/1", "https://dai.ly/x", "https://twitch.tv/videos/1"} {
		got, err := resolveTargetWithLookup(context.Background(), client, publicTargetLookup, raw)
		if err != nil || got.Plan.Status != StatusUnknown || got.Plan.Primary != ResolverNone || got.Gallery {
			t.Fatalf("removed platform %q = %+v, err=%v", raw, got, err)
		}
	}
}

func TestShortlinkExpansionUsesHeadAndValidatedHops(t *testing.T) {
	methods := []string{}
	client := &http.Client{Transport: targetTransport(func(r *http.Request) (*http.Response, error) {
		methods = append(methods, r.Method)
		if len(methods) == 1 {
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://www.tiktok.com/@fixture/photo/1"}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	got, err := resolveTargetWithLookup(context.Background(), client, publicTargetLookup, "https://vt.tiktok.com/fixture")
	if err != nil || !got.Gallery || got.URL != "https://www.tiktok.com/@fixture/photo/1" {
		t.Fatalf("expanded target = %+v, err=%v", got, err)
	}
	for i, method := range methods {
		if method != http.MethodHead {
			t.Errorf("hop %d used %s, want HEAD", i, method)
		}
	}
	if len(methods) != 2 {
		t.Fatalf("hops = %d, want 3", len(methods))
	}
}

func TestShortlinkRedirectLimitKeepsOriginal(t *testing.T) {
	client := &http.Client{Transport: targetTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{r.URL.String() + "x"}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	got, err := resolveTargetWithLookup(context.Background(), client, publicTargetLookup, "https://vt.tiktok.com/fixture")
	if err != nil || got.URL != "https://vt.tiktok.com/fixture" || got.Gallery {
		t.Fatalf("overlong chain = %+v, err=%v", got, err)
	}
}

func TestShortlinkHeadFailureKeepsOriginal(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  targetTransport
	}{
		{"network", func(*http.Request) (*http.Response, error) { return nil, errors.New("HEAD failed") }},
		{"empty", func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}},
		{"http-error", func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: tc.run}
			got, err := resolveTargetWithLookup(context.Background(), client, publicTargetLookup, "https://pin.it/fixture")
			if err != nil || got.URL != "https://pin.it/fixture" || !got.Gallery {
				t.Fatalf("fallback target = %+v, err=%v", got, err)
			}
		})
	}
}

func TestResolveShareLinkGuardsAndCancellation(t *testing.T) {
	for _, destination := range []string{"https://127.0.0.1/private", "https://user:pass@www.tiktok.com/x"} {
		calls := 0
		client := &http.Client{Transport: targetTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{destination}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		})}
		got, err := resolveTargetWithLookup(context.Background(), client, publicTargetLookup, "https://vt.tiktok.com/fixture")
		if destination == "https://www.tiktok.com/@fixture/photo/1" {
			if err != nil || !got.Gallery || calls != 2 {
				t.Fatalf("photo redirect: %+v %v calls=%d", got, err, calls)
			}
		} else if !errors.Is(err, ErrURLRejected) || calls != 1 {
			t.Fatalf("unsafe redirect was fetched: %v calls=%d", err, calls)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := &http.Client{Transport: targetTransport(func(*http.Request) (*http.Response, error) { return nil, context.Canceled })}
	if _, err := resolveTargetWithLookup(ctx, client, publicTargetLookup, "https://vt.tiktok.com/fixture"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
}

func TestCanonicalTargetDoesNotFetch(t *testing.T) {
	client := &http.Client{Transport: targetTransport(func(*http.Request) (*http.Response, error) { t.Fatal("canonical URL was fetched"); return nil, nil })}
	if target, err := resolveTargetWithLookup(context.Background(), client, publicTargetLookup, "https://www.instagram.com/p/fixture"); err != nil || !target.Gallery {
		t.Fatalf("canonical target: %+v %v", target, err)
	}
}

func TestFacebookShareUsesCanonicalPage(t *testing.T) {
	const canonical = "https://www.facebook.com/groups/fixture/posts/42/"
	page := `<html><head><link rel="canonical" href="` + canonical + `" /></head></html>`
	client := &http.Client{Transport: targetTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(page)), Request: r}, nil
	})}
	got, err := resolveTargetWithLookup(context.Background(), client, publicTargetLookup,
		"https://www.facebook.com/share/p/fixture/")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got.URL != canonical {
		t.Fatalf("target = %q, want canonical %q", got.URL, canonical)
	}
}

func TestBareFacebookShareExpands(t *testing.T) {
	const canonical = "https://www.facebook.com/fixture/posts/42/"
	methods := []string{}
	client := &http.Client{Transport: targetTransport(func(r *http.Request) (*http.Response, error) {
		methods = append(methods, r.Method)
		if r.URL.String() == canonical {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}
		return &http.Response{
			StatusCode: 302,
			Header:     http.Header{"Location": []string{canonical}},
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    r,
		}, nil
	})}
	got, err := resolveTargetWithLookup(context.Background(), client, publicTargetLookup,
		"https://www.facebook.com/share/1ECqxhS86b/")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got.URL != canonical {
		t.Fatalf("target = %q, want %q", got.URL, canonical)
	}
	if len(methods) == 0 || methods[0] != http.MethodHead {
		t.Fatalf("bare share used %v, want a validated HEAD hop", methods)
	}
}

func TestRedditShareExpands(t *testing.T) {
	const canonical = "https://www.reddit.com/r/fixture/comments/abc/post/"
	client := &http.Client{Transport: targetTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == canonical {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}
		return &http.Response{
			StatusCode: 302,
			Header:     http.Header{"Location": []string{canonical}},
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    r,
		}, nil
	})}
	got, err := resolveTargetWithLookup(context.Background(), client, publicTargetLookup,
		"https://www.reddit.com/r/fixture/s/token")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got.URL != canonical {
		t.Fatalf("target = %q, want %q", got.URL, canonical)
	}
}
