package download

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

var (
	// ErrLive is a live stream, running, ended or not started: there is no file.
	ErrLive = fmt.Errorf("download: live stream: %w", ErrUnavailable)
	// ErrDeadLink is a share link its site no longer resolves to a post.
	ErrDeadLink = fmt.Errorf("download: dead share link: %w", ErrUnavailable)
	// ErrNotPost is a profile, channel, playlist or home page, not one post.
	ErrNotPost = errors.New("download: link is not a single post")
)

// CheckLink refuses, from the URL alone, a link that can never give one post. A
// share link that must be expanded first passes; check it again once expanded.
// The accepted shapes follow the yt-dlp and gallery-dl extractor examples.
func CheckLink(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return ErrURLRejected
	}
	if shouldExpandRedirect(u) {
		return nil
	}
	plan := PlanForURL(raw)
	if plan.Status != StatusSupported {
		return fmt.Errorf("%w: %s", ErrNoResolver, plan.Status)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	segs := strings.FieldsFunc(strings.ToLower(u.Path), func(r rune) bool { return r == '/' })
	if isLivePage(plan.Platform, host, segs) {
		return ErrLive
	}
	if !isPost(plan.Platform, host, segs, u.Query()) {
		return ErrNotPost
	}
	return nil
}

// CheckExpanded is CheckLink for the page a share link led to. TikTok and
// Pinterest send an expired or removed one to their home page.
func CheckExpanded(raw string) error {
	if u, err := url.Parse(raw); err == nil && strings.Trim(u.Path, "/") == "" {
		return ErrDeadLink
	}
	return CheckLink(raw)
}

func isLivePage(platform Platform, host string, segs []string) bool {
	n := len(segs)
	last := n > 0 && segs[n-1] == "live"
	switch platform {
	case PlatformTikTok:
		return strings.HasPrefix(host, "live.") || last || (n > 1 && segs[0] == "share" && segs[1] == "live")
	case PlatformYouTube:
		// /live/<id> stays allowed: an ended stream there is a normal video.
		return last || (n > 1 && segs[0] == "embed" && segs[1] == "live_stream")
	case PlatformInstagram:
		return n > 1 && segs[1] == "live"
	}
	return false
}

func isPost(platform Platform, host string, segs []string, q url.Values) bool {
	n := len(segs)
	at := func(i int, words ...string) bool { return i < n && slices.Contains(words, segs[i]) }
	// has reports one of words followed by an id.
	has := func(words ...string) bool {
		for i := range n - 1 {
			if slices.Contains(words, segs[i]) {
				return true
			}
		}
		return false
	}
	query := func(keys ...string) bool {
		return slices.ContainsFunc(keys, func(k string) bool { return q.Get(k) != "" })
	}
	switch platform {
	case PlatformTikTok:
		return has("video", "photo", "image", "slideshow", "note", "v", "embed") ||
			(host == "v.douyin.com" && n > 0) || query("modal_id")
	case PlatformYouTube:
		return (host == "youtu.be" && n > 0) || host == "consent.youtube.com" ||
			(at(0, "watch", "watch_popup", "movie_popup") && (n > 1 || query("v"))) ||
			(n > 1 && at(0, "shorts", "live", "embed", "v", "e", "clip")) || at(0, "attribution_link", "redirect")
	case PlatformInstagram:
		return (n > 1 && at(0, "p", "reel", "tv", "stories", "s")) ||
			(n > 1 && at(0, "reels") && !at(1, "audio")) ||
			(n > 2 && at(1, "p", "reel", "reels", "tv"))
	case PlatformX:
		return has("status", "statuses") || (n > 2 && at(0, "i") && at(1, "broadcasts", "spaces", "videos", "cards"))
	case PlatformThreads:
		return has("post") || (n > 1 && at(0, "t"))
	case PlatformReddit:
		return has("comments", "gallery", "video") || query("url") || (host != "reddit.com" && hostMatches(host, []string{"redd.it"}) && n > 0)
	case PlatformPinterest:
		return n > 1 && !at(0, "search", "ideas") && !at(1, "pins", "videos", "_saved", "_created") // a pin or a board
	case PlatformFacebook:
		return query("v", "fbid", "story_fbid", "set", "href") ||
			has("videos", "video", "reel", "reels", "posts", "post", "permalink", "photos", "photo", "stories", "share") ||
			(n > 2 && at(0, "groups"))
	case PlatformSoundCloud:
		return hostMatches(host, []string{"w.soundcloud.com"}) || (n > 1 && !has("sets") && !at(2, "sets", "albums", "recommended") &&
			!at(1, "tracks", "popular-tracks", "albums", "sets", "likes", "reposts", "comments", "followers", "following", "spotlight") &&
			!at(0, "discover", "stations", "playlists", "search", "you", "users"))
	case PlatformBandcamp:
		return has("track") || query("show")
	case PlatformMixcloud:
		return n > 1 && !at(0, "discover", "search") && !at(1, "uploads", "favorites", "listens", "stream", "playlists", "followers", "following")
	}
	return true
}

// isLoginWall reports a site that answered a share link with its sign-in page;
// the original link says more than that page does.
func isLoginWall(u *url.URL) bool {
	path := strings.ToLower(u.Path)
	return strings.HasPrefix(path, "/login") || strings.HasPrefix(path, "/accounts/login")
}

// pinterestDomains are Pinterest's own country sites next to pinterest.com.
var pinterestDomains = []string{
	"pinterest.com", "pin.it",
	"pinterest.at", "pinterest.be", "pinterest.ca", "pinterest.ch", "pinterest.cl", "pinterest.co.kr", "pinterest.co.uk",
	"pinterest.com.au", "pinterest.com.mx", "pinterest.de", "pinterest.dk", "pinterest.es", "pinterest.fr", "pinterest.id",
	"pinterest.ie", "pinterest.it", "pinterest.jp", "pinterest.nz", "pinterest.ph", "pinterest.pt", "pinterest.ru", "pinterest.se",
}
