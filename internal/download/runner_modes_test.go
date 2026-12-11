package download

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// argValue returns the value following flag and whether the flag was present.
func argValue(args []string, flag string) (string, bool) {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

// mutatingCookieExec simulates a CLI that rewrites its --cookies jar in place.
type mutatingCookieExec struct {
	out    string // yt-dlp printed output path, when set
	path   string // cookie path the runner actually passed
	before string // copy content before the simulated mutation
}

func (e *mutatingCookieExec) Run(_ context.Context, opts ExecOptions) (string, string, error) {
	for i, a := range opts.Args {
		if a == "--cookies" && i+1 < len(opts.Args) {
			p := opts.Args[i+1]
			body, _ := os.ReadFile(p)
			e.path, e.before = p, string(body)
			_ = os.WriteFile(p, []byte("MUTATED"), 0o600)
		}
	}
	if e.out != "" {
		return ytdlpFilePrefix + e.out + "\n", "", nil
	}
	return "", "", nil
}

// TestRunnerCopiesCookieJarToTempDir proves yt-dlp gets a private copy: the
// fake CLI mutates that copy, while the master jar stays byte-identical.
func TestRunnerCopiesCookieJarToTempDir(t *testing.T) {
	masterDir := t.TempDir()
	master := filepath.Join(masterDir, "cookies.txt")
	writeFile(t, master, "MASTER")

	dir := t.TempDir()
	out := filepath.Join(dir, "v.mp4")
	writeFile(t, out, "x")

	fe := &mutatingCookieExec{out: out}
	if _, err := (YTDLPRunner{}).Run(context.Background(), fe, "https://example.com/v", dir, YTDLPOptions{CookieFile: master}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if fe.path == "" {
		t.Fatal("runner passed no cookie file")
	}
	if fe.path == master {
		t.Fatal("runner handed the master jar directly to the CLI")
	}
	if rel, err := filepath.Rel(dir, fe.path); err != nil || strings.HasPrefix(rel, "..") {
		t.Fatalf("cookie copy %q is not inside tempDir %q", fe.path, dir)
	}
	if fe.before != "MASTER" {
		t.Fatalf("copy content = %q, want MASTER", fe.before)
	}
	if got, _ := os.ReadFile(master); string(got) != "MASTER" {
		t.Fatalf("master jar mutated: %q", got)
	}
	info, err := os.Stat(fe.path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("cookie copy mode = %o, want 0600", info.Mode().Perm())
	}
}

// TestGalleryRunnerCopiesCookieJar proves gallery-dl also receives a private
// copy, not the master jar.
func TestGalleryRunnerCopiesCookieJar(t *testing.T) {
	master := filepath.Join(t.TempDir(), "cookies.txt")
	writeFile(t, master, "MASTER")

	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "cat_1_1.jpg"), "img")

	fe := &mutatingCookieExec{}
	if _, err := (GalleryDLRunner{}).Run(context.Background(), fe, "https://example.com/g", dir, GalleryDLOptions{CookieFile: master}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if fe.path == "" || fe.path == master {
		t.Fatalf("gallery runner cookie path = %q", fe.path)
	}
	if got, _ := os.ReadFile(master); string(got) != "MASTER" {
		t.Fatalf("master jar mutated: %q", got)
	}
}

// TestRunnerDisabledModesDropCookieAndProxy proves DisableCookies wins over an
// explicit jar and DisableProxy leaves no proxy value or inherited env.
func TestRunnerDisabledModesDropCookieAndProxy(t *testing.T) {
	cookie := filepath.Join(t.TempDir(), "cookies.txt")
	writeFile(t, cookie, "MASTER")
	const proxy = "http://proxy.local:8080"

	dir := t.TempDir()
	out := filepath.Join(dir, "v.mp4")
	writeFile(t, out, "x")
	fe := &fakeExec{stdout: ytdlpFilePrefix + out + "\n"}
	if _, err := (YTDLPRunner{}).Run(context.Background(), fe, "https://example.com/v", dir, YTDLPOptions{
		CookieFile: cookie, ProxyURL: proxy, DisableCookies: true, DisableProxy: true,
	}); err != nil {
		t.Fatalf("run: %v", err)
	}
	call := fe.lastCall()
	if slices.Contains(call.Args, "--cookies") {
		t.Errorf("disabled cookies still passed --cookies: %v", call.Args)
	}
	if slices.Contains(call.Args, proxy) {
		t.Errorf("disabled proxy still passed the proxy URL: %v", call.Args)
	}
	if v, ok := argValue(call.Args, "--proxy"); !ok || v != "" {
		t.Errorf("yt-dlp must get an explicit empty --proxy, got %q (present=%v)", v, ok)
	}
	if !call.DisableProxy || call.ProxyURL != "" {
		t.Errorf("exec opts DisableProxy=%v ProxyURL=%q", call.DisableProxy, call.ProxyURL)
	}

	gdir := t.TempDir()
	writeFile(t, filepath.Join(gdir, "cat_1_1.jpg"), "img")
	gfe := &fakeExec{}
	if _, err := (GalleryDLRunner{}).Run(context.Background(), gfe, "https://example.com/g", gdir, GalleryDLOptions{
		CookieFile: cookie, ProxyURL: proxy, DisableCookies: true, DisableProxy: true,
	}); err != nil {
		t.Fatalf("gallery run: %v", err)
	}
	gcall := gfe.lastCall()
	if slices.Contains(gcall.Args, "--cookies") {
		t.Errorf("disabled gallery cookies still passed --cookies: %v", gcall.Args)
	}
	if slices.Contains(gcall.Args, proxy) {
		t.Errorf("disabled gallery proxy still passed the proxy URL: %v", gcall.Args)
	}
	if !slices.Contains(gcall.Args, "extractor.proxy-env=false") {
		t.Errorf("gallery must disable proxy env lookup: %v", gcall.Args)
	}
	if !gcall.DisableProxy || gcall.ProxyURL != "" {
		t.Errorf("gallery exec opts DisableProxy=%v ProxyURL=%q", gcall.DisableProxy, gcall.ProxyURL)
	}
}

// TestResolveCookieFileDisableCookies proves the explicit CookieFile is dropped
// too, not just the directory lookup.
func TestResolveCookieFileDisableCookies(t *testing.T) {
	master := filepath.Join(t.TempDir(), "cookies.txt")
	writeFile(t, master, "MASTER")
	if got := ResolveCookieFile("https://example.com/v", YTDLPOptions{CookieFile: master, DisableCookies: true}, true); got != "" {
		t.Fatalf("ResolveCookieFile = %q, want empty", got)
	}
}

// TestNoRetryFlags proves NoRetry pins zero retries while defaults stay at the
// historical values.
func TestNoRetryFlags(t *testing.T) {
	args := BuildYTDLPArgs("https://example.com/v", t.TempDir(), YTDLPOptions{NoRetry: true})
	if v, _ := argValue(args, "--retries"); v != "0" {
		t.Errorf("yt --retries = %q, want 0", v)
	}
	if v, _ := argValue(args, "--fragment-retries"); v != "0" {
		t.Errorf("yt --fragment-retries = %q, want 0", v)
	}
	if v, ok := argValue(args, "--extractor-retries"); !ok || v != "0" {
		t.Errorf("yt --extractor-retries = %q (present=%v), want 0", v, ok)
	}
	def := BuildYTDLPArgs("https://example.com/v", t.TempDir(), YTDLPOptions{})
	if v, _ := argValue(def, "--retries"); v != "2" {
		t.Errorf("default yt --retries = %q, want 2", v)
	}
	if _, ok := argValue(def, "--extractor-retries"); ok {
		t.Errorf("default yt must not pin --extractor-retries: %v", def)
	}

	gargs := BuildGalleryDLArgs("https://example.com/g", t.TempDir(), GalleryDLOptions{NoRetry: true})
	if v, _ := argValue(gargs, "--retries"); v != "0" {
		t.Errorf("gallery --retries = %q, want 0", v)
	}
	gdef := BuildGalleryDLArgs("https://example.com/g", t.TempDir(), GalleryDLOptions{})
	if v, _ := argValue(gdef, "--retries"); v != "1" {
		t.Errorf("default gallery --retries = %q, want 1", v)
	}
}

// TestCopyCookieJarRejectsOversized proves the 1 MiB cap is enforced with a
// preserved cause.
func TestCopyCookieJarRejectsOversized(t *testing.T) {
	src := filepath.Join(t.TempDir(), "big.txt")
	writeFile(t, src, strings.Repeat("x", maxCookieJarBytes+1))
	dest := t.TempDir()
	if _, err := copyCookieJar(src, dest); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("err = %v, want ErrFileTooLarge", err)
	}
	if entries, _ := os.ReadDir(dest); len(entries) != 0 {
		t.Fatalf("rejected jar left %d files in tempDir", len(entries))
	}
}

