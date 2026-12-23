package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/download"
)

// engineExec scripts one CLI call at a time and fabricates a real output file
// inside the attempt dir, so the production runners and their copy/collect
// paths run without a binary, network or provider.
type engineExec struct {
	mu     sync.Mutex
	calls  []download.ExecOptions
	stderr string // returned with a failed call, like a real CLI
	run    func(call int, opts download.ExecOptions) error
}

func (e *engineExec) Run(ctx context.Context, opts download.ExecOptions) (string, string, error) {
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	e.mu.Lock()
	call := len(e.calls)
	e.calls = append(e.calls, opts)
	stderr := e.stderr
	e.mu.Unlock()
	if e.run != nil {
		if err := e.run(call, opts); err != nil {
			return "", stderr, err
		}
	}
	if hasArg(opts.Args, "--filename") {
		return "", "", writeEngineGallery(opts.Dir)
	}
	return writeEngineVideo(opts.Dir)
}

func (e *engineExec) snapshot() []download.ExecOptions {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]download.ExecOptions{}, e.calls...)
}

func writeEngineVideo(dir string) (string, string, error) {
	path := filepath.Join(dir, "video.mp4")
	payload := append([]byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, []byte("video-bytes")...)
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		return "", "", err
	}
	return "__RHIN_YTDLP_FILE__:" + path + "\n", "", nil
}

func writeEngineGallery(dir string) error {
	for _, name := range []string{"item_1.png", "item_2.png"} {
		var buf bytes.Buffer
		if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func engineDeps(t *testing.T, exec download.ExecRunner, env *config.Env, media MediaMessenger, logger *slog.Logger) *Deps {
	t.Helper()
	withPassthroughPrepare(t)
	d := &Deps{
		Media: media, TempDir: t.TempDir(), Env: env,
		DownloadExec: exec, Logger: logger,
	}
	d.ResolveDownloadTarget = func(_ context.Context, raw string) (download.Target, error) {
		plan := download.PlanForURL(raw)
		return download.Target{URL: raw, Gallery: plan.Primary == download.ResolverGalleryDL, Plan: plan}, nil
	}
	return d
}

func engineAPIEnv() *config.Env {
	return &config.Env{XTermAPIURL: "https://api.example", XTermAPIKey: "key"}
}

func withDownloadCookieDir(t *testing.T, dir string) {
	t.Helper()
	prev := downloadCookieDir
	downloadCookieDir = dir
	t.Cleanup(func() { downloadCookieDir = prev })
}

func TestDownloadEngineSingleAttemptNoRetry(t *testing.T) {
	exec := &engineExec{}
	media := &fakeMedia{}
	d := engineDeps(t, exec, nil, media, nil)
	if err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.youtube.com/watch?v=abc", planVideo); err != nil {
		t.Fatal(err)
	}
	calls := exec.snapshot()
	if len(calls) != 1 {
		t.Fatalf("CLI calls = %d, want one", len(calls))
	}
	if !calls[0].DisableProxy || calls[0].ProxyURL != "" {
		t.Fatalf("initial attempt was not direct: %+v", calls[0])
	}
	if got := argValue(calls[0].Args, "--retries"); got != "0" {
		t.Fatalf("--retries = %q, want 0", got)
	}
	if got := argValue(calls[0].Args, "--fragment-retries"); got != "0" {
		t.Fatalf("--fragment-retries = %q, want 0", got)
	}
	if hasArg(calls[0].Args, "--cookies") {
		t.Fatal("anonymous attempt still attached cookies")
	}
	if len(media.videos) != 1 || len(media.audios) != 0 {
		t.Fatalf("sends = %d video / %d audio, want one video", len(media.videos), len(media.audios))
	}
}

func TestDownloadEngineProxyRecoveryOnce(t *testing.T) {
	env := &config.Env{DownloaderProxy: "socks5://proxy.example:1080"}
	exec := &engineExec{run: func(call int, _ download.ExecOptions) error {
		if call == 0 {
			return download.ErrSubprocessFailed
		}
		return nil
	}}
	media := &fakeMedia{}
	d := engineDeps(t, exec, env, media, nil)
	if err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.youtube.com/watch?v=abc", planVideo); err != nil {
		t.Fatal(err)
	}
	calls := exec.snapshot()
	if len(calls) != 2 {
		t.Fatalf("CLI calls = %d, want two (one recovery)", len(calls))
	}
	if !calls[0].DisableProxy || calls[1].DisableProxy || calls[1].ProxyURL != env.DownloaderProxy {
		t.Fatalf("recovery modes = %+v / %+v", calls[0], calls[1])
	}
	if len(media.videos) != 1 {
		t.Fatalf("videos sent = %d, want one", len(media.videos))
	}
}

