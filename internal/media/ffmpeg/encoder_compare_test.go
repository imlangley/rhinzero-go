package ffmpeg

// Static-still encoder comparison harness: Sharp/libvips (resident Node
// worker), cwebp, FFmpeg/libwebp and nativewebp (pure Go), on one fixture set.
//
// Gated by ENCODER_COMPARE=1 so normal test runs stay fast. The driver supplies
// ENCODER_FIXTURES, ENCODER_OUT and ENCODER_V1_ROOT (the v1 checkout whose
// node_modules contains sharp); see benchmarks/node/encoder-worker.mjs.
//
// Two phases per fixture:
//   - full:        each tool decodes the original, stretches to 512x512 and
//                  encodes (its own resampler; label normalization=tool).
//   - encode-only: every tool encodes the same Go-normalized 512x512 PNG
//                  (label normalization=shared-go-512, so pixels are identical).
//
// Timed window = bridge/staging + encode + output-read + common EXIF injection.
// Decode/SSIM/alpha scoring happens outside the window. Sharp reports inner_ms
// measured inside the worker so Node startup/IPC is not confused with the
// engine. Lossy q80 cases are NOT equal quality; SSIM is reported to show that.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/HugoSmits86/nativewebp"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/media/sticker"
)

// Bounds: 16 MiB input/output, 48 MiB protocol line, 512px side, 60s per job.
const (
	encInputCap   = 16 << 20
	encOutputCap  = 16 << 20
	encLineCap    = 48 << 20
	encSide       = 512
	encJobTimeout = 60 * time.Second
)

// encFixtures are the five same-stills shared with the existing media matrix.
var encFixtures = []string{
	"static-photo.jpg",
	"static-detail.png",
	"static-flat.png",
	"static-text.png",
	"static-alpha.png",
}

type encRow struct {
	Host          string         `json:"host"`
	Tool          string         `json:"tool"`
	Case          string         `json:"case"`
	Kind          string         `json:"kind"`
	Phase         string         `json:"phase"`
	Fixture       string         `json:"fixture"`
	Run           int            `json:"run"`
	MS            float64        `json:"ms"`
	InnerMS       float64        `json:"inner_ms,omitempty"`
	Bytes         int            `json:"bytes,omitempty"`
	RawBytes      int            `json:"raw_bytes,omitempty"`
	Width         int            `json:"width,omitempty"`
	Height        int            `json:"height,omitempty"`
	SSIM          float64        `json:"ssim,omitempty"`
	AlphaMAE      float64        `json:"alpha_mae,omitempty"`
	VisibleExact  int            `json:"visible_exact,omitempty"`
	VisibleTotal  int            `json:"visible_total,omitempty"`
	Normalization string         `json:"normalization,omitempty"`
	Extra         map[string]any `json:"extra,omitempty"`
	OK            bool           `json:"ok"`
	Error         string         `json:"error,omitempty"`
}

type encEnv struct {
	fixtures string
	out      string
	host     string
	v1root   string
	runs     int
	jsonl    *os.File
	saved    map[string]bool
	failures int
}

