package commands

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// .dl takes every supported platform: a link with its own command runs that
// command's handler and price, not yt-dlp.
func TestGenericDownloadCoversPlatformsWithTheirOwnCommand(t *testing.T) {
	for link, want := range map[string]string{
		"https://open.spotify.com/track/x":              "spotify",
		"https://www.mediafire.com/file/x/a.zip/file":   "mediafire",
		"https://github.com/golang/go":                  "gitclone",
		"https://youtu.be/dQw4w9WgXcQ":                  "",
		"https://www.tiktok.com/@a/video/7300000000000": "",
	} {
		if got := customDownloadCommand(link + " mp3"); got != want {
			t.Errorf("customDownloadCommand(%s) = %q, want %q", link, got, want)
		}
	}
	d := extraDeps(t, &fakeMedia{})
	d.RhinAPI = nil
	run := func(env ingest.Envelope) string {
		err := d.anyLinkCmd()(context.Background(), &dispatch.CommandContext{Envelope: env})
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) {
			t.Fatalf("err = %v, want a usage error", err)
		}
		return usage.Message
	}
	typed := ingest.Envelope{Command: "dl", Args: []string{"https://open.spotify.com/track/x"}}
	quoted := ingest.Envelope{Command: "dl", Quoted: &ingest.QuotedMessage{Text: "https://open.spotify.com/track/x"}}
	for _, env := range []ingest.Envelope{typed, quoted} {
		if got := run(env); got != spotifyUnavailableHint {
			t.Errorf("spotify via .dl = %q", got)
		}
	}
}

func TestDownloadRefusesUnusableLinksBeforeAnyWork(t *testing.T) {
	d := extraDeps(t, &fakeMedia{})
	q := download.NewQueue("refuse", 1, 1)
	defer func() { _ = q.CloseContext(context.Background()) }()
	for link, want := range map[string]string{
		"https://www.tiktok.com/@a/live": "live",
		"https://www.instagram.com/a/":   "bukan tautan satu postingan",
		"https://example.com/a.mp4":      "belum bisa gua unduh",
	} {
		err := d.runDownload(context.Background(), &dispatch.CommandContext{Envelope: ingest.Envelope{Command: "dl", Args: []string{link}}},
			q, planVideo, "")
		var usage *dispatch.UsageError
		if !errors.As(err, &usage) || !strings.Contains(usage.Message, want) {
			t.Errorf("%s = %v, want %q", link, err, want)
		}
	}
}

// A host that answers with a download page suits .tourl, but no service can
// read a file from it.
func TestUploadPageIsNeverHandedToAnotherService(t *testing.T) {
	u, _, _ := newTestUtilDeps(t)
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK,
			`{"data":{"url":"https://93.184.216.34/d/abc","fields":{"direct":false}},"meta":{"request_id":"r","provider":"gofile"}}`), nil
	}))
	if res, err := rhinAPIUploadAny(context.Background(), u.deps, []byte("x")); err != nil || !res.IsPage {
		t.Fatalf("page upload = %+v, %v", res, err)
	}
	if res, err := rhinAPIUpload(context.Background(), u.deps, []byte("x")); err == nil {
		t.Fatalf("page passed as a file: %+v", res)
	}
}
