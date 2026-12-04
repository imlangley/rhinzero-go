// Command genfixtures writes the deterministic benchmark corpus shared by the
// Go and Node v1 runs: five stills (photo/detail/flat/text/alpha) and five
// short videos plus one PCM sweep. Fixtures are synthetic so they can be
// regenerated on any host and contain no operator media.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

type fixture struct {
	Name      string  `json:"name"`
	Kind      string  `json:"kind"`
	Bytes     int64   `json:"bytes"`
	SHA256    string  `json:"sha256"`
	Width     int     `json:"width,omitempty"`
	Height    int     `json:"height,omitempty"`
	DurationS float64 `json:"duration_s,omitempty"`
}

type manifest struct {
	GeneratedAt   string    `json:"generated_at"`
	Host          string    `json:"host"`
	OS            string    `json:"os"`
	Arch          string    `json:"arch"`
	FFmpegVersion string    `json:"ffmpeg_version"`
	Files         []fixture `json:"files"`
}

func main() {
	out := flag.String("out", "benchmarks/fixtures", "output directory")
	force := flag.Bool("force", false, "regenerate existing files")
	stillsOnly := flag.Bool("stills-only", false, "generate only the five static encoder fixtures")
	flag.Parse()
	if err := os.MkdirAll(*out, 0o755); err != nil {
		fatal(err)
	}

	if err := writeStills(*out, *force); err != nil {
		fatal(err)
	}
	if !*stillsOnly {
		if err := writeVideos(*out, *force); err != nil {
			fatal(err)
		}
	}

	files := []fixture{
		{Name: "static-photo.jpg", Kind: "static", Width: 1600, Height: 1200},
		{Name: "static-detail.png", Kind: "static", Width: 1600, Height: 1200},
		{Name: "static-flat.png", Kind: "static", Width: 1200, Height: 1200},
		{Name: "static-text.png", Kind: "static", Width: 1200, Height: 800},
		{Name: "static-alpha.png", Kind: "static", Width: 1024, Height: 1024},
		{Name: "video-moderate.mp4", Kind: "video", Width: 720, Height: 1280, DurationS: 10},
		{Name: "video-hard.mp4", Kind: "video", Width: 640, Height: 480, DurationS: 10},
		{Name: "video-smooth.mp4", Kind: "video", Width: 720, Height: 1280, DurationS: 10},
		{Name: "video-short.mp4", Kind: "video", Width: 720, Height: 1280, DurationS: 4},
		{Name: "video-audio.mp4", Kind: "video", Width: 720, Height: 1280, DurationS: 10},
		{Name: "audio-sweep.wav", Kind: "audio", DurationS: 10},
	}
	if *stillsOnly {
		files = files[:5]
	}
	for i := range files {
		path := filepath.Join(*out, files[i].Name)
		data, err := os.ReadFile(path)
		if err != nil {
			fatal(fmt.Errorf("read %s: %w", path, err))
		}
		sum := sha256.Sum256(data)
		files[i].Bytes = int64(len(data))
		files[i].SHA256 = hex.EncodeToString(sum[:])
	}
	host, _ := os.Hostname()
	m := manifest{
		GeneratedAt:   time.Now().UTC().Format(time.RFC3339),
		Host:          host,
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		FFmpegVersion: ffmpegVersion(),
		Files:         files,
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		fatal(err)
	}
	if err := os.WriteFile(filepath.Join(*out, "manifest.json"), append(raw, '\n'), 0o644); err != nil {
		fatal(err)
	}
	fmt.Printf("fixtures ready in %s (%d files)\n", *out, len(files))
}

func writeStills(dir string, force bool) error {
	type still struct {
		name string
		make func() image.Image
		enc  func(string, image.Image) error
	}
	stills := []still{
		{"static-photo.jpg", photoLike, encodeJPEG},
		{"static-detail.png", highDetail, encodePNG},
		{"static-flat.png", flatBlocks, encodePNG},
		{"static-text.png", textScreenshot, encodePNG},
		{"static-alpha.png", alphaBlob, encodePNG},
	}
	for _, s := range stills {
		path := filepath.Join(dir, s.name)
		if !force && exists(path) {
			continue
		}
		if err := s.enc(path, s.make()); err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
	}
	return nil
}

