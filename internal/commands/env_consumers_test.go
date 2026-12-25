package commands

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
)

func TestDownloaderEnvironmentCookieAndProxyConsumers(t *testing.T) {
	fake := withFakeExec(t)
	// Header-only fixture: this test proves cookie/proxy wiring, not probing.
	withFakePrepareVideo(t, func(_ context.Context, in, _ string) (bool, string, error) {
		return true, in, nil
	})
	deps, _, _ := newGroupTestDeps(t)
	deps.Media = &fakeMedia{}
	// Overrides must exist on disk: v1 checks existsSync, so a configured but
	// missing jar falls back to the generic files instead of being passed to
	// --cookies and failing every download.
	cookieDir := t.TempDir()
	ytdlpJar := filepath.Join(cookieDir, "ytdlp.txt")
	galleryJar := filepath.Join(cookieDir, "gallery.txt")
	for _, jar := range []string{ytdlpJar, galleryJar} {
		if err := os.WriteFile(jar, []byte("# Netscape HTTP Cookie File\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	deps.Env = &config.Env{YTDLPCookies: ytdlpJar, GalleryDLCookies: galleryJar, DownloaderProxy: "socks5://proxy.example:1080", GalleryDLBinary: "custom-gallery"}
	for _, tc := range []struct {
		plan downloadPlan
		want string
	}{{planVideo, deps.Env.YTDLPCookies}, {planImage, deps.Env.GalleryDLCookies}} {
		raw := "https://www.youtube.com/watch?v=fixture"
		if tc.plan.kind == dlImage {
			raw = "https://www.pinterest.com/pin/fixture"
		}
		// The first direct attempt fails, so the one recovery proves both the
		// configured proxy and the private cookie copy reach the runner.
		fake.failNext = 1
		if err := deps.downloadAndSend(context.Background(), userJID, "fixture", raw, tc.plan); err != nil {
			t.Fatal(err)
		}
		abs, err := filepath.Abs(tc.want)
		if err != nil {
			t.Fatal(err)
		}
		cookies := argValue(fake.lastArgs(), "--cookies")
		if cookies == "" || cookies == abs || !strings.HasPrefix(filepath.Base(cookies), ".rhin-cookies-") {
			t.Fatalf("cookies arg = %q, want a private copy of %q", cookies, abs)
		}
		if argValue(fake.lastArgs(), "--proxy") != deps.Env.DownloaderProxy {
			t.Fatal("downloader recovery ignored the configured proxy")
		}
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.bins) != 4 || fake.bins[3] != deps.Env.GalleryDLBinary {
		t.Fatal("gallery downloader ignored the configured binary")
	}
}