// TestCopyCookieJarRejectsNonRegular proves directories are not copied.
func TestCopyCookieJarRejectsNonRegular(t *testing.T) {
	dest := t.TempDir()
	if _, err := copyCookieJar(t.TempDir(), dest); !errors.Is(err, errCookieNotRegular) {
		t.Fatalf("err = %v, want errCookieNotRegular", err)
	}
	if entries, _ := os.ReadDir(dest); len(entries) != 0 {
		t.Fatalf("rejected jar left %d files in tempDir", len(entries))
	}
}

// TestCopyCookieJarRejectsSymlink proves a symlinked jar is rejected instead of
// followed (the master must not be reachable through the copy path).
func TestCopyCookieJarRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.txt")
	writeFile(t, target, "MASTER")
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	dest := t.TempDir()
	if _, err := copyCookieJar(link, dest); !errors.Is(err, errCookieNotRegular) {
		t.Fatalf("err = %v, want errCookieNotRegular", err)
	}
	if entries, _ := os.ReadDir(dest); len(entries) != 0 {
		t.Fatalf("rejected jar left %d files in tempDir", len(entries))
	}
}

// TestCopyCookieJarMissingCausePreserved proves a vanished/unreadable source
// surfaces the real filesystem cause.
func TestCopyCookieJarMissingCausePreserved(t *testing.T) {
	_, err := copyCookieJar(filepath.Join(t.TempDir(), "missing.txt"), t.TempDir())
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist", err)
	}
}

