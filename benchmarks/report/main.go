// Command report aggregates benchmark JSONL into summary.json and summary.md.
// It reads go-*.jsonl and node-v1.jsonl from one results directory; missing
// files are fine, so a host can contribute only Go or only Node data. Raw
// `*.bench.txt` logs from standard `go test -bench` runs are also accepted.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type row struct {
	Host       string   `json:"host"`
	Runtime    string   `json:"runtime"`
	Scenario   string   `json:"scenario"`
	Fixture    string   `json:"fixture"`
	Pipeline   string   `json:"pipeline"`
	Rung       string   `json:"rung"`
	Bitrate    string   `json:"bitrate"`
	Encoder    string   `json:"encoder"`
	Tier       string   `json:"tier"`
	Run        int      `json:"run"`
	TimeMS     float64  `json:"time_ms"`
	NSOP       *float64 `json:"ns_op"`
	Bytes      int      `json:"bytes"`
	WebPBytes  int      `json:"webp_bytes"`
	OpusBytes  int      `json:"opus_bytes"`
	Frames     int      `json:"frames"`
	DurationMS int      `json:"duration_ms"`
	Waveform   int      `json:"waveform_bars"`
	SSIM       float64  `json:"ssim"`
	SSIMMin    float64  `json:"ssim_min"`
	SNRdB      float64  `json:"snr_db"`
	Error      string   `json:"error"`
	OK         *bool    `json:"ok"`
	Skipped    bool     `json:"skipped"`
	V1Head     string   `json:"v1_head"`
	NodeVer    string   `json:"node_version"`
	SharpVer   string   `json:"sharp_version"`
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
	NSOP     []float64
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
	if r.NSOP != nil {
		a.NSOP = append(a.NSOP, *r.NSOP)
	} else {
		a.NSOP = append(a.NSOP, r.TimeMS*1e6)
	}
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

type benchSample struct {
	File       string  `json:"file"`
	Line       int     `json:"line"`
	Sample     int     `json:"sample"`
	Name       string  `json:"name"`
	Iterations int64   `json:"iterations"`
	NSOP       float64 `json:"ns_op"`
	BOP        float64 `json:"b_op"`
	AllocsOP   float64 `json:"allocs_op"`
}

type benchGroup struct {
	File           string  `json:"file"`
	Name           string  `json:"name"`
	N              int     `json:"n"`
	MedianNSOP     float64 `json:"median_ns_op"`
	MinNSOP        float64 `json:"min_ns_op"`
	MedianBOP      float64 `json:"median_b_op"`
	MinBOP         float64 `json:"min_b_op"`
	MedianAllocsOP float64 `json:"median_allocs_op"`
	MinAllocsOP    float64 `json:"min_allocs_op"`
}

