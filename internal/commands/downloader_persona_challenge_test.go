package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

// TestDownloadEngineYouTubeBotChallengeSkipsProxyRetry proves the first yt-dlp
// bot challenge on YouTube goes straight to the API fallback instead of
// repeating the same resolver through the proxy (2026-12-20 production log).
func TestDownloadEngineYouTubeBotChallengeSkipsProxyRetry(t *testing.T) {
	env := &config.Env{
		DownloaderProxy: "socks5://proxy.example:1080",
		XTermAPIURL:     "https://api.example", XTermAPIKey: "key",
	}
	exec := &engineExec{run: func(_ int, _ download.ExecOptions) error {
		return fmt.Errorf("%w: ERROR: [youtube] x: Sign in to confirm you're not a bot", download.ErrAccessChallenge)
	}}
	api := &fakeAPIResolver{t: t, err: errors.New("rhinapi: HTTP 503 (upstream_unavailable)")}
	withFakeAPI(t, api)
	d := engineDeps(t, exec, env, &fakeMedia{}, nil)
	err := d.downloadAndSend(context.Background(), "chat", "m1", "https://www.youtube.com/watch?v=abc", planForCommand("ytmp3"))
	if !errors.Is(err, download.ErrAccessChallenge) {
		t.Fatalf("err = %v, want the challenge cause preserved", err)
	}
	calls := exec.snapshot()
	if len(calls) != 1 {
		t.Fatalf("CLI calls = %d, want 1 (no proxy retry of the same resolver)", len(calls))
	}
	if !calls[0].DisableProxy || calls[0].ProxyURL != "" {
		t.Fatalf("first attempt was not direct: %+v", calls[0])
	}
	if len(api.calls) != 1 || api.calls[0].platform != download.PlatformYouTube {
		t.Fatalf("API calls = %+v, want one straight-to-fallback YouTube resolve", api.calls)
	}
	var note *dispatch.FailureNote
	if !errors.As(err, &note) || note.Note != "situsnya minta verifikasi login nih, coba lagi nanti ya." {
		t.Fatalf("err = %v, want persona challenge FailureNote", err)
	}
	for _, banned := range []string{"HTTP", "yt-dlp", "gallery-dl", "rhinapi", "provider", "detail disembunyikan"} {
		if strings.Contains(strings.ToLower(note.Note), strings.ToLower(banned)) {
			t.Fatalf("note leaked %q: %q", banned, note.Note)
		}
	}
}

// TestDownloaderFailureNoteUsesPersona proves every resolver/API failure class
// reaches the user as the short persona note with no HTTP code, provider name
// or hidden-detail wording, while keeping the typed cause wrapped.
func TestDownloaderFailureNoteUsesPersona(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"rate-limit", fmt.Errorf("%w: HTTP 429", download.ErrRateLimited), personaBusyNote},
		{"unavailable", fmt.Errorf("%w: deleted", download.ErrUnavailable), "medianya ga bisa gua unduh nih, kayaknya udah ilang/private. coba tautan lain ya."},
		{"unsupported", download.ErrUnsupportedURL, "tautannya ga kebaca nih, coba tautan lain ya."},
		{"challenge", fmt.Errorf("%w: Sign in to confirm you're not a bot", download.ErrAccessChallenge), "situsnya minta verifikasi login nih, coba lagi nanti ya."},
		{"api-outage", fmt.Errorf("download: API: %w", &rhinapi.Error{Status: 503, Code: "upstream_unavailable"}), personaOutageNote},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := downloaderFailureNote(tc.err)
			var note *dispatch.FailureNote
			if !errors.As(err, &note) || note.Note != tc.want {
				t.Fatalf("err = %v, want persona note %q", err, tc.want)
			}
			if !errors.Is(err, tc.err) {
				t.Fatalf("typed cause lost: %v", err)
			}
			for _, banned := range []string{"HTTP", "yt-dlp", "gallery-dl", "rhinapi", "provider", "detail disembunyikan"} {
				if strings.Contains(strings.ToLower(note.Note), strings.ToLower(banned)) {
					t.Fatalf("note leaked %q: %q", banned, note.Note)
				}
			}
		})
	}
}
