// local_bench_test.go — local-only download benchmarks. The URL planner, arg
// builders, metadata/MediaFire parsers, and the subprocess seam run without
// network, WA, cookies, or a live config. The shortlink benchmark injects a
// fake HTTP transport and a synthetic DNS lookup; the runner benchmark injects
// an ExecRunner fake. No provider call or host binary is counted as native.
package download

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// localBenchExec is the fake ExecRunner boundary for the local runner pipeline.
type localBenchExec struct {
	stdout string
	stderr string
	err    error
}

func (f *localBenchExec) Run(context.Context, ExecOptions) (string, string, error) {
	return f.stdout, f.stderr, f.err
}

// localBenchTransport is the fake HTTP transport boundary for shortlink tests.
type localBenchTransport func(*http.Request) (*http.Response, error)

func (f localBenchTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// localBenchPublicLookup returns one public address; no DNS is consulted.
func localBenchPublicLookup(context.Context, string) ([]net.IP, error) {
	return []net.IP{net.ParseIP("93.184.216.34")}, nil
}

func BenchmarkLocalDownloadPlanForURL(b *testing.B) {
	cases := []struct {
		raw      string
		platform Platform
		status   ResolverStatus
		mode     MediaMode
		primary  Resolver
		fallback Resolver
		prefer   bool
	}{
		{"https://youtube.com/watch?v=x", PlatformYouTube, StatusSupported, ModeVideo, ResolverYTDLP, ResolverNone, false},
		{"https://www.tiktok.com/@a/photo/1", PlatformTikTok, StatusSupported, ModeGallery, ResolverGalleryDL, ResolverYTDLP, true},
		{"https://www.tiktok.com/@a/video/1", PlatformTikTok, StatusSupported, ModeMixed, ResolverYTDLP, ResolverGalleryDL, false},
		{"https://www.facebook.com/share/p/1/", PlatformFacebook, StatusSupported, ModeGallery, ResolverGalleryDL, ResolverYTDLP, true},
		{"https://www.instagram.com/reel/x/", PlatformInstagram, StatusSupported, ModeMixed, ResolverYTDLP, ResolverGalleryDL, false},
		{"https://x.com/a/status/1/photo/1", PlatformX, StatusSupported, ModeGallery, ResolverGalleryDL, ResolverYTDLP, true},
		{"https://vimeo.com/1", PlatformVimeo, StatusSupported, ModeVideo, ResolverYTDLP, ResolverNone, false},
		{"https://open.spotify.com/track/x", PlatformSpotify, StatusCustomOnly, ModeAudio, ResolverNone, ResolverNone, false},
		{"https://mediafire.com/x", PlatformMediaFire, StatusCustomOnly, ModeUnknown, ResolverNone, ResolverNone, false},
		{"https://example.com/x", PlatformUnknown, StatusUnknown, ModeUnknown, ResolverNone, ResolverNone, false},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, tc := range cases {
			got := PlanForURL(tc.raw)
			if got.Platform != tc.platform || got.Status != tc.status || got.Mode != tc.mode ||
				got.Primary != tc.primary || got.Fallback != tc.fallback || got.PreferGallery != tc.prefer {
				b.Fatalf("PlanForURL(%q) = %+v", tc.raw, got)
			}
		}
	}
}

func BenchmarkLocalDownloadBuildYTDLPArgs(b *testing.B) {
	input, dir := "https://www.youtube.com/watch?v=abc", b.TempDir()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		args := BuildYTDLPArgs(input, dir, YTDLPOptions{MaxHeight: 720})
		if len(args) == 0 || args[len(args)-1] != input {
			b.Fatalf("input must be last arg: %v", args)
		}
		joined := strings.Join(args, " ")
		for _, want := range []string{"--ignore-config", "--max-filesize", "--paths", "height<=720", "--extractor-args"} {
			if !strings.Contains(joined, want) {
				b.Fatalf("missing %q in %v", want, args)
			}
		}
	}
}

func BenchmarkLocalDownloadBuildYTDLPArgsAudio(b *testing.B) {
	input, dir := "https://vimeo.com/123", b.TempDir()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		args := BuildYTDLPArgs(input, dir, YTDLPOptions{Kind: "audio"})
		joined := strings.Join(args, " ")
		for _, want := range []string{"bestaudio/best", "-x", "--audio-format", "m4a", "--audio-quality", "5"} {
			if !strings.Contains(joined, want) {
				b.Fatalf("missing %q in %v", want, args)
			}
		}
	}
}

func BenchmarkLocalDownloadBuildGalleryDLArgs(b *testing.B) {
	input, dir := "https://example.com/g", b.TempDir()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		args := BuildGalleryDLArgs(input, dir, GalleryDLOptions{MaxItems: 5})
		if len(args) == 0 || args[len(args)-1] != input {
			b.Fatalf("input must be last arg: %v", args)
		}
		joined := strings.Join(args, " ")
		for _, want := range []string{"--ignore-config", "--filesize-max", "--range", "1-5", "--write-metadata"} {
			if !strings.Contains(joined, want) {
				b.Fatalf("missing %q in %v", want, args)
			}
		}
	}
}

