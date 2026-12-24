package download

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestCheckLink(t *testing.T) {
	for raw, want := range map[string]error{
		"https://www.tiktok.com/@someone/live":                                            ErrLive,
		"https://www.tiktok.com/@someone/live?enter_from=share":                           ErrLive,
		"https://m.tiktok.com/share/live/7300000000000000000/":                            ErrLive,
		"https://live.tiktok.com/abc":                                                     ErrLive,
		"https://www.youtube.com/@someone/live":                                           ErrLive,
		"https://www.instagram.com/someone/live/":                                         ErrLive,
		"https://www.tiktok.com/@someone":                                                 ErrNotPost,
		"https://www.tiktok.com/":                                                         ErrNotPost,
		"https://www.youtube.com/@someone/videos":                                         ErrNotPost,
		"https://www.youtube.com/channel/UCabc":                                           ErrNotPost,
		"https://www.instagram.com/someone/":                                              ErrNotPost,
		"https://x.com/someone":                                                           ErrNotPost,
		"https://www.threads.net/@someone":                                                ErrNotPost,
		"https://facebook.com":                                                            ErrNotPost,
		"https://www.tiktok.com/@USER/liked":                                              ErrNotPost,
		"https://tiktok.com/tag/hello2018":                                                ErrNotPost,
		"https://www.tiktok.com/music/x-6956990112127585029":                              ErrNotPost,
		"https://www.youtube.com/playlist?list=PL1":                                       ErrNotPost,
		"https://www.youtube.com/feed/history":                                            ErrNotPost,
		"https://www.youtube.com/NASAgovVideo/videos":                                     ErrNotPost,
		"https://www.youtube.com/watch?feature=foo":                                       ErrNotPost,
		"https://www.instagram.com/USER/reels/":                                           ErrNotPost,
		"https://www.instagram.com/explore/tags/TAG/":                                     ErrNotPost,
		"https://x.com/USER/media":                                                        ErrNotPost,
		"https://x.com/i/lists/12345":                                                     ErrNotPost,
		"https://x.com/search?q=QUERY":                                                    ErrNotPost,
		"https://www.facebook.com/USERNAME":                                               ErrNotPost,
		"https://www.facebook.com/USERNAME/photos":                                        ErrNotPost,
		"https://www.facebook.com/profile.php?id=100064860875397":                         ErrNotPost,
		"https://www.reddit.com/r/lavaporn/":                                              ErrNotPost,
		"https://www.reddit.com/user/username/":                                           ErrNotPost,
		"https://www.pinterest.com/USER/":                                                 ErrNotPost,
		"https://www.pinterest.com/search/pins/?q=nature":                                 ErrNotPost,
		"https://soundcloud.com/jcv246/likes":                                             ErrNotPost,
		"https://soundcloud.com/leviryan/sets/out-of-spite":                               ErrNotPost,
		"https://blazo.bandcamp.com/album/jazz-format-mixtape-vol-1":                      ErrNotPost,
		"https://www.tiktok.com/@patroxofficial/video/6742501081818877190?langCountry=en": nil,
		"https://www.tiktok.com/@/video/7240568259186019630":                              nil,
		"https://www.tiktok.com/share/video/7668090902816017671/":                         nil,
		"https://www.douyin.com/video/6950251282489675042":                                nil,
		"https://v.douyin.com/abc123/":                                                    nil,
		"https://www.tiktok.com/t/ZGdhVtER2//":                                            nil,
		"https://ig.me/abc":                                                               nil,
		"https://instagr.am/p/abc/":                                                       nil,
		"https://pic.twitter.com/abc":                                                     nil,
		"https://www.youtube.com/live/qVv6vCqciTM":                                        nil,
		"https://www.youtube.com/shorts/sSM9J5YH_60":                                      nil,
		"https://www.youtube.com/clip/UgytZKpehg-hEMBSn3F4AaABCQ":                         nil,
		"https://www.youtube-nocookie.com/embed/CsmdDsKjzN8":                              nil,
		"https://music.youtube.com/watch?v=DbCvuSGfR3Y":                                   nil,
		"https://youtu.be/uWyaPkt-VOI?list=PL9D9FC436B881BA21":                            nil,
		"https://www.instagram.com/reels/CDg_6Y1pxWu/":                                    nil,
		"https://www.instagram.com/marvelskies.fc/reel/CWqAgUZgCku/":                      nil,
		"https://www.instagram.com/stories/geekmig/2724343156064789461":                   nil,
		"https://www.instagram.com/s/aGlnaGxpZ2h0OjE4MDQyNTA5NDg4MTcwMDk1":                nil,
		"https://x.com/i/web/status/112900228289540096":                                   nil,
		"https://twitter.com/a/status/1065692031626829824/video/1":                        nil,
		"https://x.com/i/broadcasts/1OyKAVQrgzwGb":                                        nil,
		"https://www.threads.net/@a/post/abc":                                             nil,
		"https://www.threads.com/t/abc":                                                   nil,
		"https://www.facebook.com/watch/live/?v=1823658634322275":                         nil,
		"https://www.facebook.com/photo/?fbid=10160743390456729":                          nil,
		"https://m.facebook.com/story.php?story_fbid=1035862816472149&id=116132035111903": nil,
		"https://www.facebook.com/groups/1024490957622648/permalink/1396382447100162/":    nil,
		"https://www.facebook.com/reel/1195289147628387":                                  nil,
		"https://old.reddit.com/r/redgifs/comments/gfvw9v/x/":                             nil,
		"https://www.reddit.com/gallery/hrrh23":                                           nil,
		"https://www.reddit.com/user/a/s/w4yAMbtOYm":                                      nil,
		"https://i.redd.it/upjtjcx2npzz.jpg":                                              nil,
		"https://www.pinterest.ca/pin/441282463481903715/":                                nil,
		"https://jp.pinterest.com/pin/851532242064221228/":                                nil,
		"https://www.pinterest.co.uk/hextra7519/based-animals/":                           nil,
		"https://soundcloud.com/jaimemf/youtube-dl-test-video-a-y-baw/s-8Pjrp":            nil,
		"https://relapsealumni.bandcamp.com/track/hail-to-fire":                           nil,
		"https://www.mixcloud.com/dholbach/cryptkeeper/":                                  nil,
		"https://www.youtube.com/embed/live_stream?channel=UC2":                           ErrLive,
		"https://pinterest.evil.example/pin/1":                                            ErrNoResolver,
		"https://example.com/video.mp4":                                                   ErrNoResolver,
		"https://vt.tiktok.com/ZSabc/":                                                    nil,
		"https://www.tiktok.com/t/ZSabc/":                                                 nil,
		"https://www.tiktok.com/@someone/video/7300000000000000":                          nil,
		"https://www.tiktok.com/@live/photo/7300000000000000":                             nil,
		"https://www.youtube.com/live/dQw4w9WgXcQ":                                        nil,
		"https://youtu.be/dQw4w9WgXcQ":                                                    nil,
		"https://www.youtube.com/watch?v=dQw4w9WgXcQ":                                     nil,
		"https://www.instagram.com/reel/abc/":                                             nil,
		"https://www.instagram.com/someone/reel/abc/":                                     nil,
		"https://x.com/someone/status/1":                                                  nil,
		"https://www.threads.net/@someone/post/abc":                                       nil,
		"https://www.facebook.com/watch/?v=1":                                             nil,
		"https://www.facebook.com/photo.php?fbid=1":                                       nil,
		"https://soundcloud.com/artist/track":                                             nil,
	} {
		if err := CheckLink(raw); !errors.Is(err, want) || (want == nil && err != nil) {
			t.Errorf("CheckLink(%s) = %v, want %v", raw, err, want)
		}
	}
	if IsRetryableError(ErrLive) {
		t.Error("a live stream must not be retried on another resolver")
	}
	for raw, want := range map[string]error{
		"https://www.tiktok.com/?_r=1":            ErrDeadLink,
		"https://www.pinterest.com":               ErrDeadLink,
		"https://www.tiktok.com/@someone/live":    ErrLive,
		"https://www.tiktok.com/@someone/video/7": nil,
	} {
		if err := CheckExpanded(raw); !errors.Is(err, want) || (want == nil && err != nil) {
			t.Errorf("CheckExpanded(%s) = %v, want %v", raw, err, want)
		}
	}
}

// Facebook and Instagram may answer a share link with a sign-in page; the
// original link must stay, not be refused as "not a post".
func TestShareLinkKeepsOriginalAtLoginWall(t *testing.T) {
	client := &http.Client{Transport: targetTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusFound, Body: http.NoBody, Request: r,
			Header: http.Header{"Location": {"https://www.facebook.com/login/?next=x"}}}, nil
	})}
	const share = "https://www.facebook.com/share/r/abc/"
	got, err := resolveTargetWithLookup(context.Background(), client, publicTargetLookup, share)
	if err != nil || got.URL != share {
		t.Fatalf("target = %q, %v", got.URL, err)
	}
}