func TestDownloadEngineChallengeTogglesCookies(t *testing.T) {
	jar := filepath.Join(t.TempDir(), "tiktok.txt")
	if err := os.WriteFile(jar, []byte("# Netscape HTTP Cookie File\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := &config.Env{YTDLPCookies: jar}
	exec := &engineExec{run: func(call int, _ download.ExecOptions) error {
		if call == 0 {
			return download.ErrAccessChallenge
		}
		return nil
	}}
	d := engineDeps(t, exec, env, &fakeMedia{}, nil)
	if err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.tiktok.com/@a/video/1", planVideo); err != nil {
		t.Fatal(err)
	}
	calls := exec.snapshot()
	if len(calls) != 2 {
		t.Fatalf("CLI calls = %d, want two", len(calls))
	}
	if argValue(calls[0].Args, "--cookies") == "" {
		t.Fatal("initial attempt ignored the explicit jar")
	}
	if hasArg(calls[1].Args, "--cookies") {
		t.Fatal("challenge recovery did not toggle cookies off")
	}
}

func TestDownloadEngineFacebookPostStartsGalleryAndUsesJar(t *testing.T) {
	dir := t.TempDir()
	jar := filepath.Join(dir, "facebook-cookies.txt")
	if err := os.WriteFile(jar, []byte("# Netscape HTTP Cookie File\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	withDownloadCookieDir(t, dir)
	exec := &engineExec{run: func(call int, _ download.ExecOptions) error {
		if call == 0 {
			return download.ErrAccessChallenge
		}
		return nil
	}}
	media := &fakeMedia{}
	d := engineDeps(t, exec, nil, media, nil)
	if err := d.downloadAndSend(context.Background(), "chat", "m1",
		"https://www.facebook.com/groups/fixture/posts/42/", planImage); err != nil {
		t.Fatal(err)
	}
	calls := exec.snapshot()
	if len(calls) != 2 {
		t.Fatalf("CLI calls = %d, want two (gallery then jar recovery)", len(calls))
	}
	for i, call := range calls {
		if !hasArg(call.Args, "--filename") {
			t.Fatalf("call %d was not gallery-dl: %v", i, call.Args)
		}
	}
	if hasArg(calls[0].Args, "--cookies") {
		t.Fatal("Facebook post started with a jar despite the anonymous policy")
	}
	if argValue(calls[1].Args, "--cookies") == "" {
		t.Fatal("challenge recovery did not attach the Facebook jar")
	}
	if len(media.images) != 2 {
		t.Fatalf("images sent = %d, want 2", len(media.images))
	}
}

func TestDownloadEngineChallengeCachedProxyFallsBackDirect(t *testing.T) {
	raw := "https://www.youtube.com/watch?v=abc"
	env := &config.Env{DownloaderProxy: "socks5://proxy.example:1080"}
	exec := &engineExec{run: func(call int, _ download.ExecOptions) error {
		if call == 0 {
			return download.ErrAccessChallenge
		}
		return nil
	}}
	d := engineDeps(t, exec, env, &fakeMedia{}, nil)
	e := d.newDownloadEngine(t.TempDir(), raw, "m1", download.PlanForURL(raw), planVideo, download.PlatformYouTube)
	d.downloadModeCache().put(e.cacheKey(download.ResolverYTDLP), downloadModeEntry{proxy: true})

	if err := d.downloadAndSend(context.Background(), "chat", "m1", raw, planVideo); err != nil {
		t.Fatal(err)
	}
	calls := exec.snapshot()
	if len(calls) != 2 {
		t.Fatalf("CLI calls = %d, want two", len(calls))
	}
	if calls[0].DisableProxy || calls[0].ProxyURL != env.DownloaderProxy {
		t.Fatalf("cached attempt was not proxied: %+v", calls[0])
	}
	if !calls[1].DisableProxy || calls[1].ProxyURL != "" {
		t.Fatalf("challenge recovery was not direct: %+v", calls[1])
	}
}

func TestDownloadEngineUnsupportedSwitchesResolver(t *testing.T) {
	exec := &engineExec{run: func(call int, _ download.ExecOptions) error {
		if call == 0 {
			return download.ErrUnsupportedURL
		}
		return nil
	}}
	media := &fakeMedia{}
	d := engineDeps(t, exec, nil, media, nil)
	if err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.tiktok.com/@a/video/1", planVideo); err != nil {
		t.Fatal(err)
	}
	calls := exec.snapshot()
	if len(calls) != 2 {
		t.Fatalf("CLI calls = %d, want two", len(calls))
	}
	if calls[0].Binary != download.YTDLPBinary || calls[1].Binary != download.GalleryDLBinary {
		t.Fatalf("resolver switch = %q -> %q", calls[0].Binary, calls[1].Binary)
	}
	if len(media.images) != 2 || len(media.videos) != 0 {
		t.Fatalf("gallery fallback sent %d images / %d videos, want 2/0", len(media.images), len(media.videos))
	}
}

func TestDownloadEngineTwoLocalThenOneAPI(t *testing.T) {
	env := engineAPIEnv()
	exec := &engineExec{run: func(_ int, _ download.ExecOptions) error {
		return download.ErrNoMedia
	}}
	api := &fakeAPIResolver{t: t, result: apiResult(
		download.MediaMetadata{Title: "API"},
		download.APIItem{Mode: download.ModeImage},
	)}
	withFakeAPI(t, api)
	media := &fakeMedia{}
	d := engineDeps(t, exec, env, media, nil)
	if err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.tiktok.com/@a/video/1", planVideo); err != nil {
		t.Fatal(err)
	}
	calls := exec.snapshot()
	if len(calls) != 2 {
		t.Fatalf("CLI calls = %d, want two local attempts", len(calls))
	}
	if len(api.calls) != 1 || api.calls[0].platform != download.PlatformTikTok {
		t.Fatalf("API calls = %+v, want one TikTok resolve", api.calls)
	}
	if len(media.images) != 1 || len(media.videos) != 0 {
		t.Fatalf("API result sends = %d images / %d videos", len(media.images), len(media.videos))
	}
	if got := d.downloadModeCache().size(); got != 0 {
		t.Fatalf("API success populated the recovery cache (%d entries)", got)
	}
}

func TestDownloadEngineTimeoutSkipsLocalRecoveryUsesAPI(t *testing.T) {
	exec := &engineExec{run: func(_ int, _ download.ExecOptions) error {
		return download.ErrTimeout
	}}
	api := &fakeAPIResolver{t: t, result: apiResult(
		download.MediaMetadata{Title: "API"},
		download.APIItem{Mode: download.ModeImage},
	)}
	withFakeAPI(t, api)
	media := &fakeMedia{}
	d := engineDeps(t, exec, engineAPIEnv(), media, nil)
	if err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.youtube.com/watch?v=abc", planVideo); err != nil {
		t.Fatal(err)
	}
	if len(exec.snapshot()) != 1 {
		t.Fatalf("CLI calls = %d, want one (timeout skips local recovery)", len(exec.snapshot()))
	}
	if len(api.calls) != 1 || len(media.images) != 1 {
		t.Fatalf("API calls = %d images = %d, want one each", len(api.calls), len(media.images))
	}
}