func BenchmarkLocalDownloadParseMetadata(b *testing.B) {
	payload := `{"title":"Local bench","uploader":"tester","duration":12.5,"view_count":42,"like_count":7,"upload_date":"20261203","format":"mp4","filesize":2048}`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		meta, err := ParseMetadata(payload)
		if err != nil {
			b.Fatalf("ParseMetadata: %v", err)
		}
		if meta.Title != "Local bench" || meta.Uploader != "tester" || meta.Duration != 12.5 ||
			meta.ViewCount != 42 || meta.LikeCount != 7 || meta.Format != "mp4" || meta.FileSize != 2048 {
			b.Fatalf("metadata = %+v", meta)
		}
	}
}

func BenchmarkLocalDownloadReadMediaMetadata(b *testing.B) {
	dir := b.TempDir()
	media := filepath.Join(dir, "media.mp4")
	sidecar := filepath.Join(dir, "media.info.json")
	if err := os.WriteFile(media, []byte("x"), 0o600); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(sidecar, []byte(`{"title":"Sidecar","duration":3}`), 0o600); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		meta, err := ReadMediaMetadata(media)
		if err != nil || meta.Title != "Sidecar" || meta.Duration != 3 {
			b.Fatalf("ReadMediaMetadata = %+v, %v", meta, err)
		}
	}
}

func BenchmarkLocalDownloadParseMediaFireHTML(b *testing.B) {
	link := "https://download2392.mediafire.com/abc/file.zip"
	page := []byte(`<div class="promoDownloadName"><div class="dl-btn-label" title="paket.zip"></div></div>` +
		`<a id="downloadButton" data-scrambled-url="` + base64.StdEncoding.EncodeToString([]byte(link)) + `">Download (12.3 MB)</a>`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		file, err := ParseMediaFireHTML(page)
		if err != nil || file.Link != link || file.Title != "paket.zip" || file.SizeBytes != 12897485 || file.Mime != "zip" {
			b.Fatalf("ParseMediaFireHTML = %+v, %v", file, err)
		}
	}
}

func BenchmarkLocalDownloadParseMediaFireSize(b *testing.B) {
	cases := []struct {
		in   string
		want int64
		ok   bool
	}{
		{"700 B", 700, true},
		{"1.5 MB", 1572864, true},
		{"2,345 KB", 2401280, true},
		{"1,5 MB", 1572864, true},
		{"Unknown size", 0, false},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, tc := range cases {
			got, ok := ParseMediaFireSize(tc.in)
			if got != tc.want || ok != tc.ok {
				b.Fatalf("ParseMediaFireSize(%q) = %d,%v", tc.in, got, ok)
			}
		}
	}
}

func BenchmarkLocalDownloadValidateURLGuards(b *testing.B) {
	ctx := context.Background()
	public := "https://example.com/x"
	private := "http://127.0.0.1/x"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := ValidatePublicURL(public); err != nil {
			b.Fatalf("public URL rejected: %v", err)
		}
		if err := ValidatePublicURL(private); !errors.Is(err, ErrURLRejected) {
			b.Fatalf("private URL accepted: %v", err)
		}
		if _, err := validateHopURL(ctx, public, localBenchPublicLookup); err != nil {
			b.Fatalf("synthetic hop lookup rejected public URL: %v", err)
		}
		if _, err := validateHopURL(ctx, "https://private.example/x", func(context.Context, string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("10.0.0.8")}, nil
		}); !errors.Is(err, ErrURLRejected) {
			b.Fatalf("private DNS answer accepted: %v", err)
		}
	}
}

func BenchmarkLocalDownloadResolveTargetFakeTransport(b *testing.B) {
	target := "https://www.tiktok.com/@fixture/photo/1"
	client := &http.Client{Transport: localBenchTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodHead {
			b.Fatalf("method = %s, want HEAD", r.Method)
		}
		if strings.Contains(r.URL.Host, "vt.tiktok.com") {
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{target}},
				Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, err := resolveTargetWithLookup(context.Background(), client, localBenchPublicLookup, "https://vt.tiktok.com/fixture")
		if err != nil || got.URL != target || !got.Gallery {
			b.Fatalf("resolve = %+v, %v", got, err)
		}
	}
}

func BenchmarkLocalDownloadFakeExecRunnerPipeline(b *testing.B) {
	dir := b.TempDir()
	out := filepath.Join(dir, "out.mp4")
	if err := os.WriteFile(out, []byte("synthetic media"), 0o600); err != nil {
		b.Fatal(err)
	}
	fake := &localBenchExec{stdout: ytdlpFilePrefix + out + "\n"}
	runner := YTDLPRunner{}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, err := runner.Run(context.Background(), fake, "https://example.com/watch?v=1", dir, YTDLPOptions{})
		if err != nil || got != out {
			b.Fatalf("YTDLPRunner.Run = %q, %v", got, err)
		}
	}
}

func BenchmarkLocalDownloadGalleryRunnerFakeExec(b *testing.B) {
	dir := b.TempDir()
	out := filepath.Join(dir, "out.jpg")
	if err := os.WriteFile(out, []byte("synthetic image"), 0o600); err != nil {
		b.Fatal(err)
	}
	fake := &localBenchExec{}
	runner := GalleryDLRunner{}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		paths, err := runner.RunAll(context.Background(), fake, "https://example.com/g", dir, GalleryDLOptions{MaxItems: 5})
		if err != nil || len(paths) != 1 || filepath.Base(paths[0]) != "out.jpg" {
			b.Fatalf("GalleryDLRunner.RunAll = %v, %v", paths, err)
		}
	}
}
