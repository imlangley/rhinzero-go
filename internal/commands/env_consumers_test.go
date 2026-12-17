package commands

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
)

func TestXTermEnvironmentPriorityIsIndependent(t *testing.T) {
	h := newHarness(t)
	if err := h.cfg.Update(func(c *config.FileConfig) error {
		c.API.Xterm.URL, c.API.Xterm.Key = "https://config.example", "config-key"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.deps.Env = &config.Env{XTermAPIKey: "env-key"}
	u := &utilRegistry{deps: h.deps}
	if base, key, ok := u.xterm(); !ok || base != "https://config.example" || key != "env-key" {
		t.Fatal("env key must not suppress configured URL")
	}
	h.deps.Env.XTermAPIURL = "https://env.example/"
	if base, key, ok := u.xterm(); !ok || base != "https://env.example" || key != "env-key" {
		t.Fatal("env URL/key must override config independently")
	}
	var got *http.Request
	h.deps.RhinAPI = newVoiceRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		got = r
		return voiceMP3Response(r, []byte("ID3fixture")), nil
	})
	v := &voiceCommands{deps: h.deps}
	if _, err := v.client().ElevenLabs(context.Background(), "bella", "fixture", "1"); err != nil {
		t.Fatal(err)
	}
	if got == nil || got.URL.Host != "rhinapi.test:8090" || got.URL.Path != "/v1/ai/tts" ||
		got.URL.Query().Get("key") != "" || got.Header.Get("Authorization") != "Bearer synthetic-rhinapi-key" {
		t.Fatal("voice provider must use injected RhinAPI, not xterm env/config")
	}
}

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
