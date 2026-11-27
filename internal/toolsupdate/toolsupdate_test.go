package toolsupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// releaseOpts lets one httptest server stand in for a real release endpoint.
type releaseOpts struct {
	tag   string
	asset []byte
	sums  string
	// assetURL overrides the advertised asset URL (allowlist/https tests).
	assetURL string
	// sumsURL overrides the advertised checksum URL (allowlist tests).
	sumsURL string
	// assetName / sumsName default to the yt-dlp asset names.
	assetName string
	sumsName  string
	// block, when non-nil, parks /release and /asset until it is closed.
	block chan struct{}
	// reached, when non-nil, is closed when /release is entered (test signal).
	reached chan struct{}
	// assetHits counts /asset requests to prove a skip downloaded nothing.
	assetHits *int32
}

func (o releaseOpts) names() (string, string) {
	asset, sums := o.assetName, o.sumsName
	if asset == "" {
		asset = "yt-dlp_linux"
	}
	if sums == "" {
		sums = "SHA2-256SUMS"
	}
	return asset, sums
}

func newRelease(t *testing.T, o releaseOpts) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	assetName, sumsName := o.names()
	mux := http.NewServeMux()
	var reachedOnce sync.Once
	mux.HandleFunc("/release", func(w http.ResponseWriter, r *http.Request) {
		if o.reached != nil {
			reachedOnce.Do(func() { close(o.reached) })
		}
		if o.block != nil {
			select {
			case <-o.block:
			case <-r.Context().Done():
				return
			}
		}
		assetURL := srv.URL + "/asset"
		if o.assetURL != "" {
			assetURL = o.assetURL
		}
		sumsURL := srv.URL + "/sums"
		if o.sumsURL != "" {
			sumsURL = o.sumsURL
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": o.tag,
			"assets": []map[string]string{
				{"name": assetName, "browser_download_url": assetURL},
				{"name": sumsName, "browser_download_url": sumsURL},
			},
		})
	})
	mux.HandleFunc("/asset", func(w http.ResponseWriter, r *http.Request) {
		if o.assetHits != nil {
			*o.assetHits++
		}
		if o.block != nil {
			select {
			case <-o.block:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = w.Write(o.asset)
	})
	mux.HandleFunc("/sums", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, o.sums)
	})
	srv = httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// sumsLine builds a sha256sums entry for the yt-dlp asset name.
func sumsLine(data []byte) string { return sumsLineFor("yt-dlp_linux", data) }

// sumsLineFor builds a GNU two-field sha256sums entry for name.
func sumsLineFor(name string, data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) + "  " + name + "\n"
}

func testTool(srv *httptest.Server, bin string) Tool {
	return Tool{
		Name:       ToolYTDLP,
		Binary:     bin,
		ReleaseURL: srv.URL + "/release",
		Asset:      "yt-dlp_linux",
		Checksum:   "SHA2-256SUMS",
	}
}

func galleryTool(srv *httptest.Server, bin string) Tool {
	return Tool{
		Name:       ToolGalleryDL,
		Binary:     bin,
		ReleaseURL: srv.URL + "/release",
		Asset:      "gallery-dl.bin",
		Checksum:   "SHA256SUMS",
	}
}

