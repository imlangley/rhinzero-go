// Command report aggregates benchmark JSONL into summary.json and summary.md.
// It reads go-*.jsonl and node-v1.jsonl from one results directory; missing
// files are fine, so a host can contribute only Go or only Node data.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type row struct {
	Host       string  `json:"host"`
	Runtime    string  `json:"runtime"`
	Scenario   string  `json:"scenario"`
	Fixture    string  `json:"fixture"`
	Pipeline   string  `json:"pipeline"`
	Rung       string  `json:"rung"`
	Bitrate    string  `json:"bitrate"`
	Encoder    string  `json:"encoder"`
	Tier       string  `json:"tier"`
	Run        int     `json:"run"`
	TimeMS     float64 `json:"time_ms"`
	Bytes      int     `json:"bytes"`
	WebPBytes  int     `json:"webp_bytes"`
	OpusBytes  int     `json:"opus_bytes"`
	Frames     int     `json:"frames"`
	DurationMS int     `json:"duration_ms"`
	Waveform   int     `json:"waveform_bars"`
	SSIM       float64 `json:"ssim"`
	SSIMMin    float64 `json:"ssim_min"`
	SNRdB      float64 `json:"snr_db"`
	Error      string  `json:"error"`
	OK         *bool   `json:"ok"`
	Skipped    bool    `json:"skipped"`
	V1Head     string  `json:"v1_head"`
	NodeVer    string  `json:"node_version"`
	SharpVer   string  `json:"sharp_version"`
}

type agg struct {
	Scenario string
	Fixture  string
	Pipeline string
	Rung     string
	Bitrate  string
	Encoder  string
	Tier     string
	N        int
	Times    []float64
	Bytes    []float64
	WebP     []float64
	Opus     []float64
	SSIM     []float64
	SSIMMin  []float64
	SNR      []float64
	Frames   int
	Duration int
}

func (a *agg) add(r row) {
	a.N++
	a.Times = append(a.Times, r.TimeMS)
	if r.Bytes > 0 {
		a.Bytes = append(a.Bytes, float64(r.Bytes))
	}
	if r.WebPBytes > 0 {
		a.WebP = append(a.WebP, float64(r.WebPBytes))
	}
	if r.OpusBytes > 0 {
		a.Opus = append(a.Opus, float64(r.OpusBytes))
	}
	if r.SSIM > 0 {
		a.SSIM = append(a.SSIM, r.SSIM)
	}
	if r.SSIMMin > 0 {
		a.SSIMMin = append(a.SSIMMin, r.SSIMMin)
	}
	if r.SNRdB != 0 {
		a.SNR = append(a.SNR, r.SNRdB)
	}
	if r.Frames > 0 {
		a.Frames = r.Frames
	}
	if r.DurationMS > 0 {
		a.Duration = r.DurationMS
	}
	if a.Encoder == "" {
		a.Encoder = r.Encoder
	}
	if a.Tier == "" {
		a.Tier = r.Tier
	}
}

func main() {
	dir := flag.String("dir", "", "results directory")
	flag.Parse()
	if *dir == "" {
		fatal("missing -dir")
	}
	rows, err := load(*dir)
	if err != nil {
		fatal(err)
	}
	if len(rows) == 0 {
		fatal("no rows found")
	}
	groups := map[string]*agg{}
	for _, r := range rows {
		if r.Error != "" || r.Skipped || (r.OK != nil && !*r.OK) {
			continue
		}
		key := strings.Join([]string{r.Scenario, r.Fixture, r.Pipeline, r.Rung, r.Bitrate}, "|")
		g := groups[key]
		if g == nil {
			g = &agg{Scenario: r.Scenario, Fixture: r.Fixture, Pipeline: r.Pipeline, Rung: r.Rung, Bitrate: r.Bitrate}
			groups[key] = g
		}
		g.add(r)
	}
	list := make([]*agg, 0, len(groups))
	for _, g := range groups {
		list = append(list, g)
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.Scenario != b.Scenario {
			return a.Scenario < b.Scenario
		}
		if a.Fixture != b.Fixture {
			return a.Fixture < b.Fixture
		}
		if a.Pipeline != b.Pipeline {
			return a.Pipeline < b.Pipeline
		}
		if a.Rung != b.Rung {
			return a.Rung < b.Rung
		}
		return a.Bitrate < b.Bitrate
	})

	summary := buildSummary(list, *dir)
	raw, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		fatal(err)
	}
	if err := os.WriteFile(filepath.Join(*dir, "summary.json"), append(raw, '\n'), 0o644); err != nil {
		fatal(err)
	}
	md := renderMarkdown(list, rows, *dir)
	if err := os.WriteFile(filepath.Join(*dir, "summary.md"), []byte(md), 0o644); err != nil {
		fatal(err)
	}
	fmt.Printf("wrote %s and %s\n", filepath.Join(*dir, "summary.json"), filepath.Join(*dir, "summary.md"))
}

