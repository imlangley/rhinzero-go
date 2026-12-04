package ffmpeg

// Benchmark matrix for the local media pipeline. Gated by BENCH_MATRIX=1 so
// normal test runs stay fast; the driver (benchmarks/run.ps1 / run.sh) supplies
// BENCH_FIXTURES and BENCH_OUT and runs the same binary on Windows and the VPS.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	xdraw "golang.org/x/image/draw"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/media/sticker"
)

type benchRow struct {
	Host       string  `json:"host"`
	Scenario   string  `json:"scenario"`
	Fixture    string  `json:"fixture"`
	Pipeline   string  `json:"pipeline"`
	Rung       string  `json:"rung,omitempty"`
	Run        int     `json:"run"`
	TimeMS     float64 `json:"time_ms"`
	Bytes      int     `json:"bytes"`
	Width      int     `json:"width,omitempty"`
	Height     int     `json:"height,omitempty"`
	Frames     int     `json:"frames,omitempty"`
	DurationMS int     `json:"duration_ms,omitempty"`
	SSIM       float64 `json:"ssim,omitempty"`
	SSIMMin    float64 `json:"ssim_min,omitempty"`
	Encoder    string  `json:"encoder,omitempty"`
	Tier       string  `json:"tier,omitempty"`
	AllocBytes uint64  `json:"alloc_bytes,omitempty"`
	Error      string  `json:"error,omitempty"`
}

type benchEnv struct {
	fixtures string
	out      string
	runs     int
	host     string
	jsonl    *os.File
}