// newTestUpdater wires the loopback server into Options the way production
// wires config.Env: bin dir, tool spec and client from the caller.
func newTestUpdater(binDir string, srv *httptest.Server, tool Tool) *Updater {
	return New(Options{
		BinDir:     binDir,
		Tools:      []Tool{tool},
		HTTPClient: srv.Client(),
		AllowHosts: []string{"127.0.0.1"},
		Budget:     5 * time.Second,
	})
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

// assertNoLeftovers proves a run cleaned its staging and backup files.
func assertNoLeftovers(t *testing.T, bin string) {
	t.Helper()
	if matches, _ := filepath.Glob(bin + ".new-*"); len(matches) > 0 {
		t.Fatalf("staged files left behind: %v", matches)
	}
	if _, err := os.Stat(bin + ".bak"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s.bak left behind (err=%v)", bin, err)
	}
}

func TestUpdateHappyPath(t *testing.T) {
	binDir := t.TempDir()
	cur := fakeBin(t, binDir, binName(), "1.0.0")
	want := fakeBytes(t, "2.0.0")
	srv := newRelease(t, releaseOpts{tag: "v2.0.0", asset: want, sums: sumsLine(want)})
	u := newTestUpdater(binDir, srv, testTool(srv, cur))

	res, err := u.Update(context.Background(), ToolYTDLP)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if !res.Updated || res.From != "1.0.0" || res.To != "2.0.0" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if got := readFile(t, cur); string(got) != string(want) {
		t.Fatal("binary not replaced with the new asset")
	}
	// The promoted binary must be runnable, not just byte-identical.
	if got, err := u.version(context.Background(), cur); err != nil || got != "2.0.0" {
		t.Fatalf("promoted binary unusable: %q, %v", got, err)
	}
	assertNoLeftovers(t, cur)

	st := u.Status()[0]
	// resolve() canonicalizes the binary (long path, real case), while the temp
	// path here can be the 8.3 short form on Windows. Resolve both sides the
	// same way; the intent is "the status names the same managed file".
	wantPath := cur
	if real, err := filepath.EvalSymlinks(cur); err == nil {
		wantPath = real
	}
	gotPath := st.Path
	if real, err := filepath.EvalSymlinks(st.Path); err == nil {
		gotPath = real
	}
	if !st.Managed || st.Version != "2.0.0" || st.LastResult != "updated" || filepath.Clean(gotPath) != filepath.Clean(wantPath) {
		t.Fatalf("unexpected status: %+v (cur=%q)", st, cur)
	}
}

func TestUpdateSkipsWhenVersionUnchanged(t *testing.T) {
	binDir := t.TempDir()
	cur := fakeBin(t, binDir, binName(), "2.0.0")
	var hits int32
	want := fakeBytes(t, "2.0.0")
	srv := newRelease(t, releaseOpts{tag: "v2.0.0", asset: want, sums: sumsLine(want), assetHits: &hits})
	u := newTestUpdater(binDir, srv, testTool(srv, cur))

	res, err := u.Update(context.Background(), ToolYTDLP)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if !res.Skipped || res.Reason != "up_to_date" {
		t.Fatalf("want up_to_date skip, got %+v", res)
	}
	if hits != 0 {
		t.Fatalf("asset downloaded %d times on an up-to-date tool", hits)
	}
	assertNoLeftovers(t, cur)
}

func TestUpdateSkipsUnmanagedBinary(t *testing.T) {
	managed := t.TempDir()
	outside := t.TempDir()
	cur := fakeBin(t, outside, binName(), "1.0.0")
	before := readFile(t, cur)
	want := fakeBytes(t, "2.0.0")
	srv := newRelease(t, releaseOpts{tag: "v2.0.0", asset: want, sums: sumsLine(want)})
	u := newTestUpdater(managed, srv, testTool(srv, cur))

	res, err := u.Update(context.Background(), ToolYTDLP)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if !res.Skipped || res.Reason != "not_managed" {
		t.Fatalf("want not_managed skip, got %+v", res)
	}
	if string(readFile(t, cur)) != string(before) {
		t.Fatal("unmanaged binary was modified")
	}
}

func TestUpdateMissingBinaryFails(t *testing.T) {
	binDir := t.TempDir()
	want := fakeBytes(t, "2.0.0")
	srv := newRelease(t, releaseOpts{tag: "v2.0.0", asset: want, sums: sumsLine(want)})
	u := newTestUpdater(binDir, srv, testTool(srv, filepath.Join(binDir, "absent")))

	_, err := u.Update(context.Background(), ToolYTDLP)
	if err == nil {
		t.Fatal("want error for a missing binary")
	}
	st := u.Status()[0]
	if !strings.HasPrefix(st.LastResult, "failed:") {
		t.Fatalf("status should record failure, got %+v", st)
	}
}

func TestUpdateUnsupportedArch(t *testing.T) {
	binDir := t.TempDir()
	cur := fakeBin(t, binDir, binName(), "1.0.0")
	want := fakeBytes(t, "2.0.0")
	srv := newRelease(t, releaseOpts{tag: "v2.0.0", asset: want, sums: sumsLine(want)})
	tool := testTool(srv, cur)
	tool.Arch = "amd64"
	u := New(Options{
		BinDir: binDir, Tools: []Tool{tool}, HTTPClient: srv.Client(),
		AllowHosts: []string{"127.0.0.1"}, Arch: "arm64",
	})

	res, err := u.Update(context.Background(), ToolYTDLP)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if !res.Skipped || res.Reason != "unsupported_arch" {
		t.Fatalf("want unsupported_arch skip, got %+v", res)
	}
}

func TestUpdateSkipsWhileInFlight(t *testing.T) {
	binDir := t.TempDir()
	cur := fakeBin(t, binDir, binName(), "1.0.0")
	want := fakeBytes(t, "2.0.0")
	gate := make(chan struct{})
	reached := make(chan struct{})
	srv := newRelease(t, releaseOpts{tag: "v2.0.0", asset: want, sums: sumsLine(want), block: gate, reached: reached})
	u := newTestUpdater(binDir, srv, testTool(srv, cur))

	first := make(chan error, 1)
	go func() {
		_, err := u.Update(context.Background(), ToolYTDLP)
		first <- err
	}()
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		close(gate)
		t.Fatal("first update never reached the network")
	}

	res, err := u.Update(context.Background(), ToolYTDLP)
	if err != nil {
		close(gate)
		t.Fatalf("second Update: %v", err)
	}
	if !res.Skipped || res.Reason != "in_flight" {
		close(gate)
		t.Fatalf("want in_flight skip, got %+v", res)
	}
	close(gate)
	if err := <-first; err != nil {
		t.Fatalf("first Update: %v", err)
	}
}