func load(dir string) ([]row, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var rows []row
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var r row
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			rows = append(rows, r)
		}
	}
	return rows, nil
}

type summaryGroup struct {
	Scenario string   `json:"scenario"`
	Fixture  string   `json:"fixture"`
	Pipeline string   `json:"pipeline"`
	Rung     string   `json:"rung,omitempty"`
	Bitrate  string   `json:"bitrate,omitempty"`
	Encoder  string   `json:"encoder,omitempty"`
	Tier     string   `json:"tier,omitempty"`
	N        int      `json:"n"`
	MedianMS float64  `json:"median_ms"`
	MinMS    float64  `json:"min_ms"`
	Bytes    *float64 `json:"bytes,omitempty"`
	WebP     *float64 `json:"webp_bytes,omitempty"`
	Opus     *float64 `json:"opus_bytes,omitempty"`
	SSIM     *float64 `json:"ssim,omitempty"`
	SSIMMin  *float64 `json:"ssim_min,omitempty"`
	SNRdB    *float64 `json:"snr_db,omitempty"`
	Frames   int      `json:"frames,omitempty"`
	Duration int      `json:"duration_ms,omitempty"`
}

func buildSummary(list []*agg, dir string) map[string]any {
	out := []summaryGroup{}
	for _, g := range list {
		out = append(out, summaryGroup{
			Scenario: g.Scenario, Fixture: g.Fixture, Pipeline: g.Pipeline, Rung: g.Rung, Bitrate: g.Bitrate,
			Encoder: g.Encoder, Tier: g.Tier, N: g.N,
			MedianMS: round(median(g.Times)), MinMS: round(minOf(g.Times)),
			Bytes: opt(g.Bytes), WebP: opt(g.WebP), Opus: opt(g.Opus),
			SSIM: opt(g.SSIM), SSIMMin: opt(g.SSIMMin), SNRdB: opt(g.SNR),
			Frames: g.Frames, Duration: g.Duration,
		})
	}
	meta := map[string]any{}
	for _, name := range []string{"go-meta.json", "node-meta.json"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			var m any
			if json.Unmarshal(raw, &m) == nil {
				meta[name] = m
			}
		}
	}
	return map[string]any{"groups": out, "meta": meta}
}

