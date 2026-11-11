package download

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- helpers ---------------------------------------------------------------

// fakeExec records every invocation and returns canned output.
type fakeExec struct {
	mu     sync.Mutex
	calls  []ExecOptions
	stdout string
	stderr string
	err    error
	// hang, when set, blocks until ctx is done so timeout classification runs.
	hang bool
}

func (f *fakeExec) Run(ctx context.Context, opts ExecOptions) (string, string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, opts)
	f.mu.Unlock()
	if f.hang {
		<-ctx.Done()
		return "", "", ctx.Err()
	}
	return f.stdout, f.stderr, f.err
}

func (f *fakeExec) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeExec) lastCall() ExecOptions {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func touchMTime(t *testing.T, path string, add time.Duration) {
	t.Helper()
	future := time.Now().Add(add)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
}

func contains(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

// --- Queue -----------------------------------------------------------------

func TestQueueSubmitRunsJob(t *testing.T) {
	q := NewQueue("test", 1, 5)
	defer q.Close()
	done := make(chan struct{})
	if err := q.Submit(context.Background(), "https://example.com/file.mp4", func(ctx context.Context) error {
		close(done)
		return nil
	}); err != nil {
		t.Fatalf("submit: %v", err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("job never ran")
	}
}

func TestQueueRejectsSSRFURLs(t *testing.T) {
	q := NewQueue("test", 1, 5)
	defer q.Close()
	for _, jid := range []string{
		"http://127.0.0.1/x",
		"http://localhost/x",
		"http://[::1]/x",
		"http://10.0.0.1/x",
		"http://192.168.1.1/x",
		"ftp://example.com/x",
		"file:///etc/passwd",
		"",
	} {
		err := q.Submit(context.Background(), jid, func(ctx context.Context) error { return nil })
		if !errors.Is(err, ErrURLRejected) {
			t.Errorf("url %q: want ErrURLRejected, got %v", jid, err)
		}
	}
	// Public https URL is accepted.
	if err := q.Submit(context.Background(), "https://example.com/x", func(ctx context.Context) error { return nil }); err != nil {
		t.Errorf("public https rejected: %v", err)
	}
}

func TestQueueNearCapacityAt80Percent(t *testing.T) {
	q := NewQueue("yt_dlp_queue", 1, 5)
	started := make(chan struct{})
	start := func(ctx context.Context) error { close(started); <-ctx.Done(); return nil }
	// job0 runs immediately; wait for it to be confirmed active.
	if err := q.Submit(context.Background(), "https://example.com/0", start); err != nil {
		t.Fatal(err)
	}
	<-started // guaranteed active before the queue fills

	// 1 active + 3 queued = 3 of 5 = 60%. Not near capacity yet.
	_ = q.Submit(context.Background(), "https://example.com/1", start)
	_ = q.Submit(context.Background(), "https://example.com/2", start)
	_ = q.Submit(context.Background(), "https://example.com/3", start)
	st := q.Status()
	if st.NearCapacity {
		t.Errorf("NearCapacity = true at 60%%, want false")
	}

	// 1 active + 4 queued = 4 of 5 = 80%. Near capacity.
	_ = q.Submit(context.Background(), "https://example.com/4", start)
	st = q.Status()
	if !st.NearCapacity {
		t.Errorf("NearCapacity = false at 80%%, want true")
	}
	if st.Saturated {
		t.Errorf("Saturated = true at 80%%, want false")
	}
	q.Close()
}

func TestQueueSaturatedAt100Percent(t *testing.T) {
	q := NewQueue("gallery_dl_queue", 1, 4)
	started := make(chan struct{})
	start := func(ctx context.Context) error { close(started); <-ctx.Done(); return nil }

	// 1 active + 4 queued = 4 of 4 = 100% saturated.
	_ = q.Submit(context.Background(), "https://example.com/0", start)
	<-started
	for i := 1; i <= 4; i++ {
		_ = q.Submit(context.Background(), fmt.Sprintf("https://example.com/%d", i), start)
	}
	st := q.Status()
	if !st.Saturated {
		t.Errorf("Saturated = false at 100%%, want true")
	}
	if !st.NearCapacity {
		t.Errorf("NearCapacity = false at 100%%, want true")
	}
	q.Close()
}

func TestQueueFullRejects(t *testing.T) {
	q := NewQueue("test", 1, 2)
	started := make(chan struct{})
	start := func(ctx context.Context) error { close(started); <-ctx.Done(); return nil }
	_ = q.Submit(context.Background(), "https://example.com/0", start)
	<-started
	_ = q.Submit(context.Background(), "https://example.com/1", start)
	_ = q.Submit(context.Background(), "https://example.com/2", start)
	// Channel full: 1 active + 2 queued = capacity=2 → saturated → next submit rejects.
	err := q.Submit(context.Background(), "https://example.com/3", start)
	if !errors.Is(err, ErrQueueFull) {
		t.Fatalf("want ErrQueueFull, got %v", err)
	}
	q.Close()
}

// --- CookieCache -----------------------------------------------------------

func TestCookieCacheSingleWriteAcrossManyRequests(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".cookies")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	merged := "# Netscape HTTP Cookie File\n.instagram.com\tTRUE\t/\tTRUE\t0\tguest_cookie\tguest-row\n"
	writeFile(t, filepath.Join(dir, "cookies-active.txt"), merged)

	cc := NewCookieCache(root)
	for i := 0; i < 50; i++ {
		ran, err := cc.SyncIfNeeded()
		if err != nil {
			t.Fatalf("sync %d: %v", i, err)
		}
		if i == 0 && !ran {
			t.Fatal("first call must sync")
		}
		if i > 0 && ran {
			t.Fatalf("call %d re-synced without mtime change", i)
		}
	}

	// One write: the provider file exists exactly once, with the guest row.
	out, err := os.ReadFile(filepath.Join(dir, "instagram-cookies.txt"))
	if err != nil {
		t.Fatalf("provider file missing: %v", err)
	}
	if !strings.Contains(string(out), "guest-row") {
		t.Fatalf("provider file missing synced row:\n%s", out)
	}

	// Touch the merged source: next call re-syncs once, then goes quiet again.
	touchMTime(t, filepath.Join(dir, "cookies-active.txt"), 2*time.Second)
	merged2 := strings.Replace(merged, "guest-row", "refreshed-row", 1)
	writeFile(t, filepath.Join(dir, "cookies-active.txt"), merged2)
	ran, err := cc.SyncIfNeeded()
	if err != nil || !ran {
		t.Fatalf("mtime change must re-sync: ran=%v err=%v", ran, err)
	}
	out, _ = os.ReadFile(filepath.Join(dir, "instagram-cookies.txt"))
	if strings.Contains(string(out), "guest-row") || !strings.Contains(string(out), "refreshed-row") {
		t.Fatalf("provider file not refreshed:\n%s", out)
	}
	ran, _ = cc.SyncIfNeeded()
	if ran {
		t.Fatal("second call after touch must not re-sync")
	}
}

func TestCookieCacheSkipsLoginSessionFiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".cookies")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Existing provider file holds a real login row: sync must not downgrade it.
	writeFile(t, filepath.Join(dir, "instagram-cookies.txt"),
		".instagram.com\tTRUE\t/\tTRUE\t0\tsessionid\treal-login\n")
	merged := "# Netscape HTTP Cookie File\n.instagram.com\tTRUE\t/\tTRUE\t0\tds_user_id\tguest\n"
	writeFile(t, filepath.Join(dir, "cookies.txt"), merged)

	cc := NewCookieCache(root)
	if _, err := cc.SyncIfNeeded(); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(filepath.Join(dir, "instagram-cookies.txt"))
	if !strings.Contains(string(out), "real-login") || strings.Contains(string(out), "guest") {
		t.Fatalf("login session was overwritten:\n%s", out)
	}
}