func writeVideos(dir string, force bool) error {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return fmt.Errorf("ffmpeg not found on PATH: %w", err)
	}
	jobs := []struct {
		name string
		args []string
	}{
		{"video-moderate.mp4", []string{
			"-f", "lavfi", "-i", "testsrc2=size=720x1280:rate=15", "-t", "10",
			"-pix_fmt", "yuv420p", "-c:v", "libx264", "-preset", "veryfast", "-movflags", "+faststart",
		}},
		{"video-hard.mp4", []string{
			"-f", "lavfi", "-i", "mandelbrot=size=640x480:rate=15", "-t", "10",
			"-pix_fmt", "yuv420p", "-c:v", "libx264", "-preset", "veryfast", "-movflags", "+faststart",
		}},
		{"video-smooth.mp4", []string{
			"-f", "lavfi", "-i", "gradients=size=720x1280:rate=15", "-t", "10",
			"-pix_fmt", "yuv420p", "-c:v", "libx264", "-preset", "veryfast", "-movflags", "+faststart",
		}},
		{"video-short.mp4", []string{
			"-f", "lavfi", "-i", "testsrc2=size=720x1280:rate=15", "-t", "4",
			"-pix_fmt", "yuv420p", "-c:v", "libx264", "-preset", "veryfast", "-movflags", "+faststart",
		}},
		{"video-audio.mp4", []string{
			"-f", "lavfi", "-i", "testsrc2=size=720x1280:rate=15",
			"-f", "lavfi", "-i", "aevalsrc=0.35*sin(2*PI*(220+60*t)*t):s=48000:d=10",
			"-t", "10", "-pix_fmt", "yuv420p", "-c:v", "libx264", "-preset", "veryfast",
			"-c:a", "aac", "-b:a", "128k", "-shortest", "-movflags", "+faststart",
		}},
		{"audio-sweep.wav", []string{
			"-f", "lavfi", "-i", "aevalsrc=0.35*sin(2*PI*(220+60*t)*t):s=48000:d=10",
			"-c:a", "pcm_s16le",
		}},
	}
	for _, job := range jobs {
		path := filepath.Join(dir, job.name)
		if !force && exists(path) {
			continue
		}
		args := append([]string{"-hide_banner", "-loglevel", "error", "-y"}, job.args...)
		args = append(args, path)
		cmd := exec.Command("ffmpeg", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("ffmpeg %s: %w: %s", job.name, err, out)
		}
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func encodeJPEG(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return jpeg.Encode(f, img, &jpeg.Options{Quality: 90})
}

func encodePNG(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := png.Encoder{CompressionLevel: png.DefaultCompression}
	return enc.Encode(f, img)
}

func photoLike() image.Image {
	const w, h = 1600, 1200
	rng := rand.New(rand.NewSource(7))
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		fy := float64(y) / h
		for x := 0; x < w; x++ {
			fx := float64(x) / w
			r := 40 + 120*fx + 30*math.Sin(8*fy) + rng.NormFloat64()*5
			g := 60 + 100*fy + 25*math.Sin(10*fx+1.3) + rng.NormFloat64()*5
			b := 90 + 80*(1-fx*fy) + 20*math.Cos(12*fx+2*fy) + rng.NormFloat64()*5
			img.SetNRGBA(x, y, color.NRGBA{clamp(r), clamp(g), clamp(b), 255})
		}
	}
	return img
}

func highDetail() image.Image {
	const w, h = 1600, 1200
	rng := rand.New(rand.NewSource(11))
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			checker := float64(((x/3)+(y/3))%2) * 70
			v := 90 + 60*math.Sin(0.35*float64(x)) + 50*math.Cos(0.27*float64(y)) + checker + rng.NormFloat64()*18
			img.SetNRGBA(x, y, color.NRGBA{clamp(v), clamp(v * 0.7), clamp(255 - v), 255})
		}
	}
	return img
}

func flatBlocks() image.Image {
	const w, h = 1200, 1200
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), &image.Uniform{color.NRGBA{245, 245, 245, 255}}, image.Point{}, draw.Src)
	colors := []color.NRGBA{
		{37, 99, 235, 255}, {16, 185, 129, 255}, {245, 158, 11, 255}, {239, 68, 68, 255},
	}
	for i, c := range colors {
		r := image.Rect(80+i*270, 120+i*40, 80+i*270+240, 120+i*40+240)
		draw.Draw(img, r, &image.Uniform{c}, image.Point{}, draw.Src)
	}
	return img
}

func textScreenshot() image.Image {
	const w, h = 1200, 800
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), &image.Uniform{color.NRGBA{255, 255, 255, 255}}, image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(0, 0, w, 90), &image.Uniform{color.NRGBA{18, 140, 126, 255}}, image.Point{}, draw.Src)

	f, err := opentype.Parse(goregular.TTF)
	if err != nil {
		panic(err)
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: 26, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		panic(err)
	}
	defer face.Close()
	lines := []string{
		"Rhinzero benchmark fixture",
		"Pesan grup: info mabar malam ini",
		"Quoted reply: woiwowowosidbdj",
		"Timestamp 16:39 - delivered",
		"Reaction: fire 100 check",
		"Baris teks untuk mengukur ketajaman",
		"Sticker harus tetap terbaca",
	}
	d := &font.Drawer{Dst: img, Src: image.Black, Face: face}
	for i, line := range lines {
		d.Dot = fixed.P(60, 170+i*80)
		d.DrawString(line)
	}
	draw.Draw(img, image.Rect(60, 720, 1140, 724), &image.Uniform{color.NRGBA{180, 180, 180, 255}}, image.Point{}, draw.Src)
	return img
}

func alphaBlob() image.Image {
	const w, h = 1024, 1024
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	cx, cy := float64(w)/2, float64(h)/2
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dx, dy := float64(x)-cx, float64(y)-cy
			dist := math.Hypot(dx, dy)
			a := 1 - smoothstep(360, 470, dist)
			if a <= 0 {
				continue
			}
			img.SetNRGBA(x, y, color.NRGBA{
				clamp(120 + 100*dx/512),
				clamp(80 + 120*dy/512),
				clamp(200 - 60*dist/512),
				clamp(a * 255),
			})
		}
	}
	return img
}

func smoothstep(edge0, edge1, x float64) float64 {
	t := math.Max(0, math.Min(1, (x-edge0)/(edge1-edge0)))
	return t * t * (3 - 2*t)
}

func clamp(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func ffmpegVersion() string {
	out, err := exec.Command("ffmpeg", "-version").Output()
	if err != nil {
		return ""
	}
	for i := 0; i < len(out) && i < 200; i++ {
		if out[i] == '\n' {
			return string(out[:i])
		}
	}
	return string(out)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "genfixtures:", err)
	os.Exit(1)
}