func renderMarkdown(list []*agg, rows []row, dir string) string {
	var b strings.Builder
	b.WriteString("# Local media benchmark\n\n")
	b.WriteString("Synthetic fixtures; Go vs the real v1 Node pipeline. ")
	b.WriteString("Times are wall-clock per run, bytes are final WebP/Opus bytes after EXIF.\n\n")
	for _, name := range []string{"go-meta.json", "node-meta.json"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		b.WriteString("## " + name + "\n\n")
		for _, key := range []string{"host", "os", "arch", "go_version", "gomaxprocs", "ffmpeg", "node_version", "platform", "sharp_version", "v1_head", "cpu_model", "cpu_count"} {
			if v, ok := m[key]; ok && fmt.Sprint(v) != "" {
				fmt.Fprintf(&b, "- %s: %v\n", key, v)
			}
		}
		b.WriteString("\n")
	}

	b.WriteString("## Static stickers\n\n")
	b.WriteString("| fixture | pipeline | n | bytes | median ms | min ms | SSIM | encoder |\n|---|---|---:|---:|---:|---:|---:|---|\n")
	for _, g := range list {
		if g.Scenario != "sticker-static" {
			continue
		}
		fmt.Fprintf(&b, "| %s | %s | %d | %s | %.1f | %.1f | %s | %s |\n",
			g.Fixture, g.Pipeline, g.N, fmtOpt(g.Bytes), median(g.Times), minOf(g.Times), fmtSSIM(g.SSIM), g.Encoder)
	}

	b.WriteString("\n## Animated stickers (end-to-end)\n\n")
	b.WriteString("| fixture | pipeline | n | bytes | median ms | frames | duration ms | SSIM | SSIM min | tier |\n|---|---|---:|---:|---:|---:|---:|---:|---:|---|\n")
	for _, g := range list {
		if g.Scenario != "sticker-animated" || (g.Pipeline != "go-convert" && g.Pipeline != "v1-exif-vid") {
			continue
		}
		fmt.Fprintf(&b, "| %s | %s | %d | %s | %.1f | %d | %d | %s | %s | %s |\n",
			g.Fixture, g.Pipeline, g.N, fmtOpt(g.Bytes), median(g.Times), g.Frames, g.Duration, fmtSSIM(g.SSIM), fmtSSIM(g.SSIMMin), g.Tier)
	}

	b.WriteString("\n## Fixed rungs (10 s)\n\n")
	b.WriteString("| fixture | rung | bytes | median ms | SSIM | SSIM min |\n|---|---|---:|---:|---:|---:|\n")
	for _, g := range list {
		if g.Scenario != "sticker-animated" || g.Pipeline != "go-rung" {
			continue
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %.1f | %s | %s |\n", g.Fixture, g.Rung, fmtOpt(g.Bytes), median(g.Times), fmtSSIM(g.SSIM), fmtSSIM(g.SSIMMin))
	}

	b.WriteString("\n## Encoder variants (video-moderate, 384/12/q60)\n\n")
	b.WriteString("| variant | bytes | median ms | SSIM |\n|---|---:|---:|---:|\n")
	for _, g := range list {
		if g.Pipeline != "go-variant" {
			continue
		}
		fmt.Fprintf(&b, "| %s | %s | %.1f | %s |\n", g.Rung, fmtOpt(g.Bytes), median(g.Times), fmtSSIM(g.SSIM))
	}

	b.WriteString("\n## Sound sticker\n\n")
	b.WriteString("| pipeline | bitrate | n | bytes | webp | opus | median ms | SNR dB |\n|---|---|---:|---:|---:|---:|---:|---:|\n")
	for _, g := range list {
		if g.Scenario != "sound-sticker" && g.Scenario != "sound-opus" && g.Scenario != "sound-waveform" {
			continue
		}
		fmt.Fprintf(&b, "| %s | %s | %d | %s | %s | %s | %.1f | %s |\n",
			g.Pipeline, g.Bitrate, g.N, fmtOpt(g.Bytes), fmtOpt(g.WebP), fmtOpt(g.Opus), median(g.Times), fmtOpt(g.SNR))
	}

	b.WriteString("\n## Quote pipeline\n\n")
	b.WriteString("| pipeline | n | bytes | median ms |\n|---|---:|---:|---:|\n")
	for _, g := range list {
		if g.Scenario != "qc" {
			continue
		}
		fmt.Fprintf(&b, "| %s | %d | %s | %.1f |\n", g.Pipeline, g.N, fmtOpt(g.Bytes), median(g.Times))
	}

	b.WriteString("\n## Converter\n\n")
	b.WriteString("| pipeline | n | bytes | median ms |\n|---|---:|---:|---:|\n")
	for _, g := range list {
		if g.Scenario != "convert" {
			continue
		}
		fmt.Fprintf(&b, "| %s | %d | %s | %.1f |\n", g.Pipeline, g.N, fmtOpt(g.Bytes), median(g.Times))
	}

	b.WriteString("\n## Blocked / failed rows\n\n")
	failures := map[string]int{}
	for _, r := range rows {
		if r.Error == "" {
			continue
		}
		key := fmt.Sprintf("%s %s/%s: %s", r.Runtime, r.Scenario, r.Pipeline, r.Error)
		failures[key]++
	}
	if len(failures) == 0 {
		b.WriteString("- none\n")
	} else {
		keys := make([]string, 0, len(failures))
		for key := range failures {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Fprintf(&b, "- %d× %s\n", failures[key], key)
		}
	}

	b.WriteString("\n## Notes\n\n")
	b.WriteString("- SSIM is an 8x8-window luminance score against the source at 512x512; animated values are the mean over frames.\n")
	b.WriteString("- Sound SNR aligns the decoded Opus to the source PCM before measuring; it is a rough codec-loss proxy, not a perceptual score.\n")
	b.WriteString("- Go and Node runs use the ffmpeg binary each pipeline resolves on that host; versions are recorded above.\n")
	b.WriteString("- Outputs are kept under `go/` and `v1/` for re-analysis and are git-ignored; JSONL and this summary are committed.\n")
	return b.String()
}

func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64{}, values...)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}

func minOf(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	m := values[0]
	for _, v := range values[1:] {
		if v < m {
			m = v
		}
	}
	return m
}

func opt(values []float64) *float64 {
	if len(values) == 0 {
		return nil
	}
	v := round(median(values))
	return &v
}

func round(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100
}

func fmtOpt(values []float64) string {
	if len(values) == 0 {
		return "-"
	}
	return fmt.Sprintf("%.0f", median(values))
}

func fmtSSIM(values []float64) string {
	if len(values) == 0 {
		return "-"
	}
	return fmt.Sprintf("%.3f", median(values))
}

func fatal(err any) {
	fmt.Fprintln(os.Stderr, "report:", err)
	os.Exit(1)
}