func TestDownloadEnginePermanentFailureStops(t *testing.T) {
	for _, cause := range []error{
		download.ErrUnavailable, download.ErrRateLimited,
		download.ErrFileTooLarge, download.ErrOutputTruncated,
	} {
		t.Run(coarseCause(cause), func(t *testing.T) {
			exec := &engineExec{run: func(_ int, _ download.ExecOptions) error { return cause }}
			api := &fakeAPIResolver{t: t}
			withFakeAPI(t, api)
			media := &fakeMedia{}
			d := engineDeps(t, exec, engineAPIEnv(), media, nil)
			err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.youtube.com/watch?v=abc", planVideo)
			if !errors.Is(err, cause) || len(exec.snapshot()) != 1 || len(api.calls) != 0 {
				t.Fatalf("cause=%v err=%v local=%d API=%d", cause, err, len(exec.snapshot()), len(api.calls))
			}
			if len(media.videos)+len(media.images) != 0 {
				t.Fatal("permanent failure still sent media")
			}
		})
	}
}

func TestDownloadEngineSendFailureDoesNotFallback(t *testing.T) {
	boom := errors.New("send failed")
	exec := &engineExec{}
	api := &fakeAPIResolver{t: t}
	withFakeAPI(t, api)
	media := &fakeMedia{sendErr: boom}
	d := engineDeps(t, exec, engineAPIEnv(), media, nil)
	err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.youtube.com/watch?v=abc", planVideo)
	if !errors.Is(err, boom) || len(exec.snapshot()) != 1 || len(api.calls) != 0 {
		t.Fatalf("err=%v local=%d API=%d, want the send cause and no fallback", err, len(exec.snapshot()), len(api.calls))
	}
	if got := d.downloadModeCache().size(); got != 0 {
		t.Fatalf("send failure populated the recovery cache (%d entries)", got)
	}
}

