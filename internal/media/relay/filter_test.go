// filter_test.go — offline proofs for the ffmpeg filter boundary: the exact v1
// `-vf` chain, argv layout, pre-spawn image validation, output cap and full
// JPEG decode, cancellation cause, cleanup, and no raw stderr in errors.
//
// The fake ffmpeg is the test binary itself, re-executed through a tiny
// per-OS wrapper script (`.bat` on Windows, `.sh` elsewhere), so the argv,
// output-cap, cancellation and cleanup cases run on every platform with no
// real ffmpeg and no network.
package relay

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestPinkGreenVFMatchesV1(t *testing.T) {
	want := "format=gray,lutrgb=r='255*pow(val/255,0.6)':g='100+(5*pow(val/255,0.6))':b='180*pow(val/255,0.6)'"
	if PinkGreenVF != want {
		t.Fatalf("PinkGreenVF = %q, want %q", PinkGreenVF, want)
	}
}

func TestFilterArgsLayout(t *testing.T) {
	args := FilterArgs(PinkGreenVF)
	// Discrete elements (a single quoted chain survives as ONE argv entry).
	if len(args) != 6 || args[0] != "-vf" || args[1] != PinkGreenVF || args[2] != "-frames:v" || args[3] != "1" || args[5] != "mjpeg" {
		t.Fatalf("FilterArgs = %v", args)
	}
}

func TestApplyFilterRejectsBadInput(t *testing.T) {
	r := FilterRunner{Bin: "ffmpeg", TempRoot: t.TempDir()}
	if _, err := r.ApplyFilter(context.Background(), nil, PinkGreenVF); err == nil {
		t.Fatal("empty input must fail")
	}
	if _, err := r.ApplyFilter(context.Background(), []byte("x"), "  "); err == nil {
		t.Fatal("empty filter must fail")
	}
}

// ── self-executable fake ffmpeg ─────────────────────────────────────────────

// TestRelayFilterHelper is the child process the wrapper script launches. It
// records the argv it received and produces the output its mode asks for.
func TestRelayFilterHelper(t *testing.T) {
	if os.Getenv("RELAY_FILTER_HELPER") != "1" {
		t.Skip("helper process only")
	}
	// Grandchild mode: hold the inherited stderr pipe open without writing, so a
	// Configure'd parent must close the pipe via WaitDelay instead of blocking.
	if os.Getenv("RELAY_GRANDCHILD") == "1" {
		time.Sleep(15 * time.Second)
		os.Exit(0)
	}
	// Orphan mode: spawn the pipe-holding grandchild, record its pid, then exit
	// immediately so only the grandchild keeps the pipe open.
	if os.Getenv("RELAY_FILTER_MODE") == "orphan" {
		child := exec.Command(os.Args[0], "-test.run=TestRelayFilterHelper", "--", "hold")
		child.Env = append(os.Environ(), "RELAY_GRANDCHILD=1")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr // inherit the parent's pipe
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		if p := os.Getenv("RELAY_GRANDCHILD_PID"); p != "" {
			_ = os.WriteFile(p, []byte(strconv.Itoa(child.Process.Pid)), 0o600)
		}
		os.Exit(0)
	}
	var ffargs []string
	for i, a := range os.Args {
		if a == "--" {
			ffargs = os.Args[i+1:]
			break
		}
	}
	if p := os.Getenv("RELAY_ARGV_OUT"); p != "" {
		_ = os.WriteFile(p, []byte(strings.Join(ffargs, "\n")), 0o600)
	}
	if len(ffargs) == 0 {
		os.Exit(2)
	}
	out := ffargs[len(ffargs)-1]
	switch os.Getenv("RELAY_FILTER_MODE") {
	case "fail":
		// Private-looking stderr that must NEVER surface in the parent error.
		_, _ = os.Stderr.WriteString("secret stderr body C:\\Users\\x\\input.bin\n")
		os.Exit(3)
	case "hang":
		// Long enough to outlive the 300ms test timeout; bounded so a stray
		// grandchild (Windows process tree) cannot stall the suite.
		time.Sleep(3 * time.Second)
		os.Exit(0)
	case "garbage":
		_ = os.WriteFile(out, []byte("definitely not a jpeg"), 0o600)
		os.Exit(0)
	case "huge":
		_ = os.WriteFile(out, make([]byte, MaxFilterOutputBytes+64), 0o600)
		os.Exit(0)
	default: // "jpeg"
		img := image.NewRGBA(image.Rect(0, 0, 8, 8))
		draw.Draw(img, img.Bounds(), &image.Uniform{color.RGBA{R: 255, A: 255}}, image.Point{}, draw.Src)
		f, err := os.Create(out)
		if err != nil {
			os.Exit(2)
		}
		if err := jpeg.Encode(f, img, nil); err != nil {
			os.Exit(2)
		}
		_ = f.Close()
		os.Exit(0)
	}
}