// TestRunnerConfiguredProxyStillPasses proves a normal explicit proxy keeps
// working alongside the new disable switch.
func TestRunnerConfiguredProxyStillPasses(t *testing.T) {
	const proxy = "http://proxy.local:8080"
	dir := t.TempDir()
	out := filepath.Join(dir, "v.mp4")
	writeFile(t, out, "x")
	fe := &fakeExec{stdout: ytdlpFilePrefix + out + "\n"}
	if _, err := (YTDLPRunner{}).Run(context.Background(), fe, "https://example.com/v", dir, YTDLPOptions{ProxyURL: proxy}); err != nil {
		t.Fatalf("run: %v", err)
	}
	call := fe.lastCall()
	if call.ProxyURL != proxy {
		t.Errorf("exec ProxyURL = %q, want %q", call.ProxyURL, proxy)
	}
	if v, _ := argValue(call.Args, "--proxy"); v != proxy {
		t.Errorf("yt --proxy = %q, want %q", v, proxy)
	}
}

// TestSystemExecDisableProxyStripsChildEnv runs a real child that prints its
// proxy variables, proving DisableProxy strips inherited values and pins
// NO_PROXY=* without touching the parent process environment.
func TestSystemExecDisableProxyStripsChildEnv(t *testing.T) {
	for _, k := range []string{
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
		"http_proxy", "https_proxy", "all_proxy", "no_proxy",
	} {
		t.Setenv(k, "http://parent:1")
	}
	out, _, err := SystemExec{}.Run(context.Background(), ExecOptions{
		Binary:       os.Args[0],
		Args:         []string{"-test.run=TestSystemExecHelper"},
		Env:          []string{"RHIN_EXEC_HELPER=env"},
		DisableProxy: true,
		Timeout:      30_000,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if strings.Contains(out, "parent:1") {
		t.Fatalf("child inherited proxy env:\n%s", out)
	}
	if !strings.Contains(out, "NO_PROXY=*") || !strings.Contains(out, "no_proxy=*") {
		t.Fatalf("child missing NO_PROXY=*:\n%s", out)
	}
}

// TestSystemExecExplicitProxyBeatsAmbient proves an inherited NO_PROXY=* or
// ALL_PROXY=bad cannot bypass the explicitly configured proxy.
func TestSystemExecExplicitProxyBeatsAmbient(t *testing.T) {
	for _, k := range []string{
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
		"http_proxy", "https_proxy", "all_proxy", "no_proxy",
	} {
		t.Setenv(k, "http://ambient:1")
	}
	for _, k := range []string{"ALL_PROXY", "all_proxy"} {
		t.Setenv(k, "socks5://bad:1")
	}
	for _, k := range []string{"NO_PROXY", "no_proxy"} {
		t.Setenv(k, "*")
	}
	const proxy = "http://configured:8080"
	out, _, err := SystemExec{}.Run(context.Background(), ExecOptions{
		Binary:   os.Args[0],
		Args:     []string{"-test.run=TestSystemExecHelper"},
		Env:      []string{"RHIN_EXEC_HELPER=env"},
		ProxyURL: proxy,
		Timeout:  30_000,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, k := range []string{
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY",
		"http_proxy", "https_proxy", "all_proxy",
	} {
		if !strings.Contains(out, k+"="+proxy) {
			t.Errorf("child %s did not get configured proxy:\n%s", k, out)
		}
	}
	if !strings.Contains(out, "NO_PROXY=\n") || !strings.Contains(out, "no_proxy=\n") {
		t.Fatalf("explicit proxy must clear NO_PROXY:\n%s", out)
	}
	if strings.Contains(out, "ambient:1") || strings.Contains(out, "bad:1") {
		t.Fatalf("ambient proxy survived explicit configuration:\n%s", out)
	}
}