func encSetup(t *testing.T) *encEnv {
	t.Helper()
	if os.Getenv("ENCODER_COMPARE") == "" {
		t.Skip("set ENCODER_COMPARE=1 to run the encoder comparison")
	}
	fixtures := os.Getenv("ENCODER_FIXTURES")
	out := os.Getenv("ENCODER_OUT")
	if fixtures == "" || out == "" {
		t.Fatal("ENCODER_FIXTURES and ENCODER_OUT are required")
	}
	runs := 5
	if raw := os.Getenv("ENCODER_RUNS"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			runs = n
		}
	}
	host := os.Getenv("ENCODER_HOST")
	if host == "" {
		host = "benchmark-vps" // public-safe label; never the operator hostname
	}
	v1root := os.Getenv("ENCODER_V1_ROOT")
	if v1root == "" {
		v1root = "/opt/rhinzero"
	}
	if err := os.MkdirAll(filepath.Join(out, "samples"), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(out, "encoder-compare.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return &encEnv{fixtures: fixtures, out: out, host: host, v1root: v1root, runs: runs, jsonl: f, saved: map[string]bool{}}
}

func (e *encEnv) emit(row encRow) {
	raw, err := json.Marshal(row)
	if err != nil {
		return
	}
	_, _ = e.jsonl.Write(append(raw, '\n'))
}

func (e *encEnv) failRow(tool, name, phase, fixture string, run int, err error) {
	e.failures++
	e.emit(encRow{Host: e.host, Tool: tool, Case: name, Phase: phase, Fixture: fixture, Run: run, OK: false, Error: err.Error()})
}

// encCase is one (tool, config) pair; run returns raw (pre-EXIF) bytes.
type encCase struct {
	tool string
	name string
	kind string
	run  func(ctx context.Context, phase string, input []byte) (raw []byte, innerMS float64, extra map[string]any, err error)
}

func isFull(phase string) bool { return phase == "full" }

// encCases builds only the cases whose tool is available.
func encCases(w *encWorker, runner *Runner, cwebpBin string, haveFFmpeg, haveCwebp bool) []encCase {
	var cases []encCase
	if w != nil {
		cases = append(cases,
			encCase{tool: "sharp", name: "sharp-lossy-q80", kind: "lossy", run: func(ctx context.Context, phase string, input []byte) ([]byte, float64, map[string]any, error) {
				resize := 0
				if isFull(phase) {
					resize = encSide
				}
				raw, inner, err := w.encode(ctx, input, resize, false, 80)
				return raw, inner, map[string]any{"quality": 80, "resize": resize}, err
			}},
			encCase{tool: "sharp", name: "sharp-lossless", kind: "lossless", run: func(ctx context.Context, phase string, input []byte) ([]byte, float64, map[string]any, error) {
				resize := 0
				if isFull(phase) {
					resize = encSide
				}
				raw, inner, err := w.encode(ctx, input, resize, true, 0)
				return raw, inner, map[string]any{"lossless": true, "resize": resize}, err
			}},
		)
	}
	if haveCwebp {
		mk := func(name, kind string, lossless bool, quality, method, z int) encCase {
			return encCase{tool: "cwebp", name: name, kind: kind, run: func(ctx context.Context, phase string, input []byte) ([]byte, float64, map[string]any, error) {
				args := cwebpArgs(isFull(phase), lossless, "", quality, method, z)
				raw, err := runCLI(ctx, cwebpBin, input, func(in, out string) []string {
					return append(args, in, "-o", out)
				})
				return raw, 0, map[string]any{"args": args}, err
			}}
		}
		cases = append(cases,
			mk("cwebp-lossy-q80-m4", "lossy", false, 80, 4, -1),
			mk("cwebp-lossless-z0", "lossless", true, 0, 0, 0),
			mk("cwebp-lossless-z6", "lossless", true, 0, 0, 6),
		)
	}
	if haveFFmpeg {
		mk := func(name, kind, variant string) encCase {
			return encCase{tool: "ffmpeg", name: name, kind: kind, run: func(ctx context.Context, phase string, input []byte) ([]byte, float64, map[string]any, error) {
				args := ffmpegArgs(isFull(phase), variant)
				raw, err := runner.run(ctx, bytes.NewReader(input), args...)
				return raw, 0, map[string]any{"variant": variant}, err
			}}
		}
		// icon mirrors EncodeImageToWebP (production); none-m4 keeps an
		// explicit method after "preset none".
		cases = append(cases,
			mk("ffmpeg-lossy-q80-icon", "lossy", "icon"),
			mk("ffmpeg-lossy-q80-none-m4", "lossy", "none-m4"),
			mk("ffmpeg-lossless-m0", "lossless", "lossless-m0"),
		)
	}
	nw := func(name, level string, lvl nativewebp.CompressionLevel) encCase {
		return encCase{tool: "nativewebp", name: name, kind: "lossless", run: func(ctx context.Context, phase string, input []byte) ([]byte, float64, map[string]any, error) {
			img, err := encDecodeForNative(input, isFull(phase))
			if err != nil {
				return nil, 0, nil, err
			}
			var buf bytes.Buffer
			if err := nativewebp.Encode(&buf, img, &nativewebp.Options{UseExtendedFormat: true, CompressionLevel: lvl}); err != nil {
				return nil, 0, nil, err
			}
			return buf.Bytes(), 0, map[string]any{"level": level}, nil
		}}
	}
	cases = append(cases,
		nw("nativewebp-best-speed", "BestSpeed", nativewebp.BestSpeed),
		nw("nativewebp-default", "Default", nativewebp.DefaultCompression),
		nw("nativewebp-best-compression", "BestCompression", nativewebp.BestCompression),
	)
	return cases
}

func encDecodeForNative(input []byte, full bool) (image.Image, error) {
	img, err := decodeStaticImage(input)
	if err != nil {
		return nil, err
	}
	if full {
		return mediaimage.ResizeFit512(img), nil
	}
	return img, nil
}

func TestEncoderCompare(t *testing.T) {
	env := encSetup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()

	runner := NewRunner()
	haveFFmpeg := runner.Available()

	cwebpBin := os.Getenv("CWEBP_BINARY")
	if cwebpBin == "" {
		cwebpBin = "cwebp"
	}
	_, cwebpErr := exec.LookPath(cwebpBin)
	haveCwebp := cwebpErr == nil

	_, nodeErr := exec.LookPath("node")
	var worker *encWorker
	if nodeErr == nil {
		w, werr := startEncWorker(ctx, env.v1root)
		if werr != nil {
			env.failRow("sharp", "", "", "", -1, werr)
		} else {
			worker = w
			t.Cleanup(worker.close)
		}
	} else {
		env.failRow("sharp", "", "", "", -1, fmt.Errorf("node not found on PATH: %w", nodeErr))
	}
	if !haveFFmpeg {
		env.failRow("ffmpeg", "", "", "", -1, errors.New("ffmpeg not available on PATH"))
	}
	if !haveCwebp {
		env.failRow("cwebp", "", "", "", -1, fmt.Errorf("cwebp not available: %w", cwebpErr))
	}

	cases := encCases(worker, runner, cwebpBin, haveFFmpeg, haveCwebp)
	writeEncMeta(t, env, runner, cwebpBin, worker)

	for _, phase := range []string{"full", "encode-only"} {
		for _, fixture := range encFixtures {
			data, err := os.ReadFile(filepath.Join(env.fixtures, fixture))
			if err != nil {
				env.failRow("", "", phase, fixture, -1, fmt.Errorf("fixture: %w", err))
				continue
			}
			if len(data) > encInputCap {
				env.failRow("", "", phase, fixture, -1, fmt.Errorf("input %d bytes exceeds cap %d", len(data), encInputCap))
				continue
			}
			src, err := decodeStaticImage(data)
			if err != nil {
				env.failRow("", "", phase, fixture, -1, fmt.Errorf("decode: %w", err))
				continue
			}
			ref := mediaimage.ResizeFit512(src) // common SSIM reference
			shared, err := encSharedPNG(env, fixture, ref)
			if err != nil {
				env.failRow("", "", phase, fixture, -1, err)
				continue
			}
			input := data
			normalization := "tool"
			if phase == "encode-only" {
				input = shared
				normalization = "shared-go-512"
			}

			// Warmup per case, excluded from results (primes libvips/CLI/page cache).
			for _, c := range cases {
				_, _, _, _ = c.run(ctx, phase, input)
			}

			for run := 0; run < env.runs; run++ {
				// Rotate case order each round to spread any order bias.
				for _, c := range rotateEncCases(cases, run) {
					env.runOne(ctx, c, phase, fixture, input, ref, normalization, run)
				}
			}
		}
	}

	if env.failures > 0 {
		t.Errorf("encoder compare: %d failed rows, see %s", env.failures, filepath.Join(env.out, "encoder-compare.jsonl"))
	}
}

func (e *encEnv) runOne(ctx context.Context, c encCase, phase, fixture string, input []byte, ref *image.NRGBA, normalization string, run int) {
	start := time.Now()
	raw, inner, extra, err := c.run(ctx, phase, input)
	if err == nil && len(raw) > encOutputCap {
		err = fmt.Errorf("encoded %d bytes exceeds cap %d", len(raw), encOutputCap)
	}
	var final []byte
	if err == nil {
		final, err = sticker.InjectEXIF(raw, benchMeta()) // common EXIF, inside window
	}
	elapsed := time.Since(start)

	row := encRow{
		Host: e.host, Tool: c.tool, Case: c.name, Kind: c.kind, Phase: phase,
		Fixture: fixture, Run: run, MS: ms(elapsed), InnerMS: inner,
		Normalization: normalization, Extra: extra, OK: err == nil,
	}
	if err != nil {
		row.Error = err.Error()
		e.failures++
		e.emit(row)
		return
	}
	row.Bytes = len(final)
	row.RawBytes = len(raw)

	// Scoring is outside the timed window.
	outImg, derr := decodeStaticImage(final)
	if derr != nil {
		row.OK = false
		row.Error = "decode output: " + derr.Error()
		e.failures++
		e.emit(row)
		return
	}
	row.Width = outImg.Bounds().Dx()
	row.Height = outImg.Bounds().Dy()
	out512 := to512(outImg)
	row.SSIM = ssimNRGBA(out512, ref)
	row.AlphaMAE, row.VisibleExact, row.VisibleTotal = alphaStats(out512, ref)

	if run == 0 {
		e.saveSample(phase, fixture, c.name, final)
	}
	e.emit(row)
}

// encSharedPNG writes the Go-normalized 512x512 PNG once per fixture; every
// encode-only tool consumes these exact pixels.
func encSharedPNG(e *encEnv, fixture string, ref *image.NRGBA) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, ref); err != nil {
		return nil, fmt.Errorf("encode shared png: %w", err)
	}
	if buf.Len() > encInputCap {
		return nil, fmt.Errorf("shared png %d bytes exceeds cap %d", buf.Len(), encInputCap)
	}
	dir := filepath.Join(e.out, "shared")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	name := strings.TrimSuffix(fixture, filepath.Ext(fixture)) + ".512.png"
	if err := os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0o644); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (e *encEnv) saveSample(phase, fixture, name string, data []byte) {
	key := phase + "/" + fixture + "/" + name
	if e.saved[key] {
		return
	}
	e.saved[key] = true
	dir := filepath.Join(e.out, "samples", phase)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	fn := strings.TrimSuffix(fixture, filepath.Ext(fixture)) + "." + name + ".webp"
	_ = os.WriteFile(filepath.Join(dir, fn), data, 0o644)
}