func TestCookieCacheNoSourcesIsNoop(t *testing.T) {
	cc := NewCookieCache(t.TempDir())
	ran, err := cc.SyncIfNeeded()
	if err != nil {
		t.Fatalf("no sources must not error: %v", err)
	}
	if ran {
		t.Fatal("no sources must not sync")
	}
}

// --- yt-dlp args -----------------------------------------------------------

func TestBuildYTDLPArgsCommonFlags(t *testing.T) {
	args := BuildYTDLPArgs("https://example.com/watch?v=1", t.TempDir(), YTDLPOptions{})
	for _, want := range []string{"--no-playlist", "--max-filesize", "150M", "--ignore-config"} {
		if !contains(args, want) {
			t.Errorf("missing %q in %v", want, args)
		}
	}
	// Output template points at the confined temp dir.
	for i, a := range args {
		if a == "--paths" && args[i+1] == "" {
			t.Error("--paths must be set")
		}
	}
	if got := args[len(args)-1]; got != "https://example.com/watch?v=1" {
		t.Errorf("input must be last arg, got %q", got)
	}
}

func TestBuildYTDLPArgsAudio(t *testing.T) {
	args := BuildYTDLPArgs("https://example.com/watch?v=1", t.TempDir(), YTDLPOptions{Kind: "audio"})
	for _, want := range []string{"-f", "bestaudio/best", "-x", "--audio-format", "m4a", "--audio-quality", "5"} {
		if !contains(args, want) {
			t.Errorf("missing %q in %v", want, args)
		}
	}
	if contains(args, "--merge-output-format") {
		t.Errorf("audio must not carry video merge flag: %v", args)
	}
}

