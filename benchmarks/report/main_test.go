package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseBenchLine(t *testing.T) {
	tests := []struct {
		name    string
		line    string
		ok      bool
		want    benchSample
		wantErr string
	}{
		{
			name: "valid",
			line: "BenchmarkFoo-2 100 1234 ns/op 512 B/op 3 allocs/op",
			ok:   true,
			want: benchSample{Name: "BenchmarkFoo-2", Iterations: 100, NSOP: 1234, BOP: 512, AllocsOP: 3},
		},
		{
			name: "subbench",
			line: "BenchmarkFoo/bar_baz-2 10 20.5 ns/op 0 B/op 0 allocs/op",
			ok:   true,
			want: benchSample{Name: "BenchmarkFoo/bar_baz-2", Iterations: 10, NSOP: 20.5, BOP: 0, AllocsOP: 0},
		},
		{
			name: "milliseconds",
			line: "BenchmarkSlow-2 4 1.5 ms/op 8 B/op 1 allocs/op",
			ok:   true,
			want: benchSample{Name: "BenchmarkSlow-2", Iterations: 4, NSOP: 1.5e6, BOP: 8, AllocsOP: 1},
		},
		{
			name: "non-candidate",
			line: "PASS",
		},
		{
			name:    "malformed iterations",
			line:    "BenchmarkFoo-2 x 10 ns/op 1 B/op 1 allocs/op",
			wantErr: "iteration",
		},
		{
			name:    "incomplete",
			line:    "BenchmarkFoo-2 10 123 ns/op",
			wantErr: "B/op",
		},
		{
			name:    "truncated metric pair",
			line:    "BenchmarkFoo-2 10 123 ns/op 5",
			wantErr: "truncated",
		},
		{
			name:    "nonfinite metric",
			line:    "BenchmarkBad-2 10 NaN ns/op 1 B/op 1 allocs/op",
			wantErr: "finite",
		},
		{
			name:    "infinite metric",
			line:    "BenchmarkBad-2 10 1 ns/op +Inf B/op 1 allocs/op",
			wantErr: "finite",
		},
		{
			name:    "negative metric",
			line:    "BenchmarkBad-2 10 1 ns/op -1 B/op 1 allocs/op",
			wantErr: "finite and non-negative",
		},
		{
			name:    "duplicate standard metric",
			line:    "BenchmarkBad-2 10 1 ns/op 2 ns/op 1 B/op 1 allocs/op",
			wantErr: "duplicate metric",
		},
		{
			name:    "ambiguous time units",
			line:    "BenchmarkBad-2 10 1 ns/op 1 ms/op 1 B/op 1 allocs/op",
			wantErr: "ambiguous time units",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok, err := parseBenchLine(tt.line)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("parseBenchLine(%q) error = %v, want %q", tt.line, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseBenchLine(%q) error: %v", tt.line, err)
			}
			if ok != tt.ok {
				t.Fatalf("parseBenchLine(%q) ok = %v, want %v", tt.line, ok, tt.ok)
			}
			if ok && got != tt.want {
				t.Fatalf("parseBenchLine(%q) = %+v, want %+v", tt.line, got, tt.want)
			}
		})
	}
}