func rotateEncCases(cases []encCase, run int) []encCase {
	if len(cases) == 0 {
		return cases
	}
	k := run % len(cases)
	out := make([]encCase, 0, len(cases))
	out = append(out, cases[k:]...)
	out = append(out, cases[:k]...)
	return out
}

// alphaStats returns alpha MAE over all pixels plus, for visible (alpha>0)
// reference pixels, how many are byte-exact RGBA (invisible RGB is ignored).
func alphaStats(a, ref *image.NRGBA) (mae float64, exact, visible int) {
	r := ref.Bounds()
	var sum float64
	var n int
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			o := a.NRGBAAt(x, y)
			p := ref.NRGBAAt(x, y)
			d := int(o.A) - int(p.A)
			if d < 0 {
				d = -d
			}
			sum += float64(d)
			n++
			if p.A > 0 {
				visible++
				if o.A == p.A && o.R == p.R && o.G == p.G && o.B == p.B {
					exact++
				}
			}
		}
	}
	if n > 0 {
		mae = sum / float64(n)
	}
	return mae, exact, visible
}

// cwebpArgs builds cwebp flags; a preset (when set) MUST precede other options.
func cwebpArgs(full, lossless bool, preset string, quality, method, z int) []string {
	var a []string
	if preset != "" {
		a = append(a, "-preset", preset)
	}
	a = append(a, "-quiet")
	if lossless {
		a = append(a, "-lossless")
		if z >= 0 {
			a = append(a, "-z", strconv.Itoa(z))
		}
	} else {
		a = append(a, "-q", strconv.Itoa(quality), "-m", strconv.Itoa(method))
	}
	if full {
		// Both axes: cwebp stretches to exactly 512x512 (matches the fill rule).
		a = append(a, "-resize", strconv.Itoa(encSide), strconv.Itoa(encSide))
	}
	return a
}

