package commands

// Sound-sticker and quote-pipeline benchmark matrix. Gated by BENCH_MATRIX=1;
// the driver supplies BENCH_FIXTURES/BENCH_OUT. Sound metrics include the real
// Opus bytes, decoded duration and an aligned SNR against the source PCM.

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	ffmpeg "github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/media/quote"
	"github.com/imlangley/rhinzero-go/internal/media/sticker"
)

type soundRow struct {
	Host       string  `json:"host"`
	Scenario   string  `json:"scenario"`
	Fixture    string  `json:"fixture"`
	Pipeline   string  `json:"pipeline"`
	Bitrate    string  `json:"bitrate,omitempty"`
	Run        int     `json:"run"`
	TimeMS     float64 `json:"time_ms"`
	Bytes      int     `json:"bytes"`
	WebPBytes  int     `json:"webp_bytes,omitempty"`
	OpusBytes  int     `json:"opus_bytes,omitempty"`
	DurationMS int     `json:"duration_ms,omitempty"`
	Waveform   int     `json:"waveform_bars,omitempty"`
	SNRdB      float64 `json:"snr_db,omitempty"`
	Error      string  `json:"error,omitempty"`
}

func soundSetup(t *testing.T) (fixtures, out, host string, runs int, emit func(soundRow)) {
	t.Helper()
	if os.Getenv("BENCH_MATRIX") == "" {
		t.Skip("set BENCH_MATRIX=1 to run the sound benchmark matrix")
	}
	fixtures = os.Getenv("BENCH_FIXTURES")
	out = os.Getenv("BENCH_OUT")
	if fixtures == "" || out == "" {
		t.Fatal("BENCH_FIXTURES and BENCH_OUT are required")
	}
	runs = 3
	if raw := os.Getenv("BENCH_RUNS"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			runs = n
		}
	}
	if err := os.MkdirAll(filepath.Join(out, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	host, _ = os.Hostname()
	path := filepath.Join(out, "go-commands.jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	emit = func(row soundRow) {
		row.Host = host
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(append(raw, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	return fixtures, out, host, runs, emit
}

func TestBenchSoundMatrix(t *testing.T) {
	fixtures, out, _, runs, emit := soundSetup(t)
	video, err := os.ReadFile(filepath.Join(fixtures, "video-audio.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	meta := sticker.Metadata{PackName: "『 R 』", Publisher: "『 R 』"}

	for run := 0; run < runs; run++ {
		start := time.Now()
		webp, opus, durationMS, waveform, err := makeSoundSticker(ctx, video, meta)
		elapsed := time.Since(start)
		if err != nil {
			emit(soundRow{Scenario: "sound-sticker", Fixture: "video-audio.mp4", Pipeline: "go-makeSoundSticker", Run: run, Error: err.Error()})
			continue
		}
		_ = os.WriteFile(filepath.Join(out, "go", "video-audio.sound.webp"), webp, 0o644)
		_ = os.WriteFile(filepath.Join(out, "go", "video-audio.sound.opus"), opus, 0o644)
		emit(soundRow{Scenario: "sound-sticker", Fixture: "video-audio.mp4", Pipeline: "go-makeSoundSticker", Run: run,
			TimeMS: msFloat(elapsed), WebPBytes: len(webp), OpusBytes: len(opus), DurationMS: int(durationMS), Waveform: len(waveform)})
	}

	refPCM, err := transcodePCM(ctx, video, 16000)
	if err != nil {
		t.Fatalf("reference PCM: %v", err)
	}
	for _, bitrate := range []string{"32k", "48k", "64k", "96k"} {
		bitrate := bitrate
		for run := 0; run < runs; run++ {
			args := []string{
				"-map", "0:a:0", "-vn", "-t", "10", "-c:a", "libopus", "-f", "ogg",
				"-b:a", bitrate, "-ac", "1", "-ar", "48000", "-map_metadata", "-1",
				"-application", "voip", "-compression_level", "5", "-page_duration", "20000",
			}
			start := time.Now()
			opus, err := soundTranscode(ctx, video, args, ffmpeg.MaxConvertOutputBytes)
			elapsed := time.Since(start)
			row := soundRow{Scenario: "sound-opus", Fixture: "video-audio.mp4", Pipeline: "go-opus", Bitrate: bitrate, Run: run,
				TimeMS: msFloat(elapsed), Bytes: len(opus)}
			if err != nil {
				row.Error = err.Error()
				emit(row)
				continue
			}
			_ = os.WriteFile(filepath.Join(out, "go", "video-audio."+bitrate+".opus"), opus, 0o644)
			decoded, err := transcodePCM(ctx, opus, 16000)
			if err == nil {
				row.SNRdB = alignedSNR(refPCM, decoded, 16000)
			}
			emit(row)
		}
	}

	// Waveform cost on the reference PCM (64 bars, v1 algorithm).
	for run := 0; run < runs; run++ {
		start := time.Now()
		bars := soundWaveform(refPCM)
		elapsed := time.Since(start)
		emit(soundRow{Scenario: "sound-waveform", Fixture: "video-audio.mp4", Pipeline: "go-waveform", Run: run,
			TimeMS: msFloat(elapsed), Waveform: len(bars)})
	}
}

func TestBenchQCMatrix(t *testing.T) {
	_, out, _, runs, emit := soundSetup(t)
	ctx := context.Background()
	in := quote.Input{Text: "info mabar malam ini ges 🔥", SenderName: "Raka", Group: true, Timestamp: "16:39",
		Quote: &quote.Quote{SenderName: "GGG", Text: "woiwowowosidbdj"}}
	meta := sticker.Metadata{PackName: "『 R 』", Publisher: "『 R 』"}

	for run := 0; run < runs; run++ {
		start := time.Now()
		pngBytes, err := renderQuotePNG(in)
		renderPNG := time.Since(start)
		if err == nil {
			emit(soundRow{Scenario: "qc", Fixture: "quote", Pipeline: "go-render-png", Run: run,
				TimeMS: msFloat(renderPNG), Bytes: len(pngBytes)})
		} else {
			emit(soundRow{Scenario: "qc", Fixture: "quote", Pipeline: "go-render-png", Run: run, Error: err.Error()})
		}

		start = time.Now()
		canvas, err := quote.RenderImage(in)
		renderImage := time.Since(start)
		if err != nil {
			emit(soundRow{Scenario: "qc", Fixture: "quote", Pipeline: "go-render-image", Run: run, Error: err.Error()})
			continue
		}
		emit(soundRow{Scenario: "qc", Fixture: "quote", Pipeline: "go-render-image", Run: run,
			TimeMS: msFloat(renderImage)})

		start = time.Now()
		webp, tier, err := ffmpeg.ConvertImageToSticker(ctx, canvas, meta)
		encode := time.Since(start)
		row := soundRow{Scenario: "qc", Fixture: "quote", Pipeline: "go-encode", Run: run,
			TimeMS: msFloat(encode), Bytes: len(webp)}
		if err != nil {
			row.Error = err.Error()
		} else {
			_ = os.WriteFile(filepath.Join(out, "go", "quote.webp"), webp, 0o644)
			row.WebPBytes = len(webp)
			row.Bitrate = tier.Encoder
		}
		emit(row)

		// The production path: render image + encode in one request.
		start = time.Now()
		if canvas2, err := quote.RenderImage(in); err == nil {
			if webp2, _, err := ffmpeg.ConvertImageToSticker(ctx, canvas2, meta); err == nil {
				emit(soundRow{Scenario: "qc", Fixture: "quote", Pipeline: "go-pipeline", Run: run,
					TimeMS: msFloat(time.Since(start)), Bytes: len(webp2)})
			} else {
				emit(soundRow{Scenario: "qc", Fixture: "quote", Pipeline: "go-pipeline", Run: run, Error: err.Error()})
			}
		}
	}
}

func msFloat(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000
}

// transcodePCM extracts mono s16le PCM at rate Hz, capped at 10 s.
func transcodePCM(ctx context.Context, input []byte, rate int) ([]byte, error) {
	args := []string{"-map", "0:a:0", "-vn", "-t", "10", "-ac", "1", "-ar", strconv.Itoa(rate), "-f", "s16le"}
	capBytes := int64(rate * 2 * 10)
	return soundTranscode(ctx, input, args, capBytes)
}

// alignedSNR finds the lag with the highest short-window correlation, then
// measures signal-to-noise over the aligned overlap.
func alignedSNR(ref, test []byte, rate int) float64 {
	r := toSamples(ref)
	t := toSamples(test)
	if len(r) == 0 || len(t) == 0 {
		return 0
	}
	window := rate * 2 // 2 s
	if window > len(r) {
		window = len(r)
	}
	if window > len(t) {
		window = len(t)
	}
	probe := window
	if probe > 8000 {
		probe = 8000
	}
	bestLag, bestCorr := 0, math.Inf(-1)
	// Both sides are ffmpeg-decoded to the same rate, so the remaining codec
	// delay is only a few samples; a wide search would lock onto a periodic
	// peak of the sweep instead. Start past the largest lag so negative lags
	// have valid samples on both sides.
	maxLag := rate / 800
	if maxLag < 8 {
		maxLag = 8
	}
	start0 := maxLag
	if start0+probe+maxLag > len(r) {
		start0 = 0
	}
	for lag := -maxLag; lag <= maxLag; lag++ {
		startT := start0 + lag
		if startT < 0 || startT+probe+1 > len(t) || start0+probe > len(r) {
			continue
		}
		var corr float64
		for i := 0; i < probe; i++ {
			corr += float64(r[start0+i]) * float64(t[startT+i])
		}
		if corr > bestCorr {
			bestCorr, bestLag = corr, lag
		}
	}
	// Refine per window below; a single global sub-sample delay would still
	// drift across ten seconds.
	// Codec delay drifts by a few samples over ten seconds (AAC priming and
	// resampler phase), so a single global lag cannot align the whole file.
	// Re-align each 0.5 s window around the previous lag before accumulating.
	win := rate / 2
	if win > len(r) {
		win = len(r)
	}
	var sig, noise float64
	lag := bestLag
	for start := start0; start+win <= len(r); start += win {
		localLag, localCorr := lag, math.Inf(-1)
		for l := lag - 5; l <= lag+5; l++ {
			j := start + l
			if j < 0 || j+win+1 > len(t) {
				continue
			}
			var corr float64
			for i := 0; i < win; i++ {
				corr += float64(r[start+i]) * float64(t[j+i])
			}
			if corr > localCorr {
				localCorr, localLag = corr, l
			}
		}
		// Integer alignment is enough here: both sides are decoded by the same
		// ffmpeg resampler, and linear fractional interpolation distorts the
		// sweep more than the sub-sample delay it recovers.
		for i := 0; i < win; i++ {
			j := start + localLag + i
			if j < 0 || j >= len(t) {
				continue
			}
			sig += float64(r[start+i]) * float64(r[start+i])
			d := float64(r[start+i]) - float64(t[j])
			noise += d * d
		}
		lag = localLag
	}
	if noise == 0 {
		return 99
	}
	if sig == 0 {
		return 0
	}
	return 10 * math.Log10(sig/noise)
}

func toSamples(pcm []byte) []int16 {
	n := len(pcm) / 2
	out := make([]int16, n)
	for i := 0; i < n; i++ {
		out[i] = int16(binary.LittleEndian.Uint16(pcm[i*2:]))
	}
	return out
}