func TestDownloadEngineSendFailureDoesNotLearnRecovery(t *testing.T) {
	boom := errors.New("send failed")
	env := &config.Env{DownloaderProxy: "socks5://proxy.example:1080"}
	exec := &engineExec{run: func(call int, _ download.ExecOptions) error {
		if call == 0 {
			return download.ErrSubprocessFailed
		}
		return nil
	}}
	d := engineDeps(t, exec, env, &fakeMedia{sendErr: boom}, nil)
	err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.youtube.com/watch?v=abc", planVideo)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the send cause", err)
	}
	if got := d.downloadModeCache().size(); got != 0 {
		t.Fatalf("failed send learned a recovery mode (%d entries)", got)
	}
}

func TestDownloadEngineFreshAttemptDirs(t *testing.T) {
	env := &config.Env{DownloaderProxy: "socks5://proxy.example:1080"}
	staleSeen := false
	exec := &engineExec{run: func(call int, opts download.ExecOptions) error {
		if call == 0 {
			if err := os.WriteFile(filepath.Join(opts.Dir, "stale.mp4"), []byte("stale"), 0o600); err != nil {
				return err
			}
			return download.ErrSubprocessFailed
		}
		if _, err := os.Stat(filepath.Join(opts.Dir, "stale.mp4")); err == nil {
			staleSeen = true
		}
		return nil
	}}
	d := engineDeps(t, exec, env, &fakeMedia{}, nil)
	if err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.youtube.com/watch?v=abc", planVideo); err != nil {
		t.Fatal(err)
	}
	calls := exec.snapshot()
	if len(calls) != 2 || calls[0].Dir == calls[1].Dir {
		t.Fatalf("attempt dirs = %q / %q, want two fresh dirs", calls[0].Dir, calls[1].Dir)
	}
	if staleSeen {
		t.Fatal("second attempt saw the first attempt's stale file")
	}
}