func benchSetup(t *testing.T) *benchEnv {
	t.Helper()
	if os.Getenv("BENCH_MATRIX") == "" {
		t.Skip("set BENCH_MATRIX=1 to run the media benchmark matrix")
	}
	fixtures := os.Getenv("BENCH_FIXTURES")
	out := os.Getenv("BENCH_OUT")
	if fixtures == "" || out == "" {
		t.Fatal("BENCH_FIXTURES and BENCH_OUT are required")
	}
	runs := 3
	if raw := os.Getenv("BENCH_RUNS"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			runs = n
		}
	}
	if err := os.MkdirAll(filepath.Join(out, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(out, "go-ffmpeg.jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	host, _ := os.Hostname()
	return &benchEnv{fixtures: fixtures, out: out, runs: runs, host: host, jsonl: f}
}

func (e *benchEnv) emit(t *testing.T, row benchRow) {
	t.Helper()
	row.Host = e.host
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.jsonl.Write(append(raw, '\n')); err != nil {
		t.Fatal(err)
	}
}

func (e *benchEnv) read(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(e.fixtures, name))
	if err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return data
}

func (e *benchEnv) writeOutput(name string, data []byte) string {
	path := filepath.Join(e.out, "go", name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return ""
	}
	return path
}

func benchMeta() sticker.Metadata {
	return sticker.Metadata{PackName: "『 R 』", Publisher: "『 R 』"}
}

// TestBenchLadderChoice is a fast diagnostic: it runs only the production
// ladder on the video fixtures and logs the chosen rung, so a ladder edit can
// be checked in seconds instead of the full matrix.
func TestBenchLadderChoice(t *testing.T) {
	if os.Getenv("BENCH_CHOICE") == "" {
		t.Skip("set BENCH_CHOICE=1 to log the ladder choice")
	}
	fixtures := os.Getenv("BENCH_FIXTURES")
	if fixtures == "" {
		t.Fatal("BENCH_FIXTURES is required")
	}
	ctx := context.Background()
	for _, name := range []string{"video-moderate.mp4", "video-hard.mp4", "video-smooth.mp4", "video-audio.mp4", "video-short.mp4"} {
		data, err := os.ReadFile(filepath.Join(fixtures, name))
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		out, tier, err := ConvertToSticker(ctx, data, true, benchMeta())
		elapsed := time.Since(start)
		t.Logf("%s -> %s %d bytes %s err=%v", name, tierString(tier.Tier), len(out), elapsed.Round(time.Millisecond), err)
	}
}

// TestBenchMatrix measures static/animated sticker encoding, fixed rungs,
// preset variants and the converter paths.
func TestBenchMatrix(t *testing.T) {
	env := benchSetup(t)
	ctx := context.Background()
	runner := NewRunner()
	if !runner.Available() {
		t.Skip("ffmpeg not installed")
	}
	writeBenchMeta(t, env)

	// ── static ──────────────────────────────────────────────────────────────
	statics := []string{"static-photo.jpg", "static-detail.png", "static-flat.png", "static-text.png", "static-alpha.png"}
	for _, name := range statics {
		data := env.read(t, name)
		src, err := decodeStaticImage(data)
		if err != nil {
			t.Fatalf("%s decode: %v", name, err)
		}
		src512 := mediaimage.ResizeFit512(src)
		meta := benchMeta()

		runScenario(t, env, "sticker-static", name, "go-convert", "", env.runs, func(run int) error {
			start := time.Now()
			out, tier, err := ConvertToSticker(ctx, data, false, meta)
			elapsed := time.Since(start)
			if err != nil {
				return err
			}
			env.writeOutput(fmt.Sprintf("%s.convert.webp", name), out)
			env.emit(t, benchRow{Scenario: "sticker-static", Fixture: name, Pipeline: "go-convert", Run: run,
				TimeMS: ms(elapsed), Bytes: len(out), Encoder: tier.Encoder, Tier: tierString(tier.Tier),
				SSIM: staticSSIM(out, src512)})
			return nil
		})

		runScenario(t, env, "sticker-static", name, "go-purego", "", env.runs, func(run int) error {
			start := time.Now()
			out, tier, ok := pureGoStaticSticker(data, meta)
			elapsed := time.Since(start)
			if !ok {
				return fmt.Errorf("pure-Go path did not fit")
			}
			env.writeOutput(fmt.Sprintf("%s.purego.webp", name), out)
			env.emit(t, benchRow{Scenario: "sticker-static", Fixture: name, Pipeline: "go-purego", Run: run,
				TimeMS: ms(elapsed), Bytes: len(out), Encoder: tier.Encoder, Tier: tierString(tier.Tier),
				SSIM: staticSSIM(out, src512)})
			return nil
		})

		runScenario(t, env, "sticker-static", name, "go-ladder", "", env.runs, func(run int) error {
			start := time.Now()
			out, tier, err := ladderStatic(ctx, func(c context.Context, tier Tier) ([]byte, error) {
				return runner.EncodeImageToWebP(c, data, tier)
			}, data, meta)
			elapsed := time.Since(start)
			if err != nil {
				return err
			}
			if cwebpAvailable() {
				tier.Encoder = "cwebp" // EncodeImageToWebP dispatched to cwebp
			}
			env.writeOutput(fmt.Sprintf("%s.ladder.webp", name), out)
			env.emit(t, benchRow{Scenario: "sticker-static", Fixture: name, Pipeline: "go-ladder", Run: run,
				TimeMS: ms(elapsed), Bytes: len(out), Encoder: tier.Encoder, Tier: tierString(tier.Tier),
				SSIM: staticSSIM(out, src512)})
			return nil
		})
	}

	// ── animated end-to-end ────────────────────────────────────────────────
	videos := []string{"video-moderate.mp4", "video-hard.mp4", "video-smooth.mp4", "video-short.mp4", "video-audio.mp4"}
	for _, name := range videos {
		data := env.read(t, name)
		meta := benchMeta()
		src := newSourceFrames(ctx, t, filepath.Join(env.fixtures, name))

		runScenario(t, env, "sticker-animated", name, "go-convert", "", env.runs, func(run int) error {
			start := time.Now()
			out, tier, err := ConvertToSticker(ctx, data, true, meta)
			elapsed := time.Since(start)
			if err != nil {
				return err
			}
			env.writeOutput(fmt.Sprintf("%s.convert.webp", name), out)
			frames, duration := webpShape(ctx, out)
			mean, min := src.ssim(ctx, out)
			env.emit(t, benchRow{Scenario: "sticker-animated", Fixture: name, Pipeline: "go-convert", Run: run,
				TimeMS: ms(elapsed), Bytes: len(out), Encoder: tier.Encoder, Tier: tierString(tier.Tier),
				Frames: frames, DurationMS: duration, SSIM: mean, SSIMMin: min})
			return nil
		})
		src.close()
	}

	// ── fixed rung matrix ──────────────────────────────────────────────────
	rungs := []Tier{
		{MaxSide: 512, FPS: 15, Quality: 80},
		{MaxSide: 512, FPS: 15, Quality: 60},
		{MaxSide: 512, FPS: 24, Quality: 60},
		{MaxSide: 512, FPS: 30, Quality: 50},
		{MaxSide: 384, FPS: 12, Quality: 60},
		{MaxSide: 384, FPS: 12, Quality: 20},
		{MaxSide: 384, FPS: 15, Quality: 60},
		{MaxSide: 384, FPS: 24, Quality: 50},
		{MaxSide: 320, FPS: 10, Quality: 60},
		{MaxSide: 320, FPS: 10, Quality: 20},
		{MaxSide: 256, FPS: 8, Quality: 60},
		{MaxSide: 256, FPS: 8, Quality: 20},
		{MaxSide: 192, FPS: 4, Quality: 80},
	}
	// Targeted candidates around the two interesting trade-offs: low-rung
	// smoothness for hard content, and high-fps headroom for easy content.
	extraRungs := map[string][]Tier{
		"video-hard.mp4":     {{MaxSide: 224, FPS: 6, Quality: 60}, {MaxSide: 224, FPS: 6, Quality: 40}, {MaxSide: 224, FPS: 6, Quality: 20}, {MaxSide: 192, FPS: 4, Quality: 60}, {MaxSide: 160, FPS: 5, Quality: 60}},
		"video-moderate.mp4": {{MaxSide: 384, FPS: 12, Quality: 40}, {MaxSide: 384, FPS: 12, Quality: 30}, {MaxSide: 320, FPS: 10, Quality: 40}},
		"video-smooth.mp4":   {{MaxSide: 512, FPS: 30, Quality: 60}},
	}
	for _, name := range []string{"video-moderate.mp4", "video-hard.mp4", "video-smooth.mp4"} {
		data := env.read(t, name)
		src := newSourceFrames(ctx, t, filepath.Join(env.fixtures, name))
		candidates := make([]Tier, 0, len(rungs)+len(extraRungs[name]))
		candidates = append(candidates, rungs...)
		candidates = append(candidates, extraRungs[name]...)
		for _, rung := range candidates {
			rung := rung
			runScenario(t, env, "sticker-animated", name, "go-rung", tierString(rung), env.runs, func(run int) error {
				start := time.Now()
				raw, err := runner.EncodeVideoToWebP(ctx, data, rung, 10)
				if err != nil {
					return err
				}
				out, err := sticker.InjectEXIF(raw, benchMeta())
				if err != nil {
					return err
				}
				elapsed := time.Since(start)
				env.writeOutput(fmt.Sprintf("%s.rung-%s.webp", name, strings.ReplaceAll(tierString(rung), "/", "-")), out)
				frames, duration := webpShape(ctx, out)
				mean, min := src.ssim(ctx, out)
				env.emit(t, benchRow{Scenario: "sticker-animated", Fixture: name, Pipeline: "go-rung", Rung: tierString(rung), Run: run,
					TimeMS: ms(elapsed), Bytes: len(out), Frames: frames, DurationMS: duration, SSIM: mean, SSIMMin: min})
				return nil
			})
		}
		src.close()
	}

	// ── preset/method variants (moderate fixture, 384/12/q60) ──────────────
	data := env.read(t, "video-moderate.mp4")
	variantSrc := newSourceFrames(ctx, t, filepath.Join(env.fixtures, "video-moderate.mp4"))
	defer variantSrc.close()
	variants := []struct {
		name string
		args []string
	}{
		{"preset-none-method6", []string{"-preset", "none", "-method", "6"}},
		{"preset-none-method4", []string{"-preset", "none", "-method", "4"}},
		{"preset-icon-method6", []string{"-preset", "icon", "-method", "6"}},
	}
	for _, variant := range variants {
		variant := variant
		runScenario(t, env, "sticker-animated", "video-moderate.mp4", "go-variant", variant.name, env.runs, func(run int) error {
			args := []string{
				"-ss", "0", "-t", "10",
				"-vcodec", "libwebp",
				"-vf", "fps=12,scale=384:384,format=rgba,setsar=1",
				"-loop", "0", "-q:v", "60", "-threads", "0", "-an",
				"-fps_mode", "passthrough", "-f", "webp",
			}
			args = append(args, variant.args...)
			start := time.Now()
			raw, err := runner.run(ctx, bytes.NewReader(data), args...)
			if err != nil {
				return err
			}
			out, err := sticker.InjectEXIF(raw, benchMeta())
			if err != nil {
				return err
			}
			elapsed := time.Since(start)
			env.writeOutput(fmt.Sprintf("video-moderate.mp4.%s.webp", variant.name), out)
			frames, duration := webpShape(ctx, out)
			mean, min := variantSrc.ssim(ctx, out)
			env.emit(t, benchRow{Scenario: "sticker-animated", Fixture: "video-moderate.mp4", Pipeline: "go-variant", Rung: variant.name, Run: run,
				TimeMS: ms(elapsed), Bytes: len(out), Frames: frames, DurationMS: duration, SSIM: mean, SSIMMin: min})
			return nil
		})
	}

	// ── converter paths ────────────────────────────────────────────────────
	videoAudio := env.read(t, "video-audio.mp4")
	for _, target := range []Format{FormatMP4, FormatMP3, FormatOpus} {
		target := target
		runScenario(t, env, "convert", "video-audio.mp4", "go-convert-"+string(target), "", env.runs, func(run int) error {
			start := time.Now()
			out, err := Convert(ctx, videoAudio, target)
			elapsed := time.Since(start)
			if err != nil {
				return err
			}
			env.emit(t, benchRow{Scenario: "convert", Fixture: "video-audio.mp4", Pipeline: "go-convert-" + string(target), Run: run,
				TimeMS: ms(elapsed), Bytes: len(out)})
			return nil
		})
	}
	photo := env.read(t, "static-photo.jpg")
	for _, target := range []Format{FormatPNG, FormatJPEG} {
		target := target
		runScenario(t, env, "convert", "static-photo.jpg", "go-convert-"+string(target), "", env.runs, func(run int) error {
			start := time.Now()
			out, err := Convert(ctx, photo, target)
			elapsed := time.Since(start)
			if err != nil {
				return err
			}
			env.emit(t, benchRow{Scenario: "convert", Fixture: "static-photo.jpg", Pipeline: "go-convert-" + string(target), Run: run,
				TimeMS: ms(elapsed), Bytes: len(out)})
			return nil
		})
	}
}

// runScenario executes fn runs times, records failures as rows instead of
// failing the whole matrix, and keeps allocation counters per run.
func runScenario(t *testing.T, env *benchEnv, scenario, fixture, pipeline, rung string, runs int, fn func(run int) error) {
	t.Helper()
	for run := 0; run < runs; run++ {
		if err := fn(run); err != nil {
			env.emit(t, benchRow{Scenario: scenario, Fixture: fixture, Pipeline: pipeline, Rung: rung, Run: run, Error: err.Error()})
		}
	}
}

func writeBenchMeta(t *testing.T, env *benchEnv) {
	t.Helper()
	host, _ := os.Hostname()
	meta := map[string]any{
		"host":         host,
		"go_version":   runtime.Version(),
		"gomaxprocs":   runtime.GOMAXPROCS(0),
		"num_cpu":      runtime.NumCPU(),
		"os":           runtime.GOOS,
		"arch":         runtime.GOARCH,
		"ffmpeg":       firstLine(exec.Command("ffmpeg", "-version")),
		"generated_at": time.Now().UTC().Format(time.RFC3339),
	}
	raw, _ := json.MarshalIndent(meta, "", "  ")
	if err := os.WriteFile(filepath.Join(env.out, "go-meta.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func firstLine(cmd *exec.Cmd) string {
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	if i := bytes.IndexByte(out, '\n'); i >= 0 {
		return string(out[:i])
	}
	return string(out)
}

func ms(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000
}

func tierString(t Tier) string {
	if t.FPS > 0 {
		return fmt.Sprintf("%d/%d/q%d", t.MaxSide, t.FPS, t.Quality)
	}
	return fmt.Sprintf("%d/q%d", t.MaxSide, t.Quality)
}

func staticSSIM(webpBytes []byte, src *image.NRGBA) float64 {
	img, err := decodeStaticImage(webpBytes)
	if err != nil {
		return 0
	}
	return ssimNRGBA(to512(img), src)
}

// webpShape returns frame count and total duration without keeping pixels.
func webpShape(ctx context.Context, data []byte) (int, int) {
	if !isAnimatedWebP(data) {
		return 1, 0
	}
	frames, duration := 0, 0
	_ = walkAnimatedWebPFrames(ctx, data, func(_ int, delay int, _ image.Image) error {
		frames++
		duration += delay
		return nil
	})
	return frames, duration
}

func to512(img image.Image) *image.NRGBA {
	if n, ok := img.(*image.NRGBA); ok && n.Rect.Dx() == 512 && n.Rect.Dy() == 512 {
		return n
	}
	dst := image.NewNRGBA(image.Rect(0, 0, 512, 512))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, img.Bounds(), xdraw.Src, nil)
	return dst
}

// ssimNRGBA is an 8x8-window luminance SSIM over the overlapping 512x512 area.
// Windows whose source pixels are fully transparent are skipped, so an alpha
// sticker is scored on visible content only.
func ssimNRGBA(a, b *image.NRGBA) float64 {
	const win = 8
	var total float64
	var windows int
	for y := 0; y+win <= 512; y += win {
		for x := 0; x+win <= 512; x += win {
			var sa, sb, saa, sbb, sab, n float64
			for yy := 0; yy < win; yy++ {
				for xx := 0; xx < win; xx++ {
					pa := a.NRGBAAt(x+xx, y+yy)
					pb := b.NRGBAAt(x+xx, y+yy)
					if pb.A == 0 {
						continue
					}
					va := 0.299*float64(pa.R) + 0.587*float64(pa.G) + 0.114*float64(pa.B)
					vb := 0.299*float64(pb.R) + 0.587*float64(pb.G) + 0.114*float64(pb.B)
					sa += va
					sb += vb
					saa += va * va
					sbb += vb * vb
					sab += va * vb
					n++
				}
			}
			if n < win*win/2 {
				continue
			}
			ma, mb := sa/n, sb/n
			va := saa/n - ma*ma
			vb := sbb/n - mb*mb
			cov := sab/n - ma*mb
			const c1 = 6.5025  // (0.01*255)^2
			const c2 = 58.5225 // (0.03*255)^2
			total += ((2*ma*mb + c1) * (2*cov + c2)) / ((ma*ma + mb*mb + c1) * (va + vb + c2))
			windows++
		}
	}
	if windows == 0 {
		return 0
	}
	return total / float64(windows)
}

// sourceFrames is a raw 512x512 RGBA frame stream extracted at 10 fps, so
// animated outputs can be scored without an animated-WebP decoder in ffmpeg.
type sourceFrames struct {
	file   *os.File
	dir    string
	frames int
}

const sourceFrameBytes = 512 * 512 * 4

func newSourceFrames(ctx context.Context, t *testing.T, fixture string) *sourceFrames {
	t.Helper()
	dir, err := os.MkdirTemp("", "rhinzero-bench-frames-")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "src.rgba")
	cmd := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-i", fixture, "-vf", "fps=10,scale=512:512,format=rgba",
		"-f", "rawvideo", "-pix_fmt", "rgba", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.RemoveAll(dir)
		t.Fatalf("extract source frames: %v: %s", err, out)
	}
	f, err := os.Open(path)
	if err != nil {
		_ = os.RemoveAll(dir)
		t.Fatal(err)
	}
	stat, err := f.Stat()
	if err != nil {
		_ = f.Close()
		_ = os.RemoveAll(dir)
		t.Fatal(err)
	}
	return &sourceFrames{file: f, dir: dir, frames: int(stat.Size() / sourceFrameBytes)}
}