func TestUpdateFailsClosed(t *testing.T) {
	cases := []struct {
		name  string
		opts  releaseOpts
		cap   int64
		wantE error
	}{
		{
			name:  "checksum_missing",
			opts:  releaseOpts{tag: "v2.0.0", sums: "deadbeef  other-file\n"},
			wantE: ErrChecksumMissing,
		},
		{
			name:  "checksum_mismatch",
			opts:  releaseOpts{tag: "v2.0.0", sums: strings.Repeat("de", 32) + "  yt-dlp_linux\n"},
			wantE: ErrChecksumMismatch,
		},
		{
			name:  "asset_too_large",
			opts:  releaseOpts{tag: "v2.0.0"},
			cap:   1024,
			wantE: ErrAssetTooLarge,
		},
		{
			name:  "smoke_test_mismatch",
			opts:  releaseOpts{tag: "v2.0.0"},
			wantE: ErrSmokeTest,
		},
		{
			name:  "asset_url_http",
			opts:  releaseOpts{tag: "v2.0.0", assetURL: "http://127.0.0.1:1/asset"},
			wantE: ErrReleaseFetch,
		},
		{
			name:  "asset_url_host_denied",
			opts:  releaseOpts{tag: "v2.0.0", assetURL: "https://evil.example/asset"},
			wantE: ErrReleaseFetch,
		},
		{
			name:  "checksum_url_host_denied",
			opts:  releaseOpts{tag: "v2.0.0", sumsURL: "https://evil.example/sums"},
			wantE: ErrReleaseFetch,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binDir := t.TempDir()
			cur := fakeBin(t, binDir, binName(), "1.0.0")
			before := readFile(t, cur)
			asset := fakeBytes(t, "2.0.0")
			if tc.name == "smoke_test_mismatch" {
				asset = fakeBytes(t, "9.9.9")
			}
			if tc.name == "asset_too_large" {
				asset = make([]byte, 1<<20)
			}
			o := tc.opts
			o.asset = asset
			if o.sums == "" {
				o.sums = sumsLine(asset)
			}
			srv := newRelease(t, o)
			u := New(Options{
				BinDir: binDir, Tools: []Tool{testTool(srv, cur)}, HTTPClient: srv.Client(),
				AllowHosts: []string{"127.0.0.1"}, AssetCap: tc.cap,
			})

			_, err := u.Update(context.Background(), ToolYTDLP)
			if err == nil {
				t.Fatalf("want failure, got nil")
			}
			if tc.wantE != nil && !errors.Is(err, tc.wantE) {
				t.Fatalf("want %v, got %v", tc.wantE, err)
			}
			if string(readFile(t, cur)) != string(before) {
				t.Fatal("current binary changed after a failed update")
			}
			assertNoLeftovers(t, cur)
		})
	}
}