// ffmpegArgs builds libwebp flags. The icon case mirrors EncodeImageToWebP
// (production); "none-m4" sets preset none first so -method 4 is not reset.
func ffmpegArgs(full bool, variant string) []string {
	a := []string{"-vcodec", "libwebp"}
	if full {
		a = append(a, "-vf", squareFilter(encSide, 0))
	}
	switch variant {
	case "icon":
		a = append(a, "-q:v", "80", "-compression_level", "2", "-preset", "icon")
	case "none-m4":
		a = append(a, "-preset", "none", "-method", "4", "-q:v", "80")
	case "lossless-m0":
		a = append(a, "-lossless", "1", "-method", "0")
	}
	return append(a, "-threads", "1", "-loop", "0", "-f", "webp")
}

// runCLI stages input to a temp file, runs bin once, and reads back its output.
func runCLI(ctx context.Context, bin string, input []byte, build func(inPath, outPath string) []string) ([]byte, error) {
	if len(input) > encInputCap {
		return nil, fmt.Errorf("input %d bytes exceeds cap %d", len(input), encInputCap)
	}
	dir, err := os.MkdirTemp("", "rhinzero-enc-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	inPath := filepath.Join(dir, "input.img")
	outPath := filepath.Join(dir, "output.webp")
	if err := os.WriteFile(inPath, input, 0o600); err != nil {
		return nil, err
	}
	jctx, cancel := context.WithTimeout(ctx, encJobTimeout)
	defer cancel()
	cmd := exec.CommandContext(jctx, bin, build(inPath, outPath)...)
	stderr := &capWriter{max: 4096}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if jctx.Err() != nil {
			return nil, fmt.Errorf("%s aborted after %v: %w", bin, encJobTimeout, jctx.Err())
		}
		return nil, fmt.Errorf("%s: %s: %w", bin, strings.TrimSpace(stderr.String()), err)
	}
	out, err := os.ReadFile(outPath)
	if err != nil {
		return nil, fmt.Errorf("%s: output missing: %w", bin, err)
	}
	if len(out) > encOutputCap {
		return nil, fmt.Errorf("%s: output %d bytes exceeds cap %d", bin, len(out), encOutputCap)
	}
	return out, nil
}

