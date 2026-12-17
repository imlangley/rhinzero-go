package commands

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

func TestRhinAPIDownloaderLocalSuccessSkipsAPI(t *testing.T) {
	var calls int32
	client := newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&calls, 1)
		return nil, errors.New("API must not be called after local success")
	}))
	exec := &engineExec{}
	media := &fakeMedia{}
	d := engineDeps(t, exec, nil, media, nil)
	d.RhinAPI = client
	if err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.youtube.com/watch?v=abc", planVideo); err != nil {
		t.Fatal(err)
	}
	if len(exec.snapshot()) != 1 || atomic.LoadInt32(&calls) != 0 || len(media.videos) != 1 {
		t.Fatalf("local calls=%d API calls=%d videos=%d, want one local and zero API", len(exec.snapshot()), calls, len(media.videos))
	}
}

func TestRhinAPIDownloaderEligibleFailureFallsBackOnce(t *testing.T) {
	for _, tc := range []struct {
		name         string
		raw          string
		wantPlatform string
		wantFormat   string
		wantLocal    int
	}{
		{name: "x maps to twitter", raw: "https://x.com/user/status/1", wantPlatform: "twitter", wantLocal: 2},
		{name: "tiktok existing", raw: "https://www.tiktok.com/@a/video/1", wantPlatform: "tiktok", wantLocal: 2},
		{name: "youtube explicit format", raw: "https://www.youtube.com/watch?v=abc", wantPlatform: "youtube", wantFormat: "mp4", wantLocal: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int32
			var gotPath, gotPlatform, gotFormat, gotURL, gotAuth string
			client := newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				atomic.AddInt32(&calls, 1)
				gotPath = r.URL.Path
				q := r.URL.Query()
				gotPlatform, gotFormat, gotURL = q.Get("platform"), q.Get("format"), q.Get("url")
				gotAuth = r.Header.Get("Authorization")
				// Private media URL stops materialization without any media network.
				body := fmt.Sprintf(`{"data":{"platform":%q,"medias":[{"type":"video","format":"mp4","url":"http://127.0.0.1/private.mp4"}]},"meta":{"provider":"synthetic"}}`, tc.wantPlatform)
				return rhinAPIJSONResponse(r, http.StatusOK, body), nil
			}))
			exec := &engineExec{run: func(int, download.ExecOptions) error {
				return download.ErrNoMedia
			}}
			media := &fakeMedia{}
			d := engineDeps(t, exec, nil, media, nil)
			d.RhinAPI = client
			err := d.downloadAndSend(context.Background(), "chat", "m1", tc.raw, planVideo)
			if !errors.Is(err, download.ErrAPINoMedia) {
				t.Fatalf("err = %v, want API no-media result", err)
			}
			if gotPath != "/v1/download/social" || gotPlatform != tc.wantPlatform ||
				gotURL != tc.raw || gotFormat != tc.wantFormat ||
				gotAuth != "Bearer synthetic-rhinapi-key" {
				t.Fatalf("API request path=%q platform=%q format=%q url=%q auth=%q", gotPath, gotPlatform, gotFormat, gotURL, gotAuth)
			}
			if atomic.LoadInt32(&calls) != 1 || len(exec.snapshot()) != tc.wantLocal {
				t.Fatalf("API calls=%d local calls=%d, want 1/%d", calls, len(exec.snapshot()), tc.wantLocal)
			}
			if len(media.images)+len(media.videos)+len(media.audios) != 0 {
				t.Fatalf("failed API fallback still sent media: images=%d videos=%d audios=%d", len(media.images), len(media.videos), len(media.audios))
			}
		})
	}
}

func TestRhinAPIDownloaderUnconfiguredNilClientSkipsAPI(t *testing.T) {
	exec := &engineExec{run: func(int, download.ExecOptions) error {
		return download.ErrNoMedia
	}}
	media := &fakeMedia{}
	d := engineDeps(t, exec, engineAPIEnv(), media, nil)
	d.RhinAPI = nil
	err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.tiktok.com/@a/video/1", planVideo)
	if !errors.Is(err, download.ErrAPINoEndpoint) || !errors.Is(err, rhinapi.ErrNotConfigured) {
		t.Fatalf("err = %v, want ErrAPINoEndpoint + rhinapi.ErrNotConfigured", err)
	}
	if len(exec.snapshot()) != 2 || len(media.images)+len(media.videos)+len(media.audios) != 0 {
		t.Fatalf("local calls=%d sent media with unconfigured client", len(exec.snapshot()))
	}
}

func TestRhinAPIDownloaderCancelNoReplay(t *testing.T) {
	started := make(chan struct{}, 1)
	var calls int32
	client := newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&calls, 1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	}))
	exec := &engineExec{run: func(int, download.ExecOptions) error {
		return download.ErrNoMedia
	}}
	media := &fakeMedia{}
	d := engineDeps(t, exec, nil, media, nil)
	d.RhinAPI = client
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()
	err := d.downloadAndSend(ctx, "chat", "m1", "https://www.tiktok.com/@a/video/1", planVideo)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if atomic.LoadInt32(&calls) != 1 || len(exec.snapshot()) != 2 ||
		len(media.images)+len(media.videos)+len(media.audios) != 0 {
		t.Fatalf("API calls=%d local calls=%d sent media after cancel", calls, len(exec.snapshot()))
	}
}