func TestRotationFailureRestoresBackup(t *testing.T) {
	binDir := t.TempDir()
	cur := fakeBin(t, binDir, binName(), "1.0.0")
	before := readFile(t, cur)
	want := fakeBytes(t, "2.0.0")
	srv := newRelease(t, releaseOpts{tag: "v2.0.0", asset: want, sums: sumsLine(want)})
	u := New(Options{
		BinDir: binDir, Tools: []Tool{testTool(srv, cur)}, HTTPClient: srv.Client(),
		AllowHosts: []string{"127.0.0.1"},
		Rename: func(old, new string) error {
			if strings.Contains(old, ".new") {
				return errors.New("simulated rename failure")
			}
			return os.Rename(old, new)
		},
	})

	_, err := u.Update(context.Background(), ToolYTDLP)
	if !errors.Is(err, ErrRotation) {
		t.Fatalf("want rotation failure, got %v", err)
	}
	if string(readFile(t, cur)) != string(before) {
		t.Fatal("backup not restored after rotation failure")
	}
	// The restored file must still be executable, not just byte-identical.
	if got, err := u.version(context.Background(), cur); err != nil || got != "1.0.0" {
		t.Fatalf("restored binary unusable: %q, %v", got, err)
	}
	assertNoLeftovers(t, cur)
}