// capWriter keeps at most max bytes of a subprocess' stderr.
type capWriter struct {
	buf bytes.Buffer
	max int
}

func (c *capWriter) Write(p []byte) (int, error) {
	n := len(p)
	if c.buf.Len() < c.max {
		room := c.max - c.buf.Len()
		if len(p) > room {
			p = p[:room]
		}
		c.buf.Write(p)
	}
	return n, nil
}

func (c *capWriter) String() string { return c.buf.String() }

// ── resident Sharp worker ───────────────────────────────────────────────────

type encSharpResp struct {
	ID      int     `json:"id"`
	OK      bool    `json:"ok"`
	Output  string  `json:"output"`
	InnerMS float64 `json:"inner_ms"`
	Error   string  `json:"error"`
}

func decodeSharpResponse(line string) (encSharpResp, error) {
	var r encSharpResp
	if len(line) == 0 {
		return r, errors.New("empty worker response")
	}
	if len(line) > encLineCap {
		return r, fmt.Errorf("worker response %d bytes exceeds cap %d", len(line), encLineCap)
	}
	if err := json.Unmarshal([]byte(line), &r); err != nil {
		return r, fmt.Errorf("bad worker response json: %w", err)
	}
	return r, nil
}

type encLine struct {
	text string
	err  error
}