func TestLoadBenchAndAggregate(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.bench.txt", "goos: linux\n"+
		"BenchmarkAlpha-2 10 30 ns/op 300 B/op 3 allocs/op\n"+
		"BenchmarkAlpha/sub-2 10 10 ns/op 100 B/op 1 allocs/op\n"+
		"BenchmarkAlpha-2 10 20 ns/op 200 B/op 2 allocs/op\n"+
		"BenchmarkAlpha-2 10 40 ns/op 400 B/op 4 allocs/op\n"+
		"PASS\nok  example/pkg 0.1s\n")
	writeFile(t, dir, "b.bench.txt", "BenchmarkAlpha-2 10 50 ns/op 500 B/op 5 allocs/op\n"+
		"BenchmarkAlpha-2 10 60 ns/op 600 B/op 6 allocs/op\n")

	samples, err := loadBench(dir)
	if err != nil {
		t.Fatalf("loadBench: %v", err)
	}
	if len(samples) != 6 {
		t.Fatalf("samples = %d, want 6", len(samples))
	}
	first := samples[0]
	if first.File != "a.bench.txt" || first.Line != 2 || first.Sample != 1 {
		t.Fatalf("first sample = %+v, want a.bench.txt:2 sample 1", first)
	}
	last := samples[5]
	if last.File != "b.bench.txt" || last.Line != 2 || last.Sample != 2 {
		t.Fatalf("last sample = %+v, want b.bench.txt:2 sample 2", last)
	}

	groups := aggregateBench(samples)
	if len(groups) != 3 {
		t.Fatalf("groups = %d, want 3 (source file plus name)", len(groups))
	}
	alpha := groups[0]
	if alpha.File != "a.bench.txt" || alpha.Name != "BenchmarkAlpha-2" || alpha.N != 3 {
		t.Fatalf("alpha group = %+v", alpha)
	}
	if alpha.MedianNSOP != 30 || alpha.MinNSOP != 20 {
		t.Fatalf("alpha ns/op = median %v min %v, want 30/20", alpha.MedianNSOP, alpha.MinNSOP)
	}
	if alpha.MedianBOP != 300 || alpha.MinBOP != 200 {
		t.Fatalf("alpha B/op = median %v min %v, want 300/200", alpha.MedianBOP, alpha.MinBOP)
	}
	if alpha.MedianAllocsOP != 3 || alpha.MinAllocsOP != 2 {
		t.Fatalf("alpha allocs/op = median %v min %v, want 3/2", alpha.MedianAllocsOP, alpha.MinAllocsOP)
	}
	if groups[1].File != "a.bench.txt" || groups[1].Name != "BenchmarkAlpha/sub-2" || groups[1].N != 1 {
		t.Fatalf("subbench group = %+v", groups[1])
	}
	otherFile := groups[2]
	if otherFile.File != "b.bench.txt" || otherFile.Name != "BenchmarkAlpha-2" || otherFile.N != 2 {
		t.Fatalf("other-file group = %+v, want b.bench.txt BenchmarkAlpha-2 n=2", otherFile)
	}
	if otherFile.MedianNSOP != 55 || otherFile.MinNSOP != 50 {
		t.Fatalf("other-file ns/op = median %v min %v, want 55/50", otherFile.MedianNSOP, otherFile.MinNSOP)
	}
}

func TestLoadBenchMalformedReportsFileLine(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "bad.bench.txt", "PASS\nBenchmarkBad-2 10 nope ns/op 1 B/op 1 allocs/op\n")

	_, err := loadBench(dir)
	if err == nil {
		t.Fatal("loadBench accepted a malformed line")
	}
	if !strings.Contains(err.Error(), "bad.bench.txt:2") {
		t.Fatalf("error = %v, want bad.bench.txt:2", err)
	}
}

func TestBuildSummaryBackwardCompatible(t *testing.T) {
	dir := t.TempDir()
	summary := buildSummary(nil, nil, dir)
	if _, ok := summary["groups"]; !ok {
		t.Fatal("summary is missing groups")
	}
	if _, ok := summary["meta"]; !ok {
		t.Fatal("summary is missing meta")
	}
	if _, ok := summary["benchmarks"]; ok {
		t.Fatal("summary added benchmarks without samples")
	}
}

func TestBuildSummaryBenchOnly(t *testing.T) {
	dir := t.TempDir()
	samples := []benchSample{
		{File: "x.bench.txt", Line: 2, Sample: 1, Name: "BenchmarkFoo-2", Iterations: 10, NSOP: 10, BOP: 100, AllocsOP: 1},
		{File: "x.bench.txt", Line: 3, Sample: 2, Name: "BenchmarkFoo-2", Iterations: 10, NSOP: 30, BOP: 300, AllocsOP: 3},
	}
	summary := buildSummary(nil, samples, dir)
	if got := len(summary["groups"].([]summaryGroup)); got != 0 {
		t.Fatalf("groups = %d, want 0", got)
	}
	bench, ok := summary["benchmarks"].(map[string]any)
	if !ok {
		t.Fatal("summary is missing benchmarks")
	}
	if got := len(bench["samples"].([]benchSample)); got != 2 {
		t.Fatalf("samples = %d, want 2", got)
	}
	groups := bench["groups"].([]benchGroup)
	if len(groups) != 1 || groups[0].File != "x.bench.txt" || groups[0].N != 2 || groups[0].MedianNSOP != 20 || groups[0].MinNSOP != 10 {
		t.Fatalf("benchmark groups = %+v", groups)
	}
}

func TestLocalMetaProvenance(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "local-meta.json", `{"go_head":"abc123","module_hashes":{"go.mod":"def456"}}`)
	writeFile(t, dir, "node-local-meta.json", `{"node_head":"node123","module_hashes":{"toolkit/media/exif.js":"node456"}}`)

	summary := buildSummary(nil, nil, dir)
	meta, ok := summary["meta"].(map[string]any)
	if !ok {
		t.Fatal("summary meta has the wrong type")
	}
	for _, name := range []string{"local-meta.json", "node-local-meta.json"} {
		if _, ok := meta[name]; !ok {
			t.Fatalf("summary is missing %s", name)
		}
	}

	md := renderMarkdown(nil, nil, nil, dir)
	for _, want := range []string{
		"## local-meta.json", "go_head: abc123",
		"## node-local-meta.json", "node_head: node123", "module_hashes",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown is missing %q:\n%s", want, md)
		}
	}
}