// TestCopyFileBoundedPreservesMode proves the fallback backup keeps the bytes
// and the executable permission bits (and is a fresh file).
func TestCopyFileBoundedPreservesMode(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.WriteFile(src, []byte("binary-bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(src, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dst := filepath.Join(dir, "dst")
	if err := copyFileBounded(src, dst, maxAssetBytes); err != nil {
		t.Fatalf("copy: %v", err)
	}
	if got := string(readFile(t, dst)); got != "binary-bytes" {
		t.Fatalf("copied bytes = %q", got)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(dst)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o755 {
			t.Fatalf("copied mode = %o, want 0755", info.Mode().Perm())
		}
	}
}

// captureHandler feeds log messages to a channel so schedule tests can wait
// for a run without sleeping.
type captureHandler struct{ ch chan string }

func (h captureHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h captureHandler) Handle(_ context.Context, r slog.Record) error {
	select {
	case h.ch <- r.Message:
	default:
	}
	return nil
}
func (h captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h captureHandler) WithGroup(string) slog.Handler      { return h }

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestScheduleInitialThenInterval(t *testing.T) {
	binDir := t.TempDir()
	logs := make(chan string, 32)
	gate := make(chan time.Time)
	var mu sync.Mutex
	var delays []time.Duration
	u := New(Options{
		BinDir: binDir,
		Tools:  []Tool{{Name: ToolYTDLP, Binary: filepath.Join(binDir, "absent")}},
		Schedules: []Schedule{
			{Tool: ToolYTDLP, Hours: 1, Initial: 7 * time.Second},
		},
		Logger: slog.New(captureHandler{ch: logs}),
		After: func(d time.Duration) <-chan time.Time {
			mu.Lock()
			delays = append(delays, d)
			mu.Unlock()
			return gate
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	u.Start(ctx)
	t.Cleanup(func() {
		sctx, cancelStop := context.WithTimeout(context.Background(), time.Second)
		defer cancelStop()
		_ = u.StopContext(sctx)
	})

	waitFor(t, "first delay", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(delays) == 1
	})
	mu.Lock()
	if delays[0] != 7*time.Second {
		t.Fatalf("first delay = %v, want 7s", delays[0])
	}
	mu.Unlock()

	gate <- time.Now()
	select {
	case msg := <-logs:
		if msg != "tool_update_failed" {
			t.Fatalf("first run logged %q", msg)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("first run never happened")
	}

	waitFor(t, "interval delay", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(delays) == 2
	})
	mu.Lock()
	if delays[1] != time.Hour {
		t.Fatalf("interval delay = %v, want 1h", delays[1])
	}
	mu.Unlock()

	gate <- time.Now()
	select {
	case msg := <-logs:
		if msg != "tool_update_failed" {
			t.Fatalf("second run logged %q", msg)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("second run never happened")
	}
}

func TestStopCancelsInFlightUpdate(t *testing.T) {
	binDir := t.TempDir()
	cur := fakeBin(t, binDir, binName(), "1.0.0")
	want := fakeBytes(t, "2.0.0")
	gate := make(chan struct{})
	srv := newRelease(t, releaseOpts{tag: "v2.0.0", asset: want, sums: sumsLine(want), block: gate})
	entered := make(chan struct{}, 1)
	u := New(Options{
		BinDir: binDir,
		Tools:  []Tool{testTool(srv, cur)},
		Schedules: []Schedule{
			{Tool: ToolYTDLP, Hours: 1, Initial: time.Millisecond},
		},
		HTTPClient: srv.Client(),
		AllowHosts: []string{"127.0.0.1"},
		After: func(time.Duration) <-chan time.Time {
			ch := make(chan time.Time, 1)
			ch <- time.Now()
			return ch
		},
	})
	// Signal inside the tool path by wrapping the client transport.
	u.client = &http.Client{Transport: &notifyTransport{base: srv.Client().Transport, entered: entered}}

	u.Start(context.Background())
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		close(gate)
		t.Fatal("update never reached the network")
	}

	done := make(chan error, 1)
	go func() {
		sctx, cancelStop := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelStop()
		done <- u.StopContext(sctx)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("StopContext: %v", err)
		}
	case <-time.After(10 * time.Second):
		close(gate)
		t.Fatal("StopContext did not return")
	}
	close(gate)
	assertNoLeftovers(t, cur)
}

// notifyTransport signals the first request and then lets it hang until the
// caller's context dies, exactly like a slow release host.
type notifyTransport struct {
	base    http.RoundTripper
	entered chan struct{}
	once    sync.Once
}

func (n *notifyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	n.once.Do(func() { close(n.entered) })
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func TestUpdateUnknownTool(t *testing.T) {
	u := New(Options{BinDir: t.TempDir()})
	if _, err := u.Update(context.Background(), "nope"); err == nil {
		t.Fatal("want error for unknown tool")
	}
}

// fixtureTransport serves canned bodies and fails on any unexpected URL, so the
// production release fixtures run without network access.
type fixtureTransport map[string]string

func (f fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body, ok := f[r.URL.String()]
	if !ok {
		return nil, fmt.Errorf("unexpected request %s", r.URL)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}, nil
}

const (
	ghReleaseJSON = `{"tag_name":"2026.11.23","assets":[` +
		`{"name":"SHA2-256SUMS","browser_download_url":"https://github.com/yt-dlp/yt-dlp/releases/download/2026.11.23/SHA2-256SUMS"},` +
		`{"name":"yt-dlp_linux","browser_download_url":"https://github.com/yt-dlp/yt-dlp/releases/download/2026.11.23/yt-dlp_linux"}]}`
	cbReleaseJSON = `{"tag_name":"v1.32.21","assets":[` +
		`{"name":"gallery-dl.bin","browser_download_url":"https://codeberg.org/mikf/gallery-dl/releases/download/v1.32.21/gallery-dl.bin"},` +
		`{"name":"SHA256SUMS","browser_download_url":"https://codeberg.org/mikf/gallery-dl/releases/download/v1.32.21/SHA256SUMS"}]}`
)

// TestDefaultToolsHostsAllowed is the regression for the api.github.com gap:
// every production metadata URL must pass the host allowlist.
func TestDefaultToolsHostsAllowed(t *testing.T) {
	u := New(Options{BinDir: t.TempDir()})
	for _, tool := range DefaultTools() {
		if err := u.checkURL(tool.ReleaseURL); err != nil {
			t.Fatalf("%s metadata URL %s rejected: %v", tool.Name, tool.ReleaseURL, err)
		}
	}
}

// TestProductionReleaseFixtures parses the real yt-dlp (GitHub) and gallery-dl
// (Codeberg) release shapes through the fetcher with no network.
func TestProductionReleaseFixtures(t *testing.T) {
	u := New(Options{
		BinDir: t.TempDir(),
		HTTPClient: &http.Client{Transport: fixtureTransport{
			"https://api.github.com/repos/yt-dlp/yt-dlp/releases/latest":        ghReleaseJSON,
			"https://codeberg.org/api/v1/repos/mikf/gallery-dl/releases/latest": cbReleaseJSON,
		}},
	})
	tools := map[string]Tool{}
	for _, tool := range DefaultTools() {
		tools[tool.Name] = tool
	}
	yt, err := u.fetchRelease(context.Background(), tools[ToolYTDLP])
	if err != nil {
		t.Fatalf("yt-dlp release: %v", err)
	}
	if yt.Version != "2026.11.23" || !strings.HasSuffix(yt.AssetURL, "/yt-dlp_linux") || !strings.HasSuffix(yt.ChecksumURL, "/SHA2-256SUMS") {
		t.Fatalf("yt-dlp release = %+v", yt)
	}
	g, err := u.fetchRelease(context.Background(), tools[ToolGalleryDL])
	if err != nil {
		t.Fatalf("gallery-dl release: %v", err)
	}
	if g.Version != "1.32.21" || !strings.HasSuffix(g.AssetURL, "/gallery-dl.bin") || !strings.HasSuffix(g.ChecksumURL, "/SHA256SUMS") {
		t.Fatalf("gallery-dl release = %+v", g)
	}
}

// TestChecksumStrictness pins the GNU two-field format and fail-closed parsing
// for both real published digests.
func TestChecksumStrictness(t *testing.T) {
	const (
		ytSum  = "249ddb058234276bc449b9cd9492aad9f133bda5923c61a9e39983ae114ef17d"
		galSum = "a0adde5c659a621218ab3d5e41e7b8c5d1578827cc2765436aa2767488a8b180"
	)
	good := []struct{ body, name, want string }{
		{ytSum + "  yt-dlp_linux\n", "yt-dlp_linux", ytSum},
		{galSum + "  gallery-dl.bin\n", "gallery-dl.bin", galSum},
		{galSum + " *gallery-dl.bin\n", "gallery-dl.bin", galSum}, // binary marker
		{galSum + "  gallery-dl.bin\n" + galSum + "  gallery-dl.bin\n", "gallery-dl.bin", galSum},
	}
	for _, c := range good {
		got, found := checksumFor(c.body, c.name)
		if !found || !strings.EqualFold(got, c.want) {
			t.Errorf("checksumFor(%q) = %q,%v; want %q", c.body, got, found, c.want)
		}
	}
	bad := []struct{ body, name string }{
		{"SHA256 (yt-dlp_linux) = " + ytSum + "\n", "yt-dlp_linux"},                                  // BSD form
		{"deadbeef  yt-dlp_linux\n", "yt-dlp_linux"},                                                 // too short
		{strings.Repeat("zz", 32) + "  yt-dlp_linux\n", "yt-dlp_linux"},                              // non-hex
		{ytSum + "  yt-dlp_linux\n" + strings.Repeat("ab", 32) + "  yt-dlp_linux\n", "yt-dlp_linux"}, // ambiguous
	}
	for _, c := range bad {
		if got, found := checksumFor(c.body, c.name); found {
			t.Errorf("checksumFor(%q) accepted %q", c.body, got)
		}
	}
}

// TestRedirectLimit proves 5 hops are allowed and the 6th is rejected.
func TestRedirectLimit(t *testing.T) {
	serve := func(t *testing.T, hops int) *httptest.Server {
		t.Helper()
		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			n, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/r"))
			if err != nil {
				http.NotFound(w, r)
				return
			}
			if n < hops {
				http.Redirect(w, r, fmt.Sprintf("/r%d", n+1), http.StatusFound)
				return
			}
			_, _ = io.WriteString(w, ghReleaseJSON)
		})
		srv := httptest.NewTLSServer(mux)
		t.Cleanup(srv.Close)
		return srv
	}
	for _, tc := range []struct {
		hops    int
		wantErr bool
	}{{4, false}, {5, false}, {6, true}} {
		srv := serve(t, tc.hops)
		tool := testTool(srv, "yt-dlp")
		tool.ReleaseURL = srv.URL + "/r0"
		u := New(Options{BinDir: t.TempDir(), Tools: []Tool{tool}, HTTPClient: srv.Client(), AllowHosts: []string{"127.0.0.1"}})
		if _, err := u.fetchRelease(context.Background(), tool); (err != nil) != tc.wantErr {
			t.Errorf("%d redirects: err=%v wantErr=%v", tc.hops, err, tc.wantErr)
		}
	}
}

// TestRedirectHostDenied proves a redirect off the allowlist is refused.
func TestRedirectHostDenied(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/release", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example/x", http.StatusFound)
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	tool := testTool(srv, "yt-dlp")
	u := New(Options{BinDir: t.TempDir(), Tools: []Tool{tool}, HTTPClient: srv.Client(), AllowHosts: []string{"127.0.0.1"}})
	if _, err := u.fetchRelease(context.Background(), tool); !errors.Is(err, ErrReleaseFetch) {
		t.Fatalf("want ErrReleaseFetch, got %v", err)
	}
}

// TestBackupFailureKeepsCurrent proves a backup that cannot be created aborts
// before the current binary is touched.
func TestBackupFailureKeepsCurrent(t *testing.T) {
	binDir := t.TempDir()
	cur := fakeBin(t, binDir, binName(), "1.0.0")
	before := readFile(t, cur)
	want := fakeBytes(t, "2.0.0")
	srv := newRelease(t, releaseOpts{tag: "v2.0.0", asset: want, sums: sumsLine(want)})
	bak := cur + ".bak"
	if err := os.Mkdir(bak, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bak, "junk"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	u := newTestUpdater(binDir, srv, testTool(srv, cur))

	if _, err := u.Update(context.Background(), ToolYTDLP); !errors.Is(err, ErrRotation) {
		t.Fatalf("want ErrRotation when backup fails, got %v", err)
	}
	if string(readFile(t, cur)) != string(before) {
		t.Fatal("current binary changed when its backup could not be created")
	}
}

// TestUpdateGalleryHappyPath exercises the gallery-dl asset/checksum names.
func TestUpdateGalleryHappyPath(t *testing.T) {
	binDir := t.TempDir()
	cur := fakeBin(t, binDir, binName(), "1.0.0")
	want := fakeBytes(t, "1.32.21")
	srv := newRelease(t, releaseOpts{
		tag: "v1.32.21", asset: want, assetName: "gallery-dl.bin", sumsName: "SHA256SUMS",
		sums: sumsLineFor("gallery-dl.bin", want),
	})
	u := newTestUpdater(binDir, srv, galleryTool(srv, cur))

	res, err := u.Update(context.Background(), ToolGalleryDL)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if !res.Updated || res.From != "1.0.0" || res.To != "1.32.21" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if string(readFile(t, cur)) != string(want) {
		t.Fatal("gallery binary not replaced with the new asset")
	}
	assertNoLeftovers(t, cur)
}

// TestScheduleDefaults pins v1's delay/interval fallbacks and overflow guard.
func TestScheduleDefaults(t *testing.T) {
	cases := []struct {
		name                      string
		s                         Schedule
		wantInitial, wantInterval time.Duration
	}{
		{"yt negative initial", Schedule{Tool: ToolYTDLP, Initial: -time.Second}, 120 * time.Second, 24 * time.Hour},
		{"gallery negative initial", Schedule{Tool: ToolGalleryDL, Initial: -time.Second}, 180 * time.Second, 24 * time.Hour},
		{"zero initial stays immediate", Schedule{Tool: ToolYTDLP, Initial: 0}, 0, 24 * time.Hour},
		{"interval kept", Schedule{Tool: ToolYTDLP, Initial: time.Second, Hours: 6}, time.Second, 6 * time.Hour},
		{"huge interval clamped", Schedule{Tool: ToolYTDLP, Hours: 1 << 30}, 0, time.Duration(maxUpdateHours) * time.Hour},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ini, iv := scheduleDelays(c.s)
			if ini != c.wantInitial || iv != c.wantInterval {
				t.Fatalf("scheduleDelays(%+v) = %v,%v; want %v,%v", c.s, ini, iv, c.wantInitial, c.wantInterval)
			}
		})
	}
}