type encWorker struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	lines    chan encLine
	versions map[string]string
	nextID   int
	timeout  time.Duration
}

func startEncWorker(ctx context.Context, v1root string) (*encWorker, error) {
	node, err := exec.LookPath("node")
	if err != nil {
		return nil, fmt.Errorf("node not found: %w", err)
	}
	script := os.Getenv("ENCODER_WORKER")
	if script == "" {
		wd, _ := os.Getwd()
		script = filepath.Join(wd, "..", "..", "..", "benchmarks", "node", "encoder-worker.mjs")
	}
	script, _ = filepath.Abs(script)
	if _, err := os.Stat(script); err != nil {
		return nil, errors.New("encoder worker not found (set ENCODER_WORKER to benchmarks/node/encoder-worker.mjs)")
	}
	cmd := exec.CommandContext(ctx, node, script)
	cmd.Env = append(os.Environ(), "ENCODER_V1_ROOT="+v1root)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr := &capWriter{max: 8192}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start sharp worker: %w", err)
	}
	w := &encWorker{cmd: cmd, stdin: stdin, lines: make(chan encLine, 1), timeout: encJobTimeout}
	go w.readLoop(stdout)

	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	line, err := w.readLine(rctx)
	if err != nil {
		w.close()
		return nil, fmt.Errorf("sharp worker did not become ready (%s): %w", stderr.String(), err)
	}
	var ready struct {
		Ready        bool   `json:"ready"`
		SharpVersion string `json:"sharp_version"`
		VipsVersion  string `json:"vips_version"`
		Runtime      string `json:"runtime"`
		Error        string `json:"error"`
	}
	if err := json.Unmarshal([]byte(line), &ready); err != nil {
		w.close()
		return nil, fmt.Errorf("bad sharp worker ready line (%s): %w", line, err)
	}
	if !ready.Ready {
		w.close()
		return nil, fmt.Errorf("sharp worker failed to init: %s: %s", ready.Error, stderr.String())
	}
	w.versions = map[string]string{"sharp": ready.SharpVersion, "vips": ready.VipsVersion, "node": ready.Runtime}
	return w, nil
}

func (w *encWorker) readLoop(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), encLineCap)
	for sc.Scan() {
		w.lines <- encLine{text: sc.Text()}
	}
	err := sc.Err()
	if err == nil {
		err = io.EOF
	}
	w.lines <- encLine{err: err}
	close(w.lines)
}

func (w *encWorker) readLine(ctx context.Context) (string, error) {
	select {
	case l, ok := <-w.lines:
		if !ok {
			return "", io.EOF
		}
		if l.err != nil {
			return "", l.err
		}
		return l.text, nil
	case <-ctx.Done():
		w.kill()
		return "", ctx.Err()
	}
}

func (w *encWorker) writeLine(ctx context.Context, line []byte) error {
	buf := append(append([]byte(nil), line...), '\n')
	done := make(chan error, 1)
	go func() {
		_, err := w.stdin.Write(buf)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		w.kill()
		return ctx.Err()
	}
}