func TestDownloadEngineCacheHitStartsWinningMode(t *testing.T) {
	env := &config.Env{DownloaderProxy: "socks5://proxy.example:1080"}
	exec := &engineExec{run: func(call int, _ download.ExecOptions) error {
		if call == 0 {
			return download.ErrSubprocessFailed
		}
		return nil
	}}
	d := engineDeps(t, exec, env, &fakeMedia{}, nil)
	raw := "https://www.youtube.com/watch?v=abc"
	if err := d.downloadAndSend(context.Background(), "chat", "m1", raw, planVideo); err != nil {
		t.Fatal(err)
	}
	if err := d.downloadAndSend(context.Background(), "chat", "m1", raw, planVideo); err != nil {
		t.Fatal(err)
	}
	calls := exec.snapshot()
	if len(calls) != 3 {
		t.Fatalf("CLI calls = %d, want 3 (two to learn, one cached hit)", len(calls))
	}
	if calls[2].DisableProxy || calls[2].ProxyURL != env.DownloaderProxy {
		t.Fatalf("cache hit did not start with the winning proxy mode: %+v", calls[2])
	}
}

func TestDownloadEngineCacheHitAndInvalidate(t *testing.T) {
	env := &config.Env{DownloaderProxy: "socks5://proxy.example:1080"}
	exec := &engineExec{run: func(call int, _ download.ExecOptions) error {
		switch call {
		case 0, 2:
			return download.ErrSubprocessFailed
		default:
			return nil
		}
	}}
	d := engineDeps(t, exec, env, &fakeMedia{}, nil)
	raw := "https://www.youtube.com/watch?v=abc"
	if err := d.downloadAndSend(context.Background(), "chat", "m1", raw, planVideo); err != nil {
		t.Fatal(err)
	}
	if got := d.downloadModeCache().size(); got != 1 {
		t.Fatalf("cache size after recovery = %d, want 1", got)
	}
	// A cached proxy attempt fails: it must be invalidated and fall back to
	// direct for this request, not retried as the same cached mode.
	if err := d.downloadAndSend(context.Background(), "chat", "m1", raw, planVideo); err != nil {
		t.Fatal(err)
	}
	if got := d.downloadModeCache().size(); got != 0 {
		t.Fatalf("failed cached mode left %d entries", got)
	}
	if err := d.downloadAndSend(context.Background(), "chat", "m1", raw, planVideo); err != nil {
		t.Fatal(err)
	}
	calls := exec.snapshot()
	if len(calls) != 5 {
		t.Fatalf("CLI calls = %d, want 5", len(calls))
	}
	if calls[1].DisableProxy || calls[2].DisableProxy || !calls[3].DisableProxy || !calls[4].DisableProxy {
		t.Fatalf("cache/recovery transport order = %v/%v/%v/%v", calls[1].DisableProxy, calls[2].DisableProxy, calls[3].DisableProxy, calls[4].DisableProxy)
	}
}

func TestDownloadEngineCacheNoCrossResolver(t *testing.T) {
	env := &config.Env{DownloaderProxy: "socks5://proxy.example:1080"}
	exec := &engineExec{run: func(call int, _ download.ExecOptions) error {
		if call == 0 {
			return download.ErrSubprocessFailed
		}
		return nil
	}}
	d := engineDeps(t, exec, env, &fakeMedia{}, nil)
	if err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.youtube.com/watch?v=abc", planVideo); err != nil {
		t.Fatal(err)
	}
	if err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.pinterest.com/pin/1", planImage); err != nil {
		t.Fatal(err)
	}
	calls := exec.snapshot()
	if len(calls) != 3 {
		t.Fatalf("CLI calls = %d, want 3", len(calls))
	}
	if !calls[2].DisableProxy || calls[2].ProxyURL != "" || calls[2].Binary != download.GalleryDLBinary {
		t.Fatalf("gallery request inherited the yt recovery mode: %+v", calls[2])
	}
}

func TestDownloadEngineNoCacheForPartial(t *testing.T) {
	raw := "https://www.youtube.com/watch?v=abc"
	d := engineDeps(t, &engineExec{}, &config.Env{DownloaderProxy: "socks5://proxy.example:1080"}, &fakeMedia{}, nil)
	e := d.newDownloadEngine(t.TempDir(), raw, "m1", download.PlanForURL(raw), planVideo, download.PlatformYouTube)
	mode := downloadMode{resolver: download.ResolverYTDLP, proxy: true}
	if e.canCache(mode, downloadResolution{galleryRunErr: errMediaPartial}) {
		t.Fatal("partial result was eligible for recovery-mode learning")
	}
	if !e.canCache(mode, downloadResolution{}) {
		t.Fatal("complete same-resolver recovery was not cacheable")
	}
}