func (s *sourceFrames) close() {
	if s == nil {
		return
	}
	if s.file != nil {
		_ = s.file.Close()
	}
	if s.dir != "" {
		_ = os.RemoveAll(s.dir)
	}
}

func (s *sourceFrames) at(index int) (*image.NRGBA, error) {
	if s.frames == 0 {
		return nil, fmt.Errorf("no source frames")
	}
	if index < 0 {
		index = 0
	}
	if index >= s.frames {
		index = s.frames - 1
	}
	buf := make([]byte, sourceFrameBytes)
	if _, err := s.file.ReadAt(buf, int64(index*sourceFrameBytes)); err != nil {
		return nil, err
	}
	return &image.NRGBA{Pix: buf, Stride: 512 * 4, Rect: image.Rect(0, 0, 512, 512)}, nil
}

// ssim scores every animated frame against the nearest 10 fps source frame.
func (s *sourceFrames) ssim(ctx context.Context, webpBytes []byte) (mean, min float64) {
	if !isAnimatedWebP(webpBytes) {
		return 0, 0
	}
	var sum float64
	var n int
	elapsedMS := 0
	_ = walkAnimatedWebPFrames(ctx, webpBytes, func(_ int, delay int, frame image.Image) error {
		src, err := s.at(elapsedMS / 100)
		if err != nil {
			return err
		}
		score := ssimNRGBA(to512(frame), src)
		if n == 0 || score < min {
			min = score
		}
		sum += score
		n++
		elapsedMS += delay
		return nil
	})
	if n == 0 {
		return 0, 0
	}
	return sum / float64(n), min
}