type benchKey struct {
	File string
	Name string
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
	bench, err := loadBench(*dir)
	if err != nil {
		fatal(err)
	}
	if len(rows) == 0 && len(bench) == 0 {
		fatal("no rows or benchmark samples found")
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

	summary := buildSummary(list, bench, *dir)
	raw, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		fatal(err)
	}
	if err := os.WriteFile(filepath.Join(*dir, "summary.json"), append(raw, '\n'), 0o644); err != nil {
		fatal(err)
	}
	md := renderMarkdown(list, rows, bench, *dir)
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

var mediaScenarios = map[string]bool{
	"sticker-static": true, "sticker-animated": true,
	"sound-sticker": true, "sound-opus": true, "sound-waveform": true,
	"qc": true, "convert": true,
}

func isMediaScenario(name string) bool {
	return mediaScenarios[name]
}

var benchTimeUnits = []struct {
	unit string
	ns   float64
}{
	{"ns/op", 1},
	{"us/op", 1e3},
	{"µs/op", 1e3},
	{"ms/op", 1e6},
	{"s/op", 1e9},
}

// parseBenchLine accepts one standard successful `go test -bench -benchmem`
// result line. Other output (PASS, ok, goos, cpu, ...) is ignored.
func parseBenchLine(line string) (benchSample, bool, error) {
	var s benchSample
	if !strings.HasPrefix(line, "Benchmark") {
		return s, false, nil
	}
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return s, false, fmt.Errorf("benchmark line has no iteration count")
	}
	s.Name = fields[0]
	iters, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || iters <= 0 {
		return s, false, fmt.Errorf("invalid iteration count %q", fields[1])
	}
	s.Iterations = iters
	rest := fields[2:]
	if len(rest)%2 != 0 {
		return s, false, fmt.Errorf("truncated metric pair %q", rest[len(rest)-1])
	}
	metrics := map[string]float64{}
	for i := 0; i < len(rest); i += 2 {
		v, err := strconv.ParseFloat(rest[i], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return s, false, fmt.Errorf("invalid metric value %q (must be finite and non-negative)", rest[i])
		}
		unit := rest[i+1]
		if _, dup := metrics[unit]; dup {
			return s, false, fmt.Errorf("duplicate metric %q", unit)
		}
		metrics[unit] = v
	}
	foundUnit := ""
	for _, u := range benchTimeUnits {
		v, ok := metrics[u.unit]
		if !ok {
			continue
		}
		if foundUnit != "" {
			return s, false, fmt.Errorf("ambiguous time units %q and %q", foundUnit, u.unit)
		}
		foundUnit = u.unit
		s.NSOP = v * u.ns
	}
	if foundUnit == "" {
		return s, false, fmt.Errorf("missing ns/op")
	}
	if math.IsNaN(s.NSOP) || math.IsInf(s.NSOP, 0) {
		return s, false, fmt.Errorf("time metric overflows ns/op")
	}
	bop, ok := metrics["B/op"]
	if !ok {
		return s, false, fmt.Errorf("missing B/op (run benchmarks with -benchmem)")
	}
	s.BOP = bop
	allocs, ok := metrics["allocs/op"]
	if !ok {
		return s, false, fmt.Errorf("missing allocs/op (run benchmarks with -benchmem)")
	}
	s.AllocsOP = allocs
	return s, true, nil
}

func loadBench(dir string) ([]benchSample, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var samples []benchSample
	index := map[benchKey]int{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".bench.txt") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		for i, line := range strings.Split(string(raw), "\n") {
			s, ok, err := parseBenchLine(strings.TrimSpace(line))
			if err != nil {
				return nil, fmt.Errorf("%s:%d: %w", name, i+1, err)
			}
			if !ok {
				continue
			}
			s.File = name
			s.Line = i + 1
			key := benchKey{File: name, Name: s.Name}
			index[key]++
			s.Sample = index[key]
			samples = append(samples, s)
		}
	}
	return samples, nil
}

func aggregateBench(samples []benchSample) []benchGroup {
	byKey := map[benchKey][]benchSample{}
	var keys []benchKey
	for _, s := range samples {
		key := benchKey{File: s.File, Name: s.Name}
		if _, ok := byKey[key]; !ok {
			keys = append(keys, key)
		}
		byKey[key] = append(byKey[key], s)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].File != keys[j].File {
			return keys[i].File < keys[j].File
		}
		return keys[i].Name < keys[j].Name
	})
	out := make([]benchGroup, 0, len(keys))
	for _, key := range keys {
		list := byKey[key]
		ns := make([]float64, 0, len(list))
		bop := make([]float64, 0, len(list))
		allocs := make([]float64, 0, len(list))
		for _, s := range list {
			ns = append(ns, s.NSOP)
			bop = append(bop, s.BOP)
			allocs = append(allocs, s.AllocsOP)
		}
		out = append(out, benchGroup{
			File: key.File, Name: key.Name, N: len(list),
			MedianNSOP: round(median(ns)), MinNSOP: round(minOf(ns)),
			MedianBOP: round(median(bop)), MinBOP: round(minOf(bop)),
			MedianAllocsOP: round(median(allocs)), MinAllocsOP: round(minOf(allocs)),
		})
	}
	return out
}