func (w *encWorker) encode(ctx context.Context, input []byte, resize int, lossless bool, quality int) ([]byte, float64, error) {
	if len(input) > encInputCap {
		return nil, 0, fmt.Errorf("input %d bytes exceeds cap %d", len(input), encInputCap)
	}
	w.nextID++
	id := w.nextID
	opts := map[string]any{"lossless": lossless}
	if !lossless {
		opts["quality"] = quality
	}
	if resize > 0 {
		opts["resize"] = resize
	}
	req := map[string]any{"id": id, "op": "encode", "input": base64.StdEncoding.EncodeToString(input), "options": opts}
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, 0, err
	}
	rctx, cancel := context.WithTimeout(ctx, w.timeout)
	defer cancel()
	if err := w.writeLine(rctx, raw); err != nil {
		return nil, 0, fmt.Errorf("sharp worker write: %w", err)
	}
	line, err := w.readLine(rctx)
	if err != nil {
		return nil, 0, fmt.Errorf("sharp worker read: %w", err)
	}
	resp, err := decodeSharpResponse(line)
	if err != nil {
		return nil, 0, err
	}
	if resp.ID != id {
		return nil, 0, fmt.Errorf("sharp worker id mismatch: got %d want %d", resp.ID, id)
	}
	if !resp.OK {
		return nil, 0, errors.New(resp.Error)
	}
	out, err := base64.StdEncoding.DecodeString(resp.Output)
	if err != nil {
		return nil, 0, fmt.Errorf("sharp worker output base64: %w", err)
	}
	if len(out) > encOutputCap {
		return nil, 0, fmt.Errorf("sharp output %d bytes exceeds cap %d", len(out), encOutputCap)
	}
	return out, resp.InnerMS, nil
}

func (w *encWorker) kill() {
	if w.cmd != nil && w.cmd.Process != nil {
		_ = w.cmd.Process.Kill()
	}
}

