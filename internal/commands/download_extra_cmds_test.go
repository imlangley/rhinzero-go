package commands

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// ── focused seams ───────────────────────────────────────────────────────────

// withExtraFetch swaps the single SSRF-safe GET seam used for both JSON/HTML
// and the payload, so every case stays offline.
func withExtraFetch(t *testing.T, fn func(ctx context.Context, rawURL string, maxBytes int64, acceptRe *regexp.Regexp) ([]byte, error)) {
	t.Helper()
	prevGet := extraFetchGet
	extraFetchGet = fn
	t.Cleanup(func() { extraFetchGet = prevGet })
}

func withExtraLookPath(t *testing.T, fn func(string) (string, error)) {
	t.Helper()
	prev := extraLookPath
	extraLookPath = fn
	t.Cleanup(func() { extraLookPath = prev })
}

// reactTracked extends captureMessenger with ordered reaction capture; the
// CommandContext's Reply surface is what emits the lifecycle reacts. capture-
// Messenger.React already exists (no-op), so it is overridden to record.
type reactTracked struct {
	*captureMessenger
	reacts []string
}

func (m *reactTracked) React(_ context.Context, _, _, emoji string) error {
	m.reacts = append(m.reacts, emoji)
	return nil
}

func (m *reactTracked) lastReact() string {
	if len(m.reacts) == 0 {
		return ""
	}
	return m.reacts[len(m.reacts)-1]
}

func extraCommandContext(cmd, raw string, args ...string) (*dispatch.CommandContext, *reactTracked) {
	msgr := &reactTracked{captureMessenger: &captureMessenger{}}
	env := ingest.Envelope{
		MessageID: "x-" + cmd, ChatJID: userJID, SenderJID: ownerJID,
		Prefix: ".", Command: cmd, RawArgs: raw, Args: args,
	}
	return &dispatch.CommandContext{Envelope: env, Reply: msgr}, msgr
}

// docReactMedia adds the optional document surface to the process-wide
// fakeMedia so no new media type is introduced.
type docReactMedia struct {
	*fakeMedia
	mu     sync.Mutex
	docs   []sentDoc
	docErr error
}

func (m *docReactMedia) SendDocument(_ context.Context, _, _, fileName, mime string, data []byte) error {
	m.mu.Lock()
	m.docs = append(m.docs, sentDoc{fileName: fileName, mime: mime, data: data})
	err := m.docErr
	m.mu.Unlock()
	return err
}

func (m *docReactMedia) lastDoc() (sentDoc, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.docs) == 0 {
		return sentDoc{}, false
	}
	return m.docs[len(m.docs)-1], true
}

// captionDocMedia records a document whose metadata caption rode on the same
// RAM send (CaptionedDocumentMessenger).
type captionDocMedia struct {
	*docReactMedia
	mu         sync.Mutex
	captions   []sentDocCaption
	captionErr error
}

type sentDocCaption struct {
	fileName string
	mime     string
	caption  string
	size     int64
}

func (m *captionDocMedia) SendDocumentCaption(_ context.Context, _, _, fileName, mime, caption string, data []byte) error {
	m.mu.Lock()
	m.captions = append(m.captions, sentDocCaption{fileName: fileName, mime: mime, caption: caption, size: int64(len(data))})
	err := m.captionErr
	m.mu.Unlock()
	return err
}

func (m *captionDocMedia) lastCaption() (sentDocCaption, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.captions) == 0 {
		return sentDocCaption{}, false
	}
	return m.captions[len(m.captions)-1], true
}

func extraDeps(t *testing.T, media MediaMessenger) *Deps {
	t.Helper()
	deps, _, _ := newGroupTestDeps(t)
	deps.Media = media
	deps.Env = &config.Env{XTermAPIKey: "xterm-key"}
	return deps
}

func wantUsageError(t *testing.T, err error, contains string) {
	t.Helper()
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("err = %v, want *dispatch.UsageError", err)
	}
	if contains != "" && !strings.Contains(strings.ToLower(usage.Message), contains) {
		t.Fatalf("usage message %q missing %q", usage.Message, contains)
	}
}

func countingFetch(t *testing.T, fn func(rawURL string, n int) ([]byte, error)) *int {
	t.Helper()
	n := 0
	withExtraFetch(t, func(ctx context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n++
		return fn(rawURL, n)
	})
	return &n
}

// ── fixtures ────────────────────────────────────────────────────────────────

func mediaFireFixture(link, title string) []byte {
	return []byte(`<div class="dl-btn-label" title="` + title + `"></div>` +
		`<a id="downloadButton" data-scrambled-url="` +
		base64.StdEncoding.EncodeToString([]byte(link)) + `">Download (12.3 MB)</a>`)
}