type summaryGroup struct {
	Scenario   string   `json:"scenario"`
	Fixture    string   `json:"fixture"`
	Pipeline   string   `json:"pipeline"`
	Rung       string   `json:"rung,omitempty"`
	Bitrate    string   `json:"bitrate,omitempty"`
	Encoder    string   `json:"encoder,omitempty"`
	Tier       string   `json:"tier,omitempty"`
	N          int      `json:"n"`
	MedianMS   float64  `json:"median_ms"`
	MinMS      float64  `json:"min_ms"`
	MedianNSOP *float64 `json:"median_ns_op,omitempty"`
	MinNSOP    *float64 `json:"min_ns_op,omitempty"`
	Bytes      *float64 `json:"bytes,omitempty"`
	WebP       *float64 `json:"webp_bytes,omitempty"`
	Opus       *float64 `json:"opus_bytes,omitempty"`
	SSIM       *float64 `json:"ssim,omitempty"`
	SSIMMin    *float64 `json:"ssim_min,omitempty"`
	SNRdB      *float64 `json:"snr_db,omitempty"`
	Frames     int      `json:"frames,omitempty"`
	Duration   int      `json:"duration_ms,omitempty"`
}

func buildSummary(list []*agg, bench []benchSample, dir string) map[string]any {
	out := []summaryGroup{}
	for _, g := range list {
		media := isMediaScenario(g.Scenario)
		medianMS := median(g.Times)
		minMS := minOf(g.Times)
		if media {
			medianMS = round(medianMS)
			minMS = round(minMS)
		}
		sg := summaryGroup{
			Scenario: g.Scenario, Fixture: g.Fixture, Pipeline: g.Pipeline, Rung: g.Rung, Bitrate: g.Bitrate,
			Encoder: g.Encoder, Tier: g.Tier, N: g.N,
			MedianMS: medianMS, MinMS: minMS,
			Bytes: opt(g.Bytes), WebP: opt(g.WebP), Opus: opt(g.Opus),
			SSIM: opt(g.SSIM), SSIMMin: opt(g.SSIMMin), SNRdB: opt(g.SNR),
			Frames: g.Frames, Duration: g.Duration,
		}
		if !media {
			sg.MedianNSOP = floatPtr(median(g.NSOP))
			sg.MinNSOP = floatPtr(minOf(g.NSOP))
		}
		out = append(out, sg)
	}
	meta := map[string]any{}
	for _, name := range []string{"go-meta.json", "node-meta.json", "local-meta.json", "node-local-meta.json"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			var m any
			if json.Unmarshal(raw, &m) == nil {
				meta[name] = m
			}
		}
	}
	summary := map[string]any{"groups": out, "meta": meta}
	if len(bench) > 0 {
		summary["benchmarks"] = map[string]any{
			"samples": bench,
			"groups":  aggregateBench(bench),
		}
	}
	return summary
}