func TestBuildYTDLPArgsYouTube(t *testing.T) {
	args := BuildYTDLPArgs("https://www.youtube.com/watch?v=abc", t.TempDir(), YTDLPOptions{MaxHeight: 1080})
	if !contains(args, "--extractor-args") {
		t.Errorf("YouTube must carry --extractor-args: %v", args)
	}
	if !contains(args, "--merge-output-format") {
		t.Errorf("YouTube video must carry --merge-output-format: %v", args)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "height<=1080") {
		t.Errorf("max height cap not applied: %s", joined)
	}
}

func TestBuildYTDLPArgsNonYouTubeVideo(t *testing.T) {
	args := BuildYTDLPArgs("https://vimeo.com/123", t.TempDir(), YTDLPOptions{MaxHeight: 480})
	if contains(args, "--extractor-args") {
		t.Errorf("non-YouTube must not carry --extractor-args: %v", args)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "height<=480") {
		t.Errorf("max height cap not applied: %s", joined)
	}
	if contains(args, "--merge-output-format") {
		t.Errorf("non-YouTube must not force mp4 merge: %v", args)
	}
}

func TestBuildYTDLPArgsProxyAndCookies(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "cookies-active.txt"), "# c\n")
	args := BuildYTDLPArgs("https://example.com/x", t.TempDir(), YTDLPOptions{
		CookiesDir: dir,
		ProxyURL:   "http://proxy.local:8080",
	})
	if !contains(args, "--proxy") || !contains(args, "http://proxy.local:8080") {
		t.Errorf("--proxy flag missing: %v", args)
	}
	if !contains(args, "--cookies") {
		t.Errorf("--cookies flag missing: %v", args)
	}
}

// --- gallery-dl args -------------------------------------------------------

func TestBuildGalleryDLArgsCommonFlags(t *testing.T) {
	args := BuildGalleryDLArgs("https://example.com/g", t.TempDir(), GalleryDLOptions{MaxItems: 5})
	for _, want := range []string{
		"--ignore-config", "--no-part", "--no-mtime",
		"--filesize-max", "150M",
		"--range", "1-5",
		"--directory",
		"--filename", "{category}_{id}_{num}.{extension}",
	} {
		if !contains(args, want) {
			t.Errorf("missing %q in %v", want, args)
		}
	}
	if got := args[len(args)-1]; got != "https://example.com/g" {
		t.Errorf("input must be last arg, got %q", got)
	}
}

func TestBuildGalleryDLArgsProxyAndCookies(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "cookies.txt"), "# c\n")
	args := BuildGalleryDLArgs("https://example.com/g", t.TempDir(), GalleryDLOptions{
		CookiesDir: dir,
		ProxyURL:   "http://proxy.local:8080",
	})
	if !contains(args, "--proxy") || !contains(args, "http://proxy.local:8080") {
		t.Errorf("--proxy flag missing: %v", args)
	}
	if !contains(args, "--cookies") {
		t.Errorf("--cookies flag missing: %v", args)
	}
}

// --- runner execution + error classification -------------------------------

func TestYTDLPRunnerRunCapturesPrintedFile(t *testing.T) {
	dir := t.TempDir()
	outPath := filepath.Join(dir, "title-id.mp4")
	fe := &fakeExec{stdout: ytdlpFilePrefix + outPath + "\n"}
	r := YTDLPRunner{}
	p, err := r.Run(context.Background(), fe, "https://example.com/x", dir, YTDLPOptions{})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if p != outPath {
		t.Fatalf("path = %q, want %q", p, outPath)
	}
	call := fe.lastCall()
	if call.Binary != YTDLPBinary {
		t.Errorf("binary = %q", call.Binary)
	}
	if !contains(call.Args, "--no-playlist") {
		t.Errorf("args missing --no-playlist: %v", call.Args)
	}
	if call.Timeout != ytdlpTimeoutMs {
		t.Errorf("timeout = %d, want %d", call.Timeout, ytdlpTimeoutMs)
	}
}