func TestDownloadEngineScopedAndExplicitCookies(t *testing.T) {
	t.Run("explicit wins on YouTube and is copied", func(t *testing.T) {
		master := filepath.Join(t.TempDir(), "master.txt")
		content := []byte("# Netscape HTTP Cookie File\n")
		if err := os.WriteFile(master, content, 0o600); err != nil {
			t.Fatal(err)
		}
		var copied string
		var copiedData []byte
		exec := &engineExec{run: func(_ int, opts download.ExecOptions) error {
			copied = argValue(opts.Args, "--cookies")
			copiedData, _ = os.ReadFile(copied)
			return nil
		}}
		d := engineDeps(t, exec, &config.Env{YTDLPCookies: master}, &fakeMedia{}, nil)
		if err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.youtube.com/watch?v=abc", planVideo); err != nil {
			t.Fatal(err)
		}
		opts := exec.snapshot()[0]
		if copied == "" || copied == master {
			t.Fatalf("explicit jar was not copied: %+v", opts)
		}
		if !filepath.IsAbs(copied) || !strings.HasPrefix(filepath.Base(copied), ".rhin-cookies-") {
			t.Fatalf("cookie arg %q is not a private copy", copied)
		}
		if !bytes.Equal(copiedData, content) {
			t.Fatalf("copied jar = %q, want %q", copiedData, content)
		}
	})

	t.Run("scoped TikTok jar is used initially", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "tiktok-cookies.txt"), []byte("# jar\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		withDownloadCookieDir(t, dir)
		exec := &engineExec{}
		d := engineDeps(t, exec, nil, &fakeMedia{}, nil)
		if err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.tiktok.com/@a/video/1", planVideo); err != nil {
			t.Fatal(err)
		}
		if opts := exec.snapshot()[0]; argValue(opts.Args, "--cookies") == "" {
			t.Fatal("TikTok did not start with its scoped jar")
		}
	})

	t.Run("YouTube scoped jar stays off initially", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "youtube-cookies.txt"), []byte("# jar\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		withDownloadCookieDir(t, dir)
		exec := &engineExec{}
		d := engineDeps(t, exec, nil, &fakeMedia{}, nil)
		if err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.youtube.com/watch?v=abc", planVideo); err != nil {
			t.Fatal(err)
		}
		if opts := exec.snapshot()[0]; hasArg(opts.Args, "--cookies") {
			t.Fatal("YouTube started with an IP-bound jar")
		}
	})

	t.Run("explicit jar is not cached away", func(t *testing.T) {
		master := filepath.Join(t.TempDir(), "master.txt")
		if err := os.WriteFile(master, []byte("# jar\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		exec := &engineExec{run: func(call int, _ download.ExecOptions) error {
			if call == 0 {
				return download.ErrAccessChallenge
			}
			return nil
		}}
		d := engineDeps(t, exec, &config.Env{YTDLPCookies: master}, &fakeMedia{}, nil)
		raw := "https://www.youtube.com/watch?v=abc"
		if err := d.downloadAndSend(context.Background(), "chat", "m1", raw, planVideo); err != nil {
			t.Fatal(err)
		}
		if got := d.downloadModeCache().size(); got != 0 {
			t.Fatalf("cookie-off recovery was cached over an explicit jar (%d)", got)
		}
		if err := d.downloadAndSend(context.Background(), "chat", "m1", raw, planVideo); err != nil {
			t.Fatal(err)
		}
		if opts := exec.snapshot()[2]; argValue(opts.Args, "--cookies") == "" {
			t.Fatal("second request did not honor the explicit jar")
		}
	})
}