func (w *encWorker) close() {
	if w == nil {
		return
	}
	_ = w.stdin.Close()
	w.kill()
	done := make(chan struct{}, 1)
	go func() {
		_ = w.cmd.Wait()
		done <- struct{}{}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

func writeEncMeta(t *testing.T, e *encEnv, runner *Runner, cwebpBin string, w *encWorker) {
	t.Helper()
	// ENCODER_COMMIT is a public-safe source id supplied by the driver.
	meta := map[string]any{
		"host":         e.host,
		"go_version":   runtime.Version(),
		"gomaxprocs":   runtime.GOMAXPROCS(0),
		"num_cpu":      runtime.NumCPU(),
		"os":           runtime.GOOS,
		"arch":         runtime.GOARCH,
		"runs":         e.runs,
		"commit":       os.Getenv("ENCODER_COMMIT"),
		"ffmpeg":       firstLine(exec.Command(runner.Bin, "-version")),
		"cwebp":        firstLine(exec.Command(cwebpBin, "-version")),
		"node":         firstLine(exec.Command("node", "--version")),
		"fixtures":     encFixtures,
		"generated_at": time.Now().UTC().Format(time.RFC3339),
	}
	if w != nil {
		meta["sharp_version"] = w.versions["sharp"]
		meta["vips_version"] = w.versions["vips"]
	}
	raw, _ := json.MarshalIndent(meta, "", "  ")
	_ = os.WriteFile(filepath.Join(e.out, "encoder-compare-meta.json"), append(raw, '\n'), 0o644)
}

// ── offline helper test (runs without ENCODER_COMPARE, no external tools) ────

func TestEncoderCompareHelpers(t *testing.T) {
	t.Run("alphaStats", func(t *testing.T) {
		ref := image.NewNRGBA(image.Rect(0, 0, 2, 2))
		ref.SetNRGBA(0, 0, color.NRGBA{R: 255, A: 255})
		ref.SetNRGBA(1, 0, color.NRGBA{R: 10, G: 20, B: 30, A: 0}) // invisible
		out := image.NewNRGBA(image.Rect(0, 0, 2, 2))
		out.SetNRGBA(0, 0, color.NRGBA{R: 255, A: 255})
		out.SetNRGBA(1, 0, color.NRGBA{R: 200, G: 200, B: 200, A: 0}) // invisible RGB must be ignored
		mae, exact, visible := alphaStats(out, ref)
		if mae != 0 || exact != 1 || visible != 1 {
			t.Fatalf("exact copy: mae=%v exact=%d visible=%d want 0/1/1", mae, exact, visible)
		}
		out.SetNRGBA(0, 0, color.NRGBA{R: 255, A: 128})
		mae, exact, visible = alphaStats(out, ref)
		if mae <= 0 || exact != 0 || visible != 1 {
			t.Fatalf("alpha diff: mae=%v exact=%d visible=%d", mae, exact, visible)
		}
	})

	t.Run("cwebpArgs", func(t *testing.T) {
		full := cwebpArgs(true, false, "", 80, 4, -1)
		if !hasSeq(full, "-q", "80", "-m", "4") || !hasSeq(full, "-resize", "512", "512") {
			t.Fatalf("full lossy args: %v", full)
		}
		enc := cwebpArgs(false, false, "", 80, 4, -1)
		if containsStr(enc, "-resize") {
			t.Fatalf("encode-only must not resize: %v", enc)
		}
		preset := cwebpArgs(true, true, "icon", 0, 0, 6)
		if len(preset) < 2 || preset[0] != "-preset" || preset[1] != "icon" {
			t.Fatalf("preset must come first: %v", preset)
		}
		if !hasSeq(preset, "-lossless", "-z", "6") {
			t.Fatalf("lossless z6 args: %v", preset)
		}
	})

	t.Run("ffmpegArgs", func(t *testing.T) {
		fullIcon := ffmpegArgs(true, "icon")
		if !hasSeq(fullIcon, "-vf", squareFilter(512, 0)) || !hasSeq(fullIcon, "-preset", "icon") {
			t.Fatalf("full icon args: %v", fullIcon)
		}
		encIcon := ffmpegArgs(false, "icon")
		if containsStr(encIcon, "-vf") {
			t.Fatalf("encode-only must not resize: %v", encIcon)
		}
		none := ffmpegArgs(true, "none-m4")
		pi, mi := indexOfStr(none, "-preset"), indexOfStr(none, "-method")
		if pi < 0 || mi < 0 || pi > mi || !hasSeq(none, "-preset", "none", "-method", "4") {
			t.Fatalf("preset none must precede method: %v", none)
		}
		lossless := ffmpegArgs(false, "lossless-m0")
		if !hasSeq(lossless, "-lossless", "1", "-method", "0") || containsStr(lossless, "-vf") {
			t.Fatalf("lossless encode-only args: %v", lossless)
		}
	})

	t.Run("sharpResponse", func(t *testing.T) {
		ok, err := decodeSharpResponse(`{"id":7,"ok":true,"output":"","inner_ms":1.5}`)
		if err != nil || !ok.OK || ok.ID != 7 || ok.InnerMS != 1.5 {
			t.Fatalf("valid response: %+v err=%v", ok, err)
		}
		if _, err := decodeSharpResponse("not json"); err == nil {
			t.Fatal("bad json must error")
		}
		if _, err := decodeSharpResponse(""); err == nil {
			t.Fatal("empty line must error")
		}
		if _, err := decodeSharpResponse(`{"id":1,"ok":false,"error":"boom"}`); err != nil {
			t.Fatalf("ok:false still parses: %v", err)
		}
	})
}

func hasSeq(args []string, seq ...string) bool {
	for i := 0; i+len(seq) <= len(args); i++ {
		match := true
		for j := range seq {
			if args[i+j] != seq[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func containsStr(args []string, s string) bool { return indexOfStr(args, s) >= 0 }

func indexOfStr(args []string, s string) int {
	for i, a := range args {
		if a == s {
			return i
		}
	}
	return -1
}