// writeWrapper creates the per-OS launcher that re-executes the test binary as
// a fake ffmpeg, forwarding argv and environment.
func writeWrapper(t *testing.T, dir string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		p := filepath.Join(dir, "fake-ffmpeg.bat")
		script := "@echo off\r\n\"%RELAY_HELPER_BIN%\" -test.run=TestRelayFilterHelper -- %*\r\n"
		if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
			t.Fatalf("write wrapper: %v", err)
		}
		return p
	}
	p := filepath.Join(dir, "fake-ffmpeg.sh")
	script := "#!/bin/sh\nexec \"$RELAY_HELPER_BIN\" -test.run=TestRelayFilterHelper -- \"$@\"\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatalf("write wrapper: %v", err)
	}
	return p
}

func filterTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	draw.Draw(img, img.Bounds(), &image.Uniform{color.RGBA{G: 255, A: 255}}, image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

// newFakeRunner wires a runner whose "ffmpeg" is the wrapper script. TempRoot
// is its own dir so the cleanup assertion sees only staging leftovers.
func newFakeRunner(t *testing.T, mode string) FilterRunner {
	t.Helper()
	binDir := t.TempDir()
	root := t.TempDir()
	t.Setenv("RELAY_HELPER_BIN", os.Args[0])
	t.Setenv("RELAY_FILTER_HELPER", "1")
	t.Setenv("RELAY_FILTER_MODE", mode)
	t.Setenv("RELAY_ARGV_OUT", filepath.Join(binDir, "argv.txt"))
	return FilterRunner{Bin: writeWrapper(t, binDir), Timeout: 10 * time.Second, TempRoot: root}
}

func TestApplyFilterValidatesInputBeforeSpawn(t *testing.T) {
	r := newFakeRunner(t, "jpeg")
	argvOut := os.Getenv("RELAY_ARGV_OUT")
	if _, err := r.ApplyFilter(context.Background(), []byte("this is not an image"), PinkGreenVF); err == nil {
		t.Fatal("undecodable input must fail")
	}
	if _, err := os.Stat(argvOut); err == nil {
		t.Fatal("ffmpeg must not run for an undecodable input")
	}
}

func TestApplyFilterArgvLayoutAndJPEGOutput(t *testing.T) {
	r := newFakeRunner(t, "jpeg")
	argvOut := os.Getenv("RELAY_ARGV_OUT")
	out, err := r.ApplyFilter(context.Background(), filterTestPNG(t), PinkGreenVF)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(out)); err != nil {
		t.Fatalf("output is not a valid JPEG: %v", err)
	}
	raw, err := os.ReadFile(argvOut)
	if err != nil {
		t.Fatalf("read argv: %v", err)
	}
	args := strings.Split(string(raw), "\n")
	has := func(want string) bool {
		for _, a := range args {
			if a == want {
				return true
			}
		}
		return false
	}
	if !has("-protocol_whitelist") || !has("file,pipe") {
		t.Fatalf("argv missing protocol_whitelist: %q", args)
	}
	if !has("-threads") || !has(strconv.Itoa(filterThreads)) {
		t.Fatalf("argv missing thread bound: %q", args)
	}
	if !has("-vf") || !has(PinkGreenVF) {
		t.Fatalf("argv missing the pinkgreen chain: %q", args)
	}
	if !has("-fs") || !has(strconv.Itoa(MaxFilterOutputBytes)) {
		t.Fatalf("argv missing output size cap: %q", args)
	}
	if !has("-i") {
		t.Fatalf("argv missing input flag: %q", args)
	}
	// Cleanup: the staging dir is gone; TempRoot holds no rhinzero-filter-*.
	entries, err := os.ReadDir(r.TempRoot)
	if err != nil {
		t.Fatalf("read temp root: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "rhinzero-filter-") {
			t.Fatalf("staging dir left behind: %s", e.Name())
		}
	}
}