func TestGalleryDLRunnerRunCapturesPrintedFile(t *testing.T) {
	dir := t.TempDir()
	outPath := filepath.Join(dir, "cat_1_1.jpg")
	fe := &fakeExec{stdout: galleryDLFilePrefix + outPath + "\n"}
	r := GalleryDLRunner{}
	p, err := r.Run(context.Background(), fe, "https://example.com/g", dir, GalleryDLOptions{})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if p != outPath {
		t.Fatalf("path = %q, want %q", p, outPath)
	}
	call := fe.lastCall()
	if call.Binary != GalleryDLBinary {
		t.Errorf("binary = %q", call.Binary)
	}
	if !contains(call.Args, "--no-part") {
		t.Errorf("args missing --no-part: %v", call.Args)
	}
	if call.Timeout != galleryDLTimeoutMs {
		t.Errorf("timeout = %d, want %d", call.Timeout, galleryDLTimeoutMs)
	}
}

func TestRunnerRejectsPathOutsideTempDir(t *testing.T) {
	fe := &fakeExec{stdout: galleryDLFilePrefix + "/etc/passwd\n"}
	_, err := GalleryDLRunner{}.Run(context.Background(), fe, "https://example.com/g", t.TempDir(), GalleryDLOptions{})
	if err == nil || !strings.Contains(err.Error(), "no output file found") {
		t.Fatalf("printed path outside temp dir must be rejected, got %v", err)
	}
}

func TestClassifyYTDLPError(t *testing.T) {
	cases := []struct {
		in   error
		want error
	}{
		{fmt.Errorf("ERROR: Unsupported URL '%s'", "x"), ErrUnsupportedURL},
		{fmt.Errorf("file is larger than max-filesize (150M)"), ErrFileTooLarge},
		{fmt.Errorf("unable to download webpage: timeout"), ErrTimeout},
		{fmt.Errorf("exec: %w", os.ErrNotExist), ErrSubprocessFailed},
	}
	for _, c := range cases {
		got := classifyYTDLPError(c.in)
		if !errors.Is(got, c.want) {
			t.Errorf("classify(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestClassifyGalleryDLError(t *testing.T) {
	if got := classifyGalleryDLError(fmt.Errorf("429 Too Many Requests")); !errors.Is(got, ErrRateLimited) {
		t.Errorf("429 must classify rate-limited, got %v", got)
	}
	if got := classifyGalleryDLError(fmt.Errorf("gallery-dl timeout after 60s")); !errors.Is(got, ErrTimeout) {
		t.Errorf("timeout must classify timeout, got %v", got)
	}
}

// --- binary verifier -------------------------------------------------------

func TestVerifyBinaryChecksum(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "yt-dlp.exe")
	writeFile(t, bin, "fake-binary-content")

	if err := VerifyBinary(context.Background(), bin, ""); err != nil {
		t.Fatalf("no-pin verify: %v", err)
	}
	if err := VerifyBinary(context.Background(), filepath.Join(dir, "missing"), ""); err == nil {
		t.Fatal("missing binary must fail")
	}
	// Correct pin.
	sum := sha256File(t, bin)
	if err := VerifyBinary(context.Background(), bin, sum); err != nil {
		t.Fatalf("matching pin: %v", err)
	}
	// Tampered / wrong pin.
	if err := VerifyBinary(context.Background(), bin, strings.Repeat("0", 64)); err == nil {
		t.Fatal("wrong pin must fail")
	}
	// A directory is not a binary.
	if err := VerifyBinary(context.Background(), dir, ""); err == nil {
		t.Fatal("directory must fail")
	}
}

// TestQueueCloseIdempotentAndDrains proves Close drains pending jobs, workers
// exit, double-Close is safe (Shutdown + shutdownQuiet can both fire), and
// Submit after Close rejects instead of send-on-closed-channel panicking.
func TestQueueCloseIdempotentAndDrains(t *testing.T) {
	q := NewQueue("test", 1, 5)
	ran := make(chan struct{}, 2)
	submit := func() {
		if err := q.Submit(context.Background(), "https://example.com/f", func(ctx context.Context) error {
			ran <- struct{}{}
			return nil
		}); err != nil {
			t.Fatalf("submit: %v", err)
		}
	}
	submit() // runs immediately
	submit() // queues behind it
	q.Close()
	q.Close() // idempotent

	for range 2 {
		select {
		case <-ran:
		case <-time.After(2 * time.Second):
			t.Fatal("pending job not drained after Close")
		}
	}
	if !q.Closed() {
		t.Fatal("Closed() = false after Close")
	}
	err := q.Submit(context.Background(), "https://example.com/f", func(context.Context) error { return nil })
	if err == nil {
		t.Fatal("Submit after Close succeeded; want rejection")
	}
}