func TestBuildSummaryGenericNSOPWithBench(t *testing.T) {
	dir := t.TempDir()
	list := []*agg{{
		Scenario: "commands", Fixture: "tiny", Pipeline: "node-local", N: 1,
		Times: []float64{0.000031}, NSOP: []float64{31}, Bytes: []float64{42},
	}}
	bench := []benchSample{
		{File: "x.bench.txt", Line: 2, Sample: 1, Name: "BenchmarkFoo-2", Iterations: 10, NSOP: 10, BOP: 100, AllocsOP: 1},
	}

	summary := buildSummary(list, bench, dir)
	groups := summary["groups"].([]summaryGroup)
	if len(groups) != 1 {
		t.Fatalf("groups = %d, want 1", len(groups))
	}
	g := groups[0]
	if g.MedianMS != 0.000031 || g.MinMS != 0.000031 {
		t.Fatalf("generic ms = median %v min %v, want 0.000031", g.MedianMS, g.MinMS)
	}
	if g.MedianNSOP == nil || *g.MedianNSOP != 31 || g.MinNSOP == nil || *g.MinNSOP != 31 {
		t.Fatalf("generic ns/op = median %v min %v, want 31", g.MedianNSOP, g.MinNSOP)
	}
	if _, ok := summary["benchmarks"]; !ok {
		t.Fatal("summary is missing standard benchmark samples")
	}

	md := renderMarkdown(list, nil, bench, dir)
	for _, want := range []string{"# Local benchmark", "## Other local scenarios", "0.000031", "31.000000", "## Go testing.B", "BenchmarkFoo-2"} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown is missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "# Local media benchmark") || strings.Contains(md, "## Static stickers") {
		t.Fatalf("generic markdown rendered media sections:\n%s", md)
	}
}

func TestGenericRowNSOPDerivation(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go-commands.jsonl",
		`{"scenario":"commands","fixture":"explicit","pipeline":"node-local","time_ms":0.000031,"ns_op":31,"ok":true}`+"\n"+
			`{"scenario":"commands","fixture":"derived","pipeline":"node-local","time_ms":0.000031,"ok":true}`+"\n")

	rows, err := load(dir)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	list := make([]*agg, 0, len(rows))
	for _, r := range rows {
		g := &agg{Scenario: r.Scenario, Fixture: r.Fixture, Pipeline: r.Pipeline}
		g.add(r)
		list = append(list, g)
	}

	summary := buildSummary(list, nil, dir)
	groups := summary["groups"].([]summaryGroup)
	if len(groups) != 2 {
		t.Fatalf("groups = %d, want 2", len(groups))
	}
	for _, g := range groups {
		if g.MedianNSOP == nil || *g.MedianNSOP != 31 || g.MinNSOP == nil || *g.MinNSOP != 31 {
			t.Fatalf("%s ns/op = median %v min %v, want 31", g.Fixture, g.MedianNSOP, g.MinNSOP)
		}
		if g.MedianMS != 0.000031 {
			t.Fatalf("%s median ms = %v, want 0.000031", g.Fixture, g.MedianMS)
		}
	}
}

func TestRenderMarkdownBenchOnly(t *testing.T) {
	dir := t.TempDir()
	samples := []benchSample{
		{File: "x.bench.txt", Line: 2, Sample: 1, Name: "BenchmarkFoo-2", Iterations: 10, NSOP: 10, BOP: 100, AllocsOP: 1},
	}
	md := renderMarkdown(nil, nil, samples, dir)
	for _, want := range []string{"# Local benchmark", "BenchmarkFoo-2", "x.bench.txt", "not provider", "Go testing.B"} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown is missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "# Local media benchmark") || strings.Contains(md, "## Static stickers") {
		t.Fatalf("benchmark-only markdown rendered media sections:\n%s", md)
	}
}

func TestRenderMarkdownOtherScenario(t *testing.T) {
	dir := t.TempDir()
	list := []*agg{{
		Scenario: "commands", Fixture: "tiny", Pipeline: "node-local", N: 1,
		Times: []float64{0.000031}, NSOP: []float64{31}, Bytes: []float64{42},
	}}
	md := renderMarkdown(list, nil, nil, dir)
	if !strings.Contains(md, "# Local benchmark") {
		t.Fatalf("local benchmark header missing:\n%s", md)
	}
	for _, want := range []string{"## Other local scenarios", "commands", "node-local", "0.000031", "31.000000", "not provider"} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown is missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "# Local media benchmark") || strings.Contains(md, "## Static stickers") {
		t.Fatalf("other-local markdown rendered media sections:\n%s", md)
	}
}

func writeFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