func validZip(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	f, err := w.Create("repo-main/readme.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// rateLimitedJSON is the shape a provider limiter serves as a 200 body; it must
// never be forwarded as audio.
var rateLimitedJSON = []byte(`{"rate":"limited"}`)

// ── registration ────────────────────────────────────────────────────────────

func TestExtraDownloadRegistrationCoexistsWithRegisterAll(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := RegisterAll(reg, &Deps{}); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	if err := RegisterExtraDownloadCommands(reg, &Deps{}); err == nil {
		t.Fatal("RegisterAll already owns these routes; duplicates must fail")
	}
	router := reg.Freeze()
	for _, name := range []string{
		"mediafire", "mediafiredl",
		"spotify", "spotdl", "spodl", "spdl",
		"gitclone",
		"ytdl", "youtubedl", "youtubedownloader",
		"ytdlpstatus", "ytdlpcek",
	} {
		if _, ok := router.Lookup(name); !ok {
			t.Errorf("%q missing after extra registration", name)
		}
	}
}

// ── cost resolution (v1 featureCosts.js:191-201) ────────────────────────────

func TestExtraDownloadTriggerCosts(t *testing.T) {
	cases := map[string]int{
		"spotify": 4, "spotdl": 4, "spodl": 4, "spdl": 1,
		"mediafire": 4, "mediafiredl": 4,
		"gitclone": 5,
		"ytdl":     5, "youtubedl": 5, "youtubedownloader": 5,
		"ytdlpstatus": 0, "ytdlpcek": 0,
	}
	for trigger, want := range cases {
		if got := credits.CommandCost(trigger); got.Cost != want {
			t.Errorf("CommandCost(%q).Cost = %d, want %d", trigger, got.Cost, want)
		}
	}
}

// ── .mediafire ──────────────────────────────────────────────────────────────

func TestMediaFireScrapeFetchesAndSendsDocument(t *testing.T) {
	media := &docReactMedia{fakeMedia: &fakeMedia{}}
	deps := extraDeps(t, media)
	link := "https://download2392.mediafire.com/abc/file.zip"
	page := mediaFireFixture(link, "paket.zip")

	n := countingFetch(t, func(rawURL string, _ int) ([]byte, error) {
		if strings.Contains(rawURL, "mediafire.com/file") {
			return page, nil
		}
		return []byte("PK\x03\x04fixture"), nil
	})

	cc, msgr := extraCommandContext("mediafire", "", "https://www.mediafire.com/file/abc/x")
	if err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc); err != nil {
		t.Fatalf("mediafire: %v", err)
	}
	if *n != 2 {
		t.Fatalf("fetch calls = %d, want 2", *n)
	}
	if got := msgr.lastReact(); got != download.ReactSuccess {
		t.Fatalf("final reaction = %q, want %q", got, download.ReactSuccess)
	}
	if !slices.Contains(msgr.reacts, download.ReactPending) {
		t.Fatalf("pending reaction missing: %v", msgr.reacts)
	}
	doc, ok := media.lastDoc()
	if !ok || doc.fileName != "paket.zip" || doc.mime != "application/zip" {
		t.Fatalf("doc = %+v ok=%v", doc, ok)
	}
}

func TestMediaFireRejectsUnsafeAndOversized(t *testing.T) {
	media := &docReactMedia{fakeMedia: &fakeMedia{}}
	deps := extraDeps(t, media)
	handler := newExtraDownloader(deps).mediaFireCmd()

	cc, _ := extraCommandContext("mediafire", "", "http://169.254.169.254/latest")
	wantUsageError(t, handler(context.Background(), cc), "mediafire")

	link := "https://download.mediafire.com/big"
	page := []byte(`<a id="downloadButton" data-scrambled-url="` +
		base64.StdEncoding.EncodeToString([]byte(link)) + `">Download (900 MB)</a>`)
	countingFetch(t, func(string, int) ([]byte, error) { return page, nil })
	cc2, msgr2 := extraCommandContext("mediafire", "", "https://www.mediafire.com/file/abc/x")
	err := handler(context.Background(), cc2)
	if !errors.Is(err, download.ErrFileTooLarge) {
		t.Fatalf("err = %v, want ErrFileTooLarge", err)
	}
	if got := msgr2.lastReact(); got != download.ReactError {
		t.Fatalf("oversized reaction = %q, want %q", got, download.ReactError)
	}
}

// A SendDocument failure must surface as a failure and emit ❌, never ✅.
func TestMediaFireDocumentFailureEmitsErrorNotSuccess(t *testing.T) {
	media := &docReactMedia{fakeMedia: &fakeMedia{}, docErr: errors.New("send down")}
	deps := extraDeps(t, media)
	link := "https://download.mediafire.com/ok/file.zip"
	countingFetch(t, func(string, int) ([]byte, error) { return mediaFireFixture(link, "f.zip"), nil })

	cc, msgr := extraCommandContext("mediafire", "", "https://www.mediafire.com/file/abc/x")
	err := newExtraDownloader(deps).mediaFireCmd()(context.Background(), cc)
	if err == nil {
		t.Fatal("send failure must return an error")
	}
	if got := msgr.lastReact(); got != download.ReactError {
		t.Fatalf("reaction = %q, want error", got)
	}
	if slices.Contains(msgr.reacts, download.ReactSuccess) {
		t.Fatalf("success reaction leaked on failure: %v", msgr.reacts)
	}
	if !cc.MediaFailed() {
		t.Fatal("media failure not marked for refund")
	}
}

// ── .spotify ────────────────────────────────────────────────────────────────

func TestSpotifyPrexzyCanonicalAudioShape(t *testing.T) {
	body := canonicalDownloadJSON(t, map[string]any{
		"platform":  "spotify",
		"url":       "https://open.spotify.com/track/x",
		"title":     "Speak To Me - 2011 Remastered Version",
		"thumbnail": "https://i.scdn.co/image/cover",
		"duration":  "65",
		"medias": []any{map[string]any{
			"type": "audio", "format": "mp3", "url": "https://master.dlapi.app/audio.mp3",
		}},
		"fields": map[string]any{
			"platform":  "spotify",
			"title":     "Speak To Me - 2011 Remastered Version",
			"author":    "Pink Floyd",
			"duration":  "65",
			"thumbnail": "https://i.scdn.co/image/cover",
		},
	})
	var env struct {
		Data extraDownloadData `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode canonical spotify: %v", err)
	}
	data := env.Data
	chosen, ok := spotifyCanonicalAudio(data)
	if !ok || chosen.Format != "mp3" || chosen.URL != "https://master.dlapi.app/audio.mp3" {
		t.Fatalf("chosen = %+v ok=%v, want canonical audio/mp3", chosen, ok)
	}
	track := spotifyTrackFromCanonical(data, chosen)
	if track.TrackName != "Speak To Me - 2011 Remastered Version" || !track.TrackDurationKnown || track.TrackDuration != 65 ||
		track.AlbumImageURL != "https://i.scdn.co/image/cover" || track.Format != "mp3" {
		t.Fatalf("track = %+v", track)
	}
	var artistText string
	if err := json.Unmarshal(track.Artists, &artistText); err != nil || artistText != "Pink Floyd" {
		t.Fatalf("artists = %s err=%v", track.Artists, err)
	}
}

func TestSpotifyFetchesInfoAndAudio(t *testing.T) {
	media := &fakeMedia{}
	deps := extraDeps(t, media)
	body := canonicalDownloadJSON(t, map[string]any{
		"platform": "spotify",
		"url":      "https://open.spotify.com/track/x",
		"title":    "Lagu",
		"duration": "125",
		"medias": []any{map[string]any{
			"type": "audio", "format": "mp3", "url": "https://cdn.example/audio.mp3",
		}},
		"fields": map[string]any{
			"title":              "Lagu",
			"author":             "A, B",
			"album_name":         "Album",
			"album_release_date": "2024-01-01",
			"track_popularity":   "77",
			"track_url":          "https://open.spotify.com/track/x",
			"track_duration":     "125",
		},
	})
	apiCalls := setExtraRhinAPIJSON(t, deps, http.StatusOK, body)
	mediaCalls := 0
	withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		mediaCalls++
		if rawURL != "https://cdn.example/audio.mp3" {
			t.Fatalf("media fetch URL = %q", rawURL)
		}
		return []byte("ID3audio-body"), nil
	})

	cc, msgr := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
	if err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc); err != nil {
		t.Fatalf("spotify: %v", err)
	}
	if atomic.LoadInt32(apiCalls) != 1 || mediaCalls != 1 {
		t.Fatalf("API calls=%d media calls=%d, want one each", *apiCalls, mediaCalls)
	}
	if len(media.audios) != 1 || string(media.audios[0]) != "ID3audio-body" {
		t.Fatalf("audio not sent: %v", media.audios)
	}
	if got := msgr.lastReact(); got != download.ReactSuccess {
		t.Fatalf("final reaction = %q, want %q", got, download.ReactSuccess)
	}
	info := msgr.replies[len(msgr.replies)-1]
	// v1 date-fix formula for 125s is 2:05 (not 3:05).
	for _, want := range []string{"Spotify", "Lagu", "A, B", "2:05", "77"} {
		if !strings.Contains(info, want) {
			t.Fatalf("info card missing %q:\n%s", want, info)
		}
	}
}

// The regression that matters: a 200 JSON/HTML body must not be sent as audio,
// and not even the info card may go out.
func TestSpotifyRejectsNonAudioBody(t *testing.T) {
	media := &fakeMedia{}
	deps := extraDeps(t, media)
	body := canonicalDownloadJSON(t, map[string]any{
		"platform": "spotify",
		"title":    "x",
		"medias": []any{map[string]any{
			"type": "audio", "format": "mp3", "url": "https://cdn.example/a.mp3",
		}},
	})
	setExtraRhinAPIJSON(t, deps, http.StatusOK, body)
	withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
		return rateLimitedJSON, nil // limiter payload served as the "audio"
	})

	cc, msgr := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
	err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc)
	if err == nil {
		t.Fatal("non-audio body must fail")
	}
	if len(media.audios) != 0 || len(msgr.replies) != 0 {
		t.Fatalf("non-audio surfaced sends: audio=%d replies=%d", len(media.audios), len(msgr.replies))
	}
	if got := msgr.lastReact(); got != download.ReactError {
		t.Fatalf("reaction = %q, want error", got)
	}
}

// The bounded RhinAPI client must reject an oversized info body before any
// media fetch or send.
func TestSpotifyRejectsOverCapInfoBody(t *testing.T) {
	media := &fakeMedia{}
	deps := extraDeps(t, media)
	apiCalls := setExtraRhinAPIJSON(t, deps, http.StatusOK, make([]byte, maxSpotifyInfoBytes+1))
	withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
		t.Fatal("media fetch must not run after oversized metadata")
		return nil, nil
	})
	cc, _ := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
	err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc)
	requireRhinAPIError(t, err, "response_too_large")
	if atomic.LoadInt32(apiCalls) != 1 || len(media.audios) != 0 {
		t.Fatalf("API calls=%d audios=%d", *apiCalls, len(media.audios))
	}
}

// A media body the reader rejected at cap+1 keeps the typed lower bound
// ReadPayload reported, instead of degrading to a bare "too large" cause.
func TestSpotifyOverCapReaderFailureCarriesSizeHint(t *testing.T) {
	deps := extraDeps(t, &fakeMedia{})
	body := canonicalDownloadJSON(t, map[string]any{
		"platform": "spotify",
		"title":    "x",
		"medias": []any{map[string]any{
			"type": "audio", "format": "mp3", "url": "https://cdn.example/a.mp3",
		}},
	})
	setExtraRhinAPIJSON(t, deps, http.StatusOK, body)
	withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
		return nil, errors.Join(media.ErrPayloadTooLarge,
			media.AtLeast(uint64(media.MaxDownloadBytes)+1, media.MaxDownloadBytes))
	})
	cc, _ := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
	err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc)
	if !errors.Is(err, download.ErrFileTooLarge) {
		t.Fatalf("err = %v, want ErrFileTooLarge", err)
	}
	var size *media.SizeError
	if !errors.As(err, &size) || !size.Minimum || size.Cap != media.MaxDownloadBytes || size.Size != uint64(media.MaxDownloadBytes)+1 {
		t.Fatalf("err = %v, want the preserved minimum size error at the %d-byte cap", err, media.MaxDownloadBytes)
	}
}

func TestSpotifyRejectsBadProviderShapes(t *testing.T) {
	deps := extraDeps(t, &fakeMedia{})
	handler := newExtraDownloader(deps).spotifyCmd()
	cc, _ := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
	withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
		t.Fatal("media fetch must not run for invalid metadata")
		return nil, nil
	})

	setExtraRhinAPIJSON(t, deps, http.StatusOK, []byte("{not json"))
	err := handler(context.Background(), cc)
	if err == nil {
		t.Fatal("malformed provider JSON must fail")
	}
	requireRhinAPIError(t, err, "invalid_response")

	setExtraRhinAPIJSON(t, deps, http.StatusOK, canonicalDownloadJSON(t, map[string]any{
		"platform": "spotify", "title": "x", "medias": []any{},
	}))
	if err := handler(context.Background(), cc); err == nil {
		t.Fatal("missing media must fail")
	}

	setExtraRhinAPIJSON(t, deps, http.StatusOK, canonicalDownloadJSON(t, map[string]any{
		"platform": "spotify",
		"title":    "x",
		"medias": []any{map[string]any{
			"type": "audio", "format": "mp3", "url": "https://user:pass@cdn.example/a.mp3",
		}},
	}))
	if err := handler(context.Background(), cc); !errors.Is(err, download.ErrURLRejected) {
		t.Fatalf("err = %v, want ErrURLRejected", err)
	}
}

func TestSpotifyCanceledContextStopsBeforeFetch(t *testing.T) {
	deps := extraDeps(t, &fakeMedia{})
	apiCalls := setExtraRhinAPITrap(t, deps)
	n := countingFetch(t, func(string, int) ([]byte, error) { return nil, nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cc, _ := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
	err := newExtraDownloader(deps).spotifyCmd()(ctx, cc)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if *n != 0 || atomic.LoadInt32(apiCalls) != 0 {
		t.Fatalf("fetch called %d times API %d times on canceled ctx, want 0", *n, *apiCalls)
	}
}

// Above 16 MiB the original audio ships as one document whose caption is the
// metadata card: no audio stanza, no prefatory text, no duplicate send.
func TestSpotifyLargeAudioShipsOneDocumentWithCaption(t *testing.T) {
	inlineCap := media.MaxInlineImageAudioBytes
	media := &captionDocMedia{docReactMedia: &docReactMedia{fakeMedia: &fakeMedia{}}}
	deps := extraDeps(t, media)
	data := canonicalDownloadJSON(t, map[string]any{
		"platform": "spotify",
		"title":    "Lagu Besar",
		"duration": "125",
		"medias": []any{map[string]any{
			"type": "audio", "format": "mp3", "url": "https://cdn.example/stream",
		}},
		"fields": map[string]any{"title": "Lagu Besar", "author": "A", "track_duration": "125"},
	})
	setExtraRhinAPIJSON(t, deps, http.StatusOK, data)
	big := make([]byte, inlineCap+1)
	copy(big, "ID3")
	withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		if rawURL != "https://cdn.example/stream" {
			t.Fatalf("media fetch URL = %q", rawURL)
		}
		return big, nil
	})

	cc, msgr := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
	if err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc); err != nil {
		t.Fatalf("spotify large: %v", err)
	}
	file, ok := media.lastCaption()
	if !ok {
		t.Fatal("large audio was not sent as a document")
	}
	if file.fileName != "Lagu Besar.mp3" || file.mime != "audio/mpeg" {
		t.Fatalf("doc = %+v, want Lagu Besar.mp3 audio/mpeg", file)
	}
	for _, want := range []string{"Spotify", "Lagu Besar", "2:05"} {
		if !strings.Contains(file.caption, want) {
			t.Fatalf("document caption missing %q:\n%s", want, file.caption)
		}
	}
	if file.size != int64(len(big)) {
		t.Fatalf("document size = %d, want %d", file.size, len(big))
	}
	if len(media.audios) != 0 || len(media.docs) != 0 || len(msgr.replies) != 0 {
		t.Fatalf("duplicate/prefatory sends: audio=%d doc=%d replies=%d", len(media.audios), len(media.docs), len(msgr.replies))
	}
	if got := msgr.lastReact(); got != download.ReactSuccess {
		t.Fatalf("final reaction = %q, want success", got)
	}
}

// A failed document send is final: no second attempt and no success reaction.
func TestSpotifyLargeAudioDocumentFailureNoRetry(t *testing.T) {
	inlineCap := media.MaxInlineImageAudioBytes
	media := &captionDocMedia{
		docReactMedia: &docReactMedia{fakeMedia: &fakeMedia{}},
		captionErr:    errors.New("doc send down"),
	}
	deps := extraDeps(t, media)
	data := canonicalDownloadJSON(t, map[string]any{
		"platform": "spotify",
		"title":    "x",
		"duration": "125",
		"medias": []any{map[string]any{
			"type": "audio", "format": "mp3", "url": "https://cdn.example/a.mp3",
		}},
		"fields": map[string]any{"title": "x", "author": "A", "track_duration": "125"},
	})
	setExtraRhinAPIJSON(t, deps, http.StatusOK, data)
	big := make([]byte, inlineCap+1)
	copy(big, "ID3")
	withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		if rawURL != "https://cdn.example/a.mp3" {
			t.Fatalf("media fetch URL = %q", rawURL)
		}
		return big, nil
	})

	cc, msgr := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
	err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc)
	if err == nil {
		t.Fatal("document send failure must return an error")
	}
	if len(media.captions) != 1 {
		t.Fatalf("document send attempts = %d, want exactly 1", len(media.captions))
	}
	if got := msgr.lastReact(); got != download.ReactError {
		t.Fatalf("reaction = %q, want error", got)
	}
	if slices.Contains(msgr.reacts, download.ReactSuccess) {
		t.Fatalf("success reaction leaked: %v", msgr.reacts)
	}
	if !cc.MediaFailed() {
		t.Fatal("media failure not marked for refund")
	}
}

// A large Ogg body must keep its real container name/MIME, not .mp3.
func TestSpotifyLargeOggShipsDocumentWithOggName(t *testing.T) {
	inlineCap := media.MaxInlineImageAudioBytes
	media := &captionDocMedia{docReactMedia: &docReactMedia{fakeMedia: &fakeMedia{}}}
	deps := extraDeps(t, media)
	data := canonicalDownloadJSON(t, map[string]any{
		"platform": "spotify",
		"title":    "Lagu Ogg",
		"duration": "125",
		"medias": []any{map[string]any{
			"type": "audio", "format": "ogg", "url": "https://cdn.example/stream",
		}},
		"fields": map[string]any{"title": "Lagu Ogg", "author": "A", "track_duration": "125"},
	})
	setExtraRhinAPIJSON(t, deps, http.StatusOK, data)
	big := make([]byte, inlineCap+1)
	copy(big, "OggS")
	withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		if rawURL != "https://cdn.example/stream" {
			t.Fatalf("media fetch URL = %q", rawURL)
		}
		return big, nil
	})

	cc, msgr := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
	if err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc); err != nil {
		t.Fatalf("spotify large ogg: %v", err)
	}
	file, ok := media.lastCaption()
	if !ok {
		t.Fatal("large ogg was not sent as a document")
	}
	if file.fileName != "Lagu Ogg.ogg" || file.mime != "audio/ogg" {
		t.Fatalf("doc = %+v, want Lagu Ogg.ogg audio/ogg", file)
	}
	if !strings.Contains(file.caption, "Spotify") {
		t.Fatalf("document caption missing metadata:\n%s", file.caption)
	}
	if len(media.audios) != 0 || len(msgr.replies) != 0 {
		t.Fatalf("inline/prefatory sends leaked: audio=%d replies=%d", len(media.audios), len(msgr.replies))
	}
}

// A small FLAC body is audio, but WhatsApp's audio sniffer does not accept it:
// it must ship as a captioned document before any info text or SendAudio.
func TestSpotifyUnsupportedSmallAudioShipsDocumentBeforeSend(t *testing.T) {
	media := &captionDocMedia{docReactMedia: &docReactMedia{fakeMedia: &fakeMedia{}}}
	deps := extraDeps(t, media)
	data := canonicalDownloadJSON(t, map[string]any{
		"platform": "spotify",
		"title":    "Lagu Flac",
		"duration": "125",
		"medias": []any{map[string]any{
			"type": "audio", "format": "flac", "url": "https://cdn.example/stream",
		}},
		"fields": map[string]any{"title": "Lagu Flac", "author": "A", "track_duration": "125"},
	})
	setExtraRhinAPIJSON(t, deps, http.StatusOK, data)
	withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		if rawURL != "https://cdn.example/stream" {
			t.Fatalf("media fetch URL = %q", rawURL)
		}
		return []byte("fLaC\x00\x00fixture"), nil
	})

	cc, msgr := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
	if err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc); err != nil {
		t.Fatalf("spotify flac: %v", err)
	}
	file, ok := media.lastCaption()
	if !ok {
		t.Fatal("small flac was not sent as a document")
	}
	if file.fileName != "Lagu Flac.flac" || file.mime != "audio/flac" {
		t.Fatalf("doc = %+v, want Lagu Flac.flac audio/flac", file)
	}
	if !strings.Contains(file.caption, "Spotify") {
		t.Fatalf("document caption missing metadata:\n%s", file.caption)
	}
	if len(media.audios) != 0 || len(msgr.replies) != 0 {
		t.Fatalf("audio/prefatory sends leaked before document: audio=%d replies=%d", len(media.audios), len(msgr.replies))
	}
	if got := msgr.lastReact(); got != download.ReactSuccess {
		t.Fatalf("final reaction = %q, want success", got)
	}
}

// A small generic-brand MP4 that wa cannot validate as audio falls back to a
// document before any info text, carrying the sniffed container metadata.
func TestSpotifySmallUnsupportedMp4ShipsDocumentBeforeSend(t *testing.T) {
	media := &captionDocMedia{docReactMedia: &docReactMedia{fakeMedia: &fakeMedia{}}}
	deps := extraDeps(t, media)
	data := canonicalDownloadJSON(t, map[string]any{
		"platform": "spotify",
		"title":    "Lagu Mp4",
		"duration": "125",
		"medias": []any{map[string]any{
			"type": "audio", "format": "", "url": "https://cdn.example/stream",
		}},
		"fields": map[string]any{"title": "Lagu Mp4", "author": "A", "track_duration": "125"},
	})
	setExtraRhinAPIJSON(t, deps, http.StatusOK, data)
	withExtraFetch(t, func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
		if rawURL != "https://cdn.example/stream" {
			t.Fatalf("media fetch URL = %q", rawURL)
		}
		return []byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, nil
	})

	cc, msgr := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
	if err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc); err != nil {
		t.Fatalf("spotify generic mp4: %v", err)
	}
	file, ok := media.lastCaption()
	if !ok {
		t.Fatal("unvalidated generic mp4 was not sent as a document")
	}
	if file.fileName != "Lagu Mp4.m4a" || file.mime != "audio/mp4" {
		t.Fatalf("doc = %+v, want Lagu Mp4.m4a audio/mp4", file)
	}
	if len(media.audios) != 0 || len(msgr.replies) != 0 {
		t.Fatalf("audio/prefatory sends leaked: audio=%d replies=%d", len(media.audios), len(msgr.replies))
	}
}

// A configured RhinAPI provider failure is a REAL failure (media ratio), never
// a fake no-work usage outcome; the typed *rhinapi.Error cause stays reachable.
func TestSpotifyUnreachableProviderIsRealFailure(t *testing.T) {
	deps := extraDeps(t, &fakeMedia{})
	var apiCalls int32
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(*http.Request) (*http.Response, error) {
		atomic.AddInt32(&apiCalls, 1)
		return nil, errors.New("dial down")
	}))
	withExtraFetch(t, func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
		t.Fatal("media fetch must not run after provider failure")
		return nil, nil
	})
	cc, msgr := extraCommandContext("spotify", "", "https://open.spotify.com/track/x")
	err := newExtraDownloader(deps).spotifyCmd()(context.Background(), cc)
	if err == nil {
		t.Fatal("want provider failure, got nil")
	}
	var ue *dispatch.UsageError
	if errors.As(err, &ue) {
		t.Fatalf("provider failure must be a real error, got UsageError: %v", ue)
	}
	requireRhinAPIError(t, err, "transport_error")
	if atomic.LoadInt32(&apiCalls) != 1 || msgr.lastReact() != download.ReactError {
		t.Fatalf("API calls=%d reaction=%q, want 1/error", apiCalls, msgr.lastReact())
	}
}

// ── .gitclone ───────────────────────────────────────────────────────────────

func TestGitCloneResolvesBranchAndSendsZip(t *testing.T) {
	media := &docReactMedia{fakeMedia: &fakeMedia{}}
	deps := extraDeps(t, media)
	archive := validZip(t)
	countingFetch(t, func(rawURL string, _ int) ([]byte, error) {
		switch rawURL {
		case "https://api.github.com/repos/expressjs/express":
			return []byte(`{"default_branch":"master"}`), nil
		case "https://codeload.github.com/expressjs/express/zip/refs/heads/master":
			return archive, nil
		}
		return nil, errors.New("unexpected fetch: " + rawURL)
	})

	cc, _ := extraCommandContext("gitclone", "", "https://github.com/expressjs/express.git")
	if err := newExtraDownloader(deps).gitCloneCmd()(context.Background(), cc); err != nil {
		t.Fatalf("gitclone: %v", err)
	}
	doc, ok := media.lastDoc()
	if !ok || doc.fileName != "express.zip" || doc.mime != "application/zip" {
		t.Fatalf("doc = %+v", doc)
	}
	if _, err := zip.NewReader(bytes.NewReader(doc.data), int64(len(doc.data))); err != nil {
		t.Fatalf("sent bytes are not a zip: %v", err)
	}
}

func TestGitCloneRejectsNonGitHubAndUnsafeURLs(t *testing.T) {
	deps := extraDeps(t, &docReactMedia{fakeMedia: &fakeMedia{}})
	handler := newExtraDownloader(deps).gitCloneCmd()
	for _, in := range []string{
		"https://gitlab.com/o/r",
		"https://github.com/o/r?token=secret",
		"https://user:pass@github.com/o/r",
		"https://github.com:8443/o/r",
		"https://github.com/onlyowner",
		"https://github.com/../../etc",
		"https://github.com/o/r/tree/main", // extra path must be rejected, not truncated
	} {
		cc, _ := extraCommandContext("gitclone", "", in)
		wantUsageError(t, handler(context.Background(), cc), "gitclone")
	}
}

// A 4-byte "PK\x03\x04" header followed by garbage is not a valid archive; only
// archive/zip's central-directory parse accepts it. The bytes are never
// extracted, only validated, then sent.
func TestGitCloneArchivesBoundedNotExtracted(t *testing.T) {
	media := &docReactMedia{fakeMedia: &fakeMedia{}}
	deps := extraDeps(t, media)

	// truncated header + garbage must fail
	countingFetch(t, func(rawURL string, _ int) ([]byte, error) {
		if strings.Contains(rawURL, "api.github.com") {
			return []byte(`{"default_branch":"main"}`), nil
		}
		return append([]byte("PK\x03\x04"), []byte("garbage-not-a-zip")...), nil
	})
	cc, _ := extraCommandContext("gitclone", "", "https://github.com/o/r")
	if err := newExtraDownloader(deps).gitCloneCmd()(context.Background(), cc); err == nil {
		t.Fatal("truncated PK header must fail")
	}
	if _, ok := media.lastDoc(); ok {
		t.Fatal("invalid archive must not be sent")
	}
}

func TestGitCloneBranchWithSlashEncodedInArchiveURL(t *testing.T) {
	media := &docReactMedia{fakeMedia: &fakeMedia{}}
	deps := extraDeps(t, media)
	archive := validZip(t)
	var archiveURL string
	countingFetch(t, func(rawURL string, _ int) ([]byte, error) {
		if strings.Contains(rawURL, "api.github.com") {
			return []byte(`{"default_branch":"feat/new-ui"}`), nil
		}
		archiveURL = rawURL
		return archive, nil
	})
	cc, _ := extraCommandContext("gitclone", "", "https://github.com/o/r")
	if err := newExtraDownloader(deps).gitCloneCmd()(context.Background(), cc); err != nil {
		t.Fatalf("gitclone slash branch: %v", err)
	}
	if archiveURL != "https://codeload.github.com/o/r/zip/refs/heads/feat%2Fnew-ui" {
		t.Fatalf("archive url = %q", archiveURL)
	}
}

// The complete central directory must be present in the RAM buffer: a
// truncated real archive is rejected without extracting anything.
func TestValidZipArchiveRequiresCompleteArchive(t *testing.T) {
	archive := validZip(t)
	if !validZipArchive(archive) {
		t.Fatal("complete archive rejected")
	}
	if validZipArchive(archive[:len(archive)-6]) {
		t.Fatal("truncated central directory accepted")
	}
	if validZipArchive(nil) || validZipArchive([]byte("PK\x03\x04garbage")) {
		t.Fatal("non-archive bytes accepted")
	}
}

func TestSpotifyAudioMime(t *testing.T) {
	cases := []struct {
		name string
		head []byte
		mime string
	}{
		{"mp3-id3", []byte("ID3audio"), "audio/mpeg"},
		{"mp3-sync", []byte{0xFF, 0xFB, 0x90, 0x64}, "audio/mpeg"},
		{"mp3-layer3-frame", []byte{0xFF, 0xFB, 0x90, 0x64}, "audio/mpeg"},
		{"aac-adts", []byte{0xFF, 0xF1, 0x50, 0x80}, "audio/aac"},
		{"aac-adts-id", []byte{0xFF, 0xF9, 0x50, 0x80}, "audio/aac"},
		{"mpeg-layer2", []byte{0xFF, 0xFD, 0x90, 0x64}, ""},
		{"mpeg-layer1", []byte{0xFF, 0xFF, 0x90, 0x64}, ""},
		{"ogg", []byte("OggS\x00\x02"), "audio/ogg"},
		{"wav", []byte("RIFF\x24\x00\x00\x00WAVEfmt "), "audio/wave"},
		{"m4a", []byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'M', '4', 'A', ' '}, "audio/mp4"},
		{"generic-mp4", []byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, "audio/mp4"},
		{"flac", []byte("fLaC\x00\x00"), "audio/flac"},
		{"json", rateLimitedJSON, ""},
	}
	for _, tc := range cases {
		if got := spotifyAudioMime(tc.head); got != tc.mime {
			t.Errorf("%s: spotifyAudioMime = %q, want %q", tc.name, got, tc.mime)
		}
	}

	// A canonical mp3 claim must never relabel AAC ADTS or Layer II bytes as
	// MP3/.mp3; the actual container wins for both MIME and filename.
	adts := []byte{0xFF, 0xF1, 0x50, 0x80}
	trackAAC := &spotifyTrack{DownloadURL: "https://cdn.example/stream.mp3", TrackName: "Real AAC", Format: "mp3"}
	if got := spotifyDocMime(trackAAC, adts); got != "audio/aac" {
		t.Errorf("canonical mp3 over ADTS: spotifyDocMime = %q, want audio/aac", got)
	}
	if got := spotifyFileName(trackAAC, "audio/aac"); got != "stream.aac" {
		t.Errorf("canonical mp3 over ADTS: spotifyFileName = %q, want stream.aac", got)
	}
	layer2 := []byte{0xFF, 0xFD, 0x90, 0x64}
	if got := spotifyDocMime(trackAAC, layer2); got != "application/octet-stream" {
		t.Errorf("canonical mp3 over Layer II: spotifyDocMime = %q, want application/octet-stream", got)
	}
}

func TestSpotifyDocMimeCanonicalClaimVsActualBytes(t *testing.T) {
	adts := []byte{0xFF, 0xF1, 0x50, 0x80}
	layer2 := []byte{0xFF, 0xFD, 0x90, 0x64}
	layer3 := []byte{0xFF, 0xFB, 0x90, 0x64}
	for _, tc := range []struct {
		name   string
		format string
		url    string
		data   []byte
		want   string
	}{
		{"mp3 claim over adts", "mp3", "https://cdn.example/x.mp3", adts, "audio/aac"},
		{"mp3 claim over layer2", "mp3", "https://cdn.example/x.mp3", layer2, "application/octet-stream"},
		{"mp3 claim without magic", "mp3", "https://cdn.example/x.mp3", []byte{0, 1, 2, 3}, "application/octet-stream"},
		{"aac claim without magic", "aac", "https://cdn.example/x.aac", []byte{0, 1, 2, 3}, "application/octet-stream"},
		{"mp3 claim over layer3", "mp3", "https://cdn.example/x.mp3", layer3, "audio/mpeg"},
		{"aac claim over layer3", "aac", "https://cdn.example/x.aac", layer3, "audio/mpeg"},
		{"unknown format over layer3", "", "https://cdn.example/x.mp3", layer3, "audio/mpeg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			track := &spotifyTrack{DownloadURL: tc.url, TrackName: "T", Format: tc.format}
			if got := spotifyDocMime(track, tc.data); got != tc.want {
				t.Fatalf("spotifyDocMime(format=%q url=%q) = %q, want %q", tc.format, tc.url, got, tc.want)
			}
		})
	}
}

func TestSpotifyBodyIsText(t *testing.T) {
	cases := []struct {
		name string
		head []byte
		text bool
	}{
		{"html", []byte("<!DOCTYPE html><html>"), true},
		{"json", rateLimitedJSON, true},
		{"json-array", []byte(`[{"x":1}]`), true},
		{"mp3", []byte("ID3audio"), false},
		{"ogg", []byte("OggS\x00\x02"), false},
		{"flac", []byte("fLaC\x00\x00"), false},
	}
	for _, tc := range cases {
		if got := spotifyBodyIsText(tc.head); got != tc.text {
			t.Errorf("%s: spotifyBodyIsText = %v, want %v", tc.name, got, tc.text)
		}
	}
}

// ── .ytdl picker ────────────────────────────────────────────────────────────

func TestYTDLPickerMappings(t *testing.T) {
	cases := map[string]string{"mp3": "ytmp3", "m4a": "ytm4a", "audio": "ytm4a", "song": "ytm4a", "vn": "playvn", "mp4": "ytmp4", "video": "ytmp4"}
	for token, wantCmd := range cases {
		plan, ok := planForYTDLMode(token)
		if !ok || plan.kind != planForCommand(wantCmd).kind {
			t.Errorf("planForYTDLMode(%q) = %v/%v, want %v", token, plan.kind, ok, planForCommand(wantCmd).kind)
		}
	}
	if _, ok := planForYTDLMode("nonsense"); ok {
		t.Error("unknown token must not resolve")
	}
}

// Only exact YouTube hosts without credentials/port are accepted or echoed; an
// unsafe URL must not be reflected into the usage text.
func TestYTDLPickerRejectsUnsafeURLsWithoutEcho(t *testing.T) {
	deps := extraDeps(t, &fakeMedia{})
	handler := newExtraDownloader(deps).ytdlPickerCmd()
	for _, in := range []string{
		"https://www.youtube.com.evil.example/watch?v=1",
		"http://user:secret@youtube.com/watch?v=1",
		"https://youtube.com:8443/watch?v=1",
		"https://vimeo.com/123",
	} {
		cc, _ := extraCommandContext("ytdl", "", in)
		var usage *dispatch.UsageError
		err := handler(context.Background(), cc)
		if !errors.As(err, &usage) {
			t.Fatalf("%s: err = %v, want UsageError", in, err)
		}
		if strings.Contains(usage.Message, "secret") || strings.Contains(usage.Message, "evil.example") || strings.Contains(usage.Message, "vimeo") {
			t.Fatalf("%s leaked into usage: %s", in, usage.Message)
		}
	}
}

// Without interactive transport, bare URLs and unknown formats return one
// no-work hint with all formats and the active prefix, without echoing the URL.
func TestYTDLPickerBareURLShowsChoices(t *testing.T) {
	media := &fakeMedia{}
	deps := extraDeps(t, media)
	for _, args := range [][]string{{"https://youtu.be/abc"}, {"https://youtu.be/abc", "nonsense"}} {
		cc, msgr := extraCommandContext("ytdl", "", args...)
		cc.Envelope.Prefix = "!"
		err := newExtraDownloader(deps).ytdlPickerCmd()(context.Background(), cc)
		wantUsageError(t, err, "unduhan youtube")
		var usage *dispatch.UsageError
		_ = errors.As(err, &usage)
		if !strings.HasPrefix(usage.Message, "*Unduhan YouTube*\n") {
			t.Fatal("missing localized YouTube heading")
		}
		for _, mode := range []string{"mp3", "m4a", "mp4", "vn"} {
			if !strings.Contains(usage.Message, "`!ytdl <tautan> "+mode+"`") {
				t.Fatalf("picker text missing prefixed %s choice:\n%s", mode, usage.Message)
			}
		}
		if strings.Contains(usage.Message, "https://") || strings.Contains(usage.Message, "nonsense") || len(msgr.replies) != 0 || cc.MediaFailed() {
			t.Fatalf("picker must return one safe no-work hint: %q / replies=%q", usage.Message, msgr.replies)
		}
	}
	if len(media.videos)+len(media.audios)+len(media.images)+len(media.stickers) != 0 {
		t.Fatal("format hint must not send media")
	}
}

func TestYTDLPickerRoutesTypedFormatThroughQueue(t *testing.T) {
	fake := withFakeExec(t)
	// The fixture MP4 is a header-only placeholder; routing, not probing, is
	// under test here, so the FFmpeg preparation seam accepts it as inline.
	withFakePrepareVideo(t, func(_ context.Context, in, _ string) (bool, string, error) {
		return true, in, nil
	})
	media := &fakeMedia{}
	deps := extraDeps(t, media)
	q := download.NewQueue("extra-ytdl", 1, 4)
	t.Cleanup(q.Close)
	deps.Queue = q

	cc, _ := extraCommandContext("ytdl", "", "https://youtu.be/abc", "mp4")
	if err := newExtraDownloader(deps).ytdlPickerCmd()(context.Background(), cc); err != nil {
		t.Fatalf("ytdl typed: %v", err)
	}
	if len(media.videos) != 1 {
		t.Fatalf("videos sent = %d, want exactly 1", len(media.videos))
	}
	if args := fake.lastArgs(); !hasArg(args, "--max-filesize") {
		t.Fatalf("yt-dlp not invoked: %v", args)
	}
}

// ── .ytdlpstatus (owner) ────────────────────────────────────────────────────

func TestYTDLPStatusReportsLocalState(t *testing.T) {
	withStatusExec(t, "2024.08.06\n")
	withExtraLookPath(t, func(name string) (string, error) {
		if name == download.YTDLPBinary {
			return `C:\tools\yt-dlp.exe`, nil
		}
		return "", errors.New("missing")
	})
	deps := extraDeps(t, &fakeMedia{})
	q := download.NewQueue("extra-status", 1, 4)
	t.Cleanup(q.Close)
	deps.Queue = q

	cc, msgr := extraCommandContext("ytdlpstatus", "version", "version")
	if err := newExtraDownloader(deps).ytdlpStatusCmd()(context.Background(), cc); err != nil {
		t.Fatalf("ytdlpstatus: %v", err)
	}
	out := msgr.replies[len(msgr.replies)-1]
	// Missing ffmpeg remains an unavailable conversion capability, not "Siap".
	if !strings.Contains(out, "*Konversi media*: Tidak tersedia") {
		t.Fatalf("unavailable conversion not reported:\n%s", out)
	}
	if !strings.Contains(out, "*Versi*: 2024.08.06") {
		t.Fatalf("version not reported:\n%s", out)
	}
	for _, want := range []string{"*Pengunduh*: Siap", "*Unduhan bersamaan*:", "*Antrean*: 0 antri / maks 4 (0 aktif)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status card missing %q:\n%s", want, out)
		}
	}
	for _, banned := range []string{`C:\tools`, "yt-dlp.exe", "*Program*", "*Batas*", "byte", "MiB", " MB", " GB", "missing", "system"} {
		if strings.Contains(out, banned) {
			t.Fatalf("status exposed %q:\n%s", banned, out)
		}
	}
}

func TestYTDLPStatusMissingBinaryIsUsage(t *testing.T) {
	withExtraLookPath(t, func(string) (string, error) { return "", errors.New("not found") })
	deps := extraDeps(t, &fakeMedia{})
	cc, _ := extraCommandContext("ytdlpstatus", "")
	wantUsageError(t, newExtraDownloader(deps).ytdlpStatusCmd()(context.Background(), cc), "alat unduh")
}

// failExec is a local ExecRunner that fails every invocation, used to prove a
// failed version probe is not faked into a "ready" card.
type failExec struct{ err error }

func (f failExec) Run(context.Context, download.ExecOptions) (string, string, error) {
	return "", "", f.err
}

func withFailExec(t *testing.T, err error) {
	t.Helper()
	prev := downloadExec
	downloadExec = func() download.ExecRunner { return failExec{err: err} }
	t.Cleanup(func() { downloadExec = prev })
}

// statusExec returns a fixed stdout without touching the filesystem, so the
// version probe is exercised without the file-writing download fake.
type statusExec struct{ out string }

func (s statusExec) Run(context.Context, download.ExecOptions) (string, string, error) {
	return s.out, "", nil
}

func withStatusExec(t *testing.T, out string) {
	t.Helper()
	prev := downloadExec
	downloadExec = func() download.ExecRunner { return statusExec{out: out} }
	t.Cleanup(func() { downloadExec = prev })
}

// recordingExec captures the ExecOptions of the version probe and writes
// nothing, so the test can assert the probe has no filesystem side effects.
type recordingExec struct{ opts *download.ExecOptions }

func (r recordingExec) Run(_ context.Context, opts download.ExecOptions) (string, string, error) {
	*r.opts = opts
	return "2024.08.06\n", "", nil
}

// TestYTDLPStatusVersionProbeWritesNoFiles is the regression for the stray
// internal/commands/media.mp4 artifact: the --version probe must never run
// through a file-producing exec fake (the download fake writes
// filepath.Join(opts.Dir, "media"+ext), which with an empty Dir lands in CWD).
// This asserts the probe passes no Dir and creates nothing in the test's CWD.
func TestYTDLPStatusVersionProbeWritesNoFiles(t *testing.T) {
	var opts download.ExecOptions
	prev := downloadExec
	downloadExec = func() download.ExecRunner { return recordingExec{opts: &opts} }
	t.Cleanup(func() { downloadExec = prev })

	withExtraLookPath(t, func(name string) (string, error) {
		if name == download.YTDLPBinary {
			return "/usr/bin/yt-dlp", nil
		}
		return "/usr/bin/ffmpeg", nil
	})
	deps := extraDeps(t, &fakeMedia{})

	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	before := dirEntries(t, wd)

	cc, _ := extraCommandContext("ytdlpstatus", "version", "version")
	if err := newExtraDownloader(deps).ytdlpStatusCmd()(context.Background(), cc); err != nil {
		t.Fatalf("ytdlpstatus: %v", err)
	}

	if opts.Dir != "" {
		t.Errorf("version probe passed Dir=%q, want empty (a fake may then write to CWD)", opts.Dir)
	}
	if len(opts.Args) != 1 || opts.Args[0] != "--version" {
		t.Errorf("version probe args = %v, want [--version]", opts.Args)
	}
	if opts.Timeout <= 0 || opts.OutputCap <= 0 {
		t.Errorf("version probe must be bounded: timeout=%d cap=%d", opts.Timeout, opts.OutputCap)
	}
	for name := range dirEntries(t, wd) {
		if _, existed := before[name]; !existed {
			t.Errorf("status probe created %q in the working directory", name)
		}
	}
}

func dirEntries(t *testing.T, dir string) map[string]struct{} {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	out := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		out[e.Name()] = struct{}{}
	}
	return out
}

// A failed version probe is a real failure, never a fake "ready"/version.
func TestYTDLPStatusVersionFailureIsNotFakeReady(t *testing.T) {
	withFailExec(t, errors.New("exec down"))
	withExtraLookPath(t, func(name string) (string, error) {
		if name == download.YTDLPBinary {
			return "/usr/bin/yt-dlp", nil
		}
		return "/usr/bin/ffmpeg", nil
	})
	deps := extraDeps(t, &fakeMedia{})
	cc, msgr := extraCommandContext("ytdlpstatus", "version", "version")
	err := newExtraDownloader(deps).ytdlpStatusCmd()(context.Background(), cc)
	if err == nil {
		t.Fatal("version failure must return an error")
	}
	if len(msgr.replies) != 0 {
		t.Fatalf("ready card leaked on version failure: %v", msgr.replies)
	}
}

func TestYTDLPStatusCanceledContextNoLookPath(t *testing.T) {
	calls := 0
	withExtraLookPath(t, func(string) (string, error) { calls++; return "/x", nil })
	deps := extraDeps(t, &fakeMedia{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cc, _ := extraCommandContext("ytdlpstatus", "")
	if err := newExtraDownloader(deps).ytdlpStatusCmd()(ctx, cc); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if calls != 0 {
		t.Fatalf("LookPath called %d times on canceled ctx, want 0", calls)
	}
}

// ── owner-only guard routing (real Dispatcher) ───────────────────────────────

// TestYTDLPStatusOwnerOnlyGuardBlocksNonOwner proves the OwnerOnly guard (not
// just the direct handler) refuses a non-owner before any LookPath/subprocess:
// the dispatcher must reject, and the handler must never run.
func TestYTDLPStatusOwnerOnlyGuardBlocksNonOwner(t *testing.T) {
	lookPathCalls := 0
	withExtraLookPath(t, func(string) (string, error) { lookPathCalls++; return "/x", nil })

	reg := dispatch.NewRegistry()
	if err := RegisterExtraDownloadCommands(reg, extraDeps(t, &fakeMedia{})); err != nil {
		t.Fatal(err)
	}
	router := reg.Freeze()
	msgr := &captureMessenger{}
	d := &dispatch.Dispatcher{
		Router: router, Reply: msgr,
		Owner:         func(string, string) bool { return false }, // caller is NOT owner
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	env := ingest.Envelope{
		MessageID: "guard-not-owner", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: "ytdlpstatus",
	}
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultGuardRejected {
		t.Fatalf("dispatch = %v, want GuardRejected", got)
	}
	if lookPathCalls != 0 {
		t.Fatalf("LookPath ran %d times for a non-owner, want 0", lookPathCalls)
	}
}

// ── shared helpers ──────────────────────────────────────────────────────────

func TestDocumentMimeMapping(t *testing.T) {
	cases := map[string]string{
		"zip": "application/zip", "mp3": "audio/mpeg", "unknown": "application/octet-stream", "PDF": "application/pdf",
	}
	for in, want := range cases {
		if got := documentMime(in); got != want {
			t.Errorf("documentMime(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDownloadExtraCopyHidesEnvAndLeadingSpaces(t *testing.T) {
	if strings.Contains(spotifyUnavailableHint, "XTERM") || strings.Contains(spotifyUnavailableHint, "API_KEY") {
		t.Fatalf("spotify unavailable copy leaks an env name: %q", spotifyUnavailableHint)
	}
	for name, s := range map[string]string{
		"mediaFireUsage": mediaFireUsageForPrefix("."),
		"spotifyUsage":   spotifyUsageForPrefix("."),
		"gitCloneUsage":  gitCloneUsageForPrefix("."),
		"ytdlUsage":      ytdlUsageForPrefix("."),
		"ytdlPickerText": ytdlPickerText("https://youtu.be/x"),
	} {
		if strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") {
			t.Errorf("%s has a leading/trailing space: %q", name, s)
		}
	}
}