func TestApplyFilterRejectsGarbageOutput(t *testing.T) {
	r := newFakeRunner(t, "garbage")
	_, err := r.ApplyFilter(context.Background(), filterTestPNG(t), PinkGreenVF)
	if err == nil || !strings.Contains(err.Error(), "not a valid JPEG") {
		t.Fatalf("err = %v, want full-decode rejection", err)
	}
}

func TestApplyFilterOutputCap(t *testing.T) {
	r := newFakeRunner(t, "huge")
	_, err := r.ApplyFilter(context.Background(), filterTestPNG(t), PinkGreenVF)
	if err == nil || !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("err = %v, want output-cap error", err)
	}
}

func TestApplyFilterTimeoutKeepsCtxCause(t *testing.T) {
	r := newFakeRunner(t, "hang")
	r.Timeout = 300 * time.Millisecond
	_, err := r.ApplyFilter(context.Background(), filterTestPNG(t), PinkGreenVF)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want wrapped context.DeadlineExceeded", err)
	}
}

func TestApplyFilterCanceledKeepsCtxCause(t *testing.T) {
	r := newFakeRunner(t, "hang")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := r.ApplyFilter(ctx, filterTestPNG(t), PinkGreenVF)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want wrapped context.Canceled", err)
	}
}

func TestApplyFilterHidesStderr(t *testing.T) {
	r := newFakeRunner(t, "fail")
	_, err := r.ApplyFilter(context.Background(), filterTestPNG(t), PinkGreenVF)
	if err == nil {
		t.Fatal("exit-3 helper must fail")
	}
	if strings.Contains(err.Error(), "secret stderr body") {
		t.Fatalf("raw stderr leaked into error: %v", err)
	}
}

// TestApplyFilterBoundsInheritedPipe proves the filter command carries
// proctree.Configure: when the direct child exits but a grandchild keeps the
// stderr pipe open, WaitDelay closes it and Run returns exec.ErrWaitDelay instead
// of blocking until the grandchild exits.
func TestApplyFilterBoundsInheritedPipe(t *testing.T) {
	pidPath := filepath.Join(t.TempDir(), "grandchild.pid")
	t.Setenv("RELAY_GRANDCHILD_PID", pidPath)
	r := newFakeRunner(t, "orphan")
	r.Timeout = 60 * time.Second // long enough that the context is not the cause
	t.Cleanup(func() { killHelperPID(pidPath) })

	start := time.Now()
	_, err := r.ApplyFilter(context.Background(), filterTestPNG(t), PinkGreenVF)
	elapsed := time.Since(start)
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("err = %v, want exec.ErrWaitDelay (inherited pipe must be bounded)", err)
	}
	if elapsed > 12*time.Second {
		t.Fatalf("filter blocked %v on an inherited pipe, want the WaitDelay bound", elapsed)
	}
}

// killHelperPID terminates a helper process recorded by the orphan, so a
// lingering grandchild cannot outlive the test.
func killHelperPID(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}