func TestDownloadEnginePrivacyLogFields(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	raw := "https://x.com/some-user/status/1?token=supersecret"
	env := &config.Env{DownloaderProxy: "socks5://secret-proxy:1080"}
	exec := &engineExec{run: func(_ int, _ download.ExecOptions) error {
		return fmt.Errorf("%w: %s socks5://secret-proxy:1080", download.ErrSubprocessFailed, raw)
	}}
	d := engineDeps(t, exec, env, &fakeMedia{}, logger)
	err := d.downloadAndSend(context.Background(), "chat", "m1", raw, planVideo)
	if !errors.Is(err, download.ErrSubprocessFailed) {
		t.Fatalf("err = %v, want subprocess cause", err)
	}
	logs := buf.String()
	for _, want := range []string{
		`"download_attempt"`, `"msg_id":"m1"`, `"platform":"x"`,
		`"resolver":"yt-dlp"`, `"shape":"video"`, `"cause":"subprocess"`,
		`"attempt":1`, `"attempt":2`, `"items":0`,
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("log missing %s:\n%s", want, logs)
		}
	}
	for _, leak := range []string{"supersecret", "some-user", "secret-proxy", "socks5"} {
		if strings.Contains(logs, leak) {
			t.Fatalf("log leaked %q:\n%s", leak, logs)
		}
	}
}

type engineExitError struct{ code int }

func (e engineExitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }
func (e engineExitError) ExitCode() int { return e.code }

func TestDownloadEngineLogsSanitizedSubprocessDiagnostic(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	exec := &engineExec{
		stderr: "ERROR: Cannot import yt-dlp or youtube-dl\n" +
			"proxy socks5://secret-proxy-user:secret-proxy-pass@10.9.8.7:1080 failed\n" +
			"Cookie: SIDLEAK=abc123\n" +
			"GET https://pin.it/59DX61nT8?token=tok123\n" +
			`open C:\Users\operatorexample\jar.txt: denied` + "\n" +
			"\x1b[31mterminal\x1b[0m\x07",
		run: func(_ int, _ download.ExecOptions) error {
			return fmt.Errorf("%w: %w", download.ErrSubprocessFailed, engineExitError{4})
		},
	}
	env := &config.Env{DownloaderProxy: "socks5://proxy.invalid:1080",
		XTermAPIURL: "http://127.0.0.1:1", XTermAPIKey: "test-only"}
	d := engineDeps(t, exec, env, &fakeMedia{}, logger)
	err := d.downloadAndSend(context.Background(), "chat", "m1", "https://pin.it/59DX61nT8", planVideo)
	if !errors.Is(err, download.ErrSubprocessFailed) {
		t.Fatalf("err = %v, want subprocess cause", err)
	}
	logs := buf.String()
	for _, want := range []string{
		`"download_attempt"`, `"cause":"subprocess"`, `"exit":4`, `"stderr":"`,
		"Cannot import yt-dlp or youtube-dl", "terminal",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("log missing %s:\n%s", want, logs)
		}
	}
	// The custom JSON handler has no redaction ReplaceAttr: the download
	// boundary itself must have removed every secret.
	for _, leak := range []string{
		"secret-proxy-user", "secret-proxy-pass", "10.9.8.7", "proxy.invalid",
		"SIDLEAK", "abc123", "tok123", "operatorexample", "jar.txt",
		"59DX61nT8", "pin.it", "socks5",
	} {
		if strings.Contains(logs, leak) {
			t.Fatalf("log leaked %q:\n%s", leak, logs)
		}
	}
}

func TestDownloadModeCacheTTLAndCap(t *testing.T) {
	c := newDownloadModeCache()
	now := time.Unix(0, 0)
	c.now = func() time.Time { return now }
	c.put("k", downloadModeEntry{proxy: true})
	if _, ok := c.get("k"); !ok {
		t.Fatal("fresh entry missing")
	}
	now = now.Add(downloadModeTTL + time.Second)
	if _, ok := c.get("k"); ok {
		t.Fatal("expired entry still visible")
	}
	for i := 0; i < downloadModeCap+5; i++ {
		c.put(fmt.Sprintf("k%d", i), downloadModeEntry{})
	}
	if c.size() > downloadModeCap {
		t.Fatalf("cache size = %d, cap = %d", c.size(), downloadModeCap)
	}
}

// size is a test/telemetry helper; callers never depend on eviction order.
func (c *downloadModeCache) size() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}