func renderMarkdown(list []*agg, rows []row, bench []benchSample, dir string) string {
	var b strings.Builder
	hasMedia := false
	for _, g := range list {
		if isMediaScenario(g.Scenario) {
			hasMedia = true
			break
		}
	}
	if !hasMedia {
		for _, r := range rows {
			if isMediaScenario(r.Scenario) {
				hasMedia = true
				break
			}
		}
	}
	if !hasMedia {
		b.WriteString("# Local benchmark\n\n")
		b.WriteString("Local component measurements (`testing.B` and per-operation JSONL) from this host. ")
		b.WriteString("These are isolated local microbenchmarks, not provider, WhatsApp, or live end-to-end timings.\n\n")
	} else {
		b.WriteString("# Local media benchmark\n\n")
		b.WriteString("Synthetic fixtures; Go vs the real v1 Node pipeline. ")
		b.WriteString("Times are wall-clock per run, bytes are final WebP/Opus bytes after EXIF.\n\n")
	}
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
	for _, name := range []string{"local-meta.json", "node-local-meta.json"} {
		if raw, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			var m map[string]any
			if json.Unmarshal(raw, &m) == nil {
				writeLocalMeta(&b, name, m)
			}
		}
	}

	if hasMedia {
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
	}

	if len(bench) > 0 {
		b.WriteString("\n## Go testing.B (component, isolated local)\n\n")
		b.WriteString("| file | benchmark | samples | median ns/op | min ns/op | B/op | allocs/op |\n|---|---|---:|---:|---:|---:|---:|\n")
		for _, g := range aggregateBench(bench) {
			fmt.Fprintf(&b, "| %s | %s | %d | %.2f | %.2f | %.0f | %.0f |\n",
				g.File, g.Name, g.N, g.MedianNSOP, g.MinNSOP, g.MedianBOP, g.MedianAllocsOP)
		}
	}

	var other []*agg
	for _, g := range list {
		if !isMediaScenario(g.Scenario) {
			other = append(other, g)
		}
	}
	if len(other) > 0 {
		b.WriteString("\n## Other local scenarios\n\n")
		b.WriteString("| scenario | fixture | pipeline | n | median ns/op | min ns/op | median ms | min ms | bytes |\n|---|---|---|---:|---:|---:|---:|---:|---:|\n")
		for _, g := range other {
			fmt.Fprintf(&b, "| %s | %s | %s | %d | %s | %s | %.6f | %.6f | %s |\n",
				g.Scenario, g.Fixture, g.Pipeline, g.N, fmtMedian6(g.NSOP), fmtMin6(g.NSOP), median(g.Times), minOf(g.Times), fmtOpt(g.Bytes))
		}
	}

	if len(rows) > 0 {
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
	}

	if len(list) > 0 || len(bench) > 0 {
		b.WriteString("\n## Notes\n\n")
		if hasMedia {
			b.WriteString("- SSIM is an 8x8-window luminance score against the source at 512x512; animated values are the mean over frames.\n")
			b.WriteString("- Sound SNR aligns the decoded Opus to the source PCM before measuring; it is a rough codec-loss proxy, not a perceptual score.\n")
			b.WriteString("- Go and Node runs use the ffmpeg binary each pipeline resolves on that host; versions are recorded above.\n")
			b.WriteString("- Outputs are kept under `go/` and `v1/` for re-analysis and are git-ignored; JSONL and this summary are committed.\n")
		}
		if len(list) > 0 && !hasMedia {
			b.WriteString("- Non-media JSONL rows are isolated local component measurements from this host; they exclude provider, WhatsApp, and live end-to-end latency.\n")
		}
		if len(bench) > 0 {
			b.WriteString("- `testing.B` numbers are in-process component measurements on this host; they exclude provider, WhatsApp, and live end-to-end latency.\n")
			b.WriteString("- Benchmark groups use source log file plus the printed name (including the CPU suffix); raw samples keep source file, line, and sample index.\n")
		}
	}
	return b.String()
}

func writeLocalMeta(b *strings.Builder, name string, m map[string]any) {
	b.WriteString("## " + name + "\n\n")
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		switch v := m[key].(type) {
		case string:
			if v != "" {
				fmt.Fprintf(b, "- %s: %s\n", key, v)
			}
		case float64, bool:
			fmt.Fprintf(b, "- %s: %v\n", key, v)
		case nil:
		default:
			raw, err := json.Marshal(v)
			if err == nil {
				fmt.Fprintf(b, "- %s: %s\n", key, raw)
			}
		}
	}
	b.WriteString("\n")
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

func floatPtr(v float64) *float64 {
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

func fmtMedian6(values []float64) string {
	if len(values) == 0 {
		return "-"
	}
	return fmt.Sprintf("%.6f", median(values))
}

func fmtMin6(values []float64) string {
	if len(values) == 0 {
		return "-"
	}
	return fmt.Sprintf("%.6f", minOf(values))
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
