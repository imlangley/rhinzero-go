package actions

import (
	"encoding/json"
	"testing"
)

// RhinAPI action BuildArgs expectations for the 53 approved actions, using the
// shared valid synthetic fixtures in localBenchActionFixtures().
type rhinAPIBenchActionExpectation struct {
	rawArgs string
	url     string
}

var rhinAPIBenchActionExpectations = map[string]rhinAPIBenchActionExpectation{
	"rhinapi_stalk":                  {"threads rhin", ""},
	"rhinapi_cari":                   {"spotify frieren", ""},
	"rhinapi_carivideo":              {"youtube music", ""},
	"rhinapi_kbbi":                   {"kata", ""},
	"rhinapi_carigambar":             {"bing mountain --geser 1", ""},
	"rhinapi_batalkuis":              {"", ""},
	"rhinapi_threads":                {"https://threads.net/@a/post/b", "https://threads.net/@a/post/b"},
	"rhinapi_catalog_anime":          {"search --q frieren", ""},
	"rhinapi_catalog_komik":          {"search --q comic", ""},
	"rhinapi_catalog_film":           {"search --q film", ""},
	"rhinapi_catalog_drama":          {"search --q drama", ""},
	"rhinapi_mlbbapi":                {"build hero", ""},
	"rhinapi_gameapi":                {"pokemon pika", ""},
	"rhinapi_kuis":                   {"family100", ""},
	"rhinapi_jawab":                  {"answer", ""},
	"rhinapi_info_cuaca":             {"--q Jakarta", ""},
	"rhinapi_info_gempa":             {"", ""},
	"rhinapi_info_libur":             {"--date 2026", ""},
	"rhinapi_info_krl":               {"--from A --to B", ""},
	"rhinapi_info_tv":                {"--channel tv", ""},
	"rhinapi_info_berita":            {"--source kompas --q nasional", ""},
	"rhinapi_info_shalat":            {"--city Jakarta", ""},
	"rhinapi_info_quran":             {"--mode surah --number 1", ""},
	"rhinapi_info_hadis":             {"--mode books", ""},
	"rhinapi_info_kitab":             {"--q John 3:16", ""},
	"rhinapi_info_islami":            {"--type doa", ""},
	"rhinapi_info_lokasi":            {"--mode city --q Jakarta", ""},
	"rhinapi_info_bola":              {"--mode live", ""},
	"rhinapi_info_kripto":            {"--q BTC", ""},
	"rhinapi_info_primbon":           {"--type zodiak", ""},
	"rhinapi_info_radio":             {"--tag rock", ""},
	"rhinapi_info_random":            {"--source cat", ""},
	"rhinapi_info_whois":             {"--domain example.com", ""},
	"rhinapi_info_aksara":            {"--direction latin-jawa --text halo", ""},
	"rhinapi_info_qr":                {"--text https://example.com", ""},
	"rhinapi_media_ocr":              {"", ""},
	"rhinapi_media_describe":         {"", ""},
	"rhinapi_media_translate":        {"en halo", ""},
	"rhinapi_media_detect_text":      {"test", ""},
	"rhinapi_media_colorize":         {"", ""},
	"rhinapi_media_unblur":           {"", ""},
	"rhinapi_media_clay":             {"", ""},
	"rhinapi_media_zombie":           {"", ""},
	"rhinapi_media_baby":             {"girl", ""},
	"rhinapi_media_editfilter":       {"soft glow", ""},
	"rhinapi_media_compress_video":   {"", ""},
	"rhinapi_media_subtitle_youtube": {"https://youtube.com/watch?v=abc", "https://youtube.com/watch?v=abc"},
	"rhinapi_media_canvas":           {"quote hi", ""},
	"rhinapi_media_igqc":             {"hi", ""},
	"rhinapi_media_ttqc":             {"hi", ""},
	"rhinapi_media_textpro":          {"neon hi", ""},
	"rhinapi_media_photooxy":         {"neon hi", ""},
	"rhinapi_media_ephoto360":        {"neon hi", ""},
}

// BenchmarkRhinAPIPerfActionBuild runs the real Descriptor.Build validator and
// argument mapper for every approved RhinAPI action with a valid fixture. These
// raw rhinapiActions() descriptors do not carry the buildCatalog wrapper Name or
// Parameters; wrapper identity is benchmarked separately below. It measures
// parse/BuildArgs only (no dispatch, provider, store or network).
func BenchmarkRhinAPIPerfActionBuild(b *testing.B) {
	actions := rhinapiActions()
	fixtures := localBenchActionFixtures()
	if len(actions) != 53 {
		b.Fatalf("RhinAPI action count=%d, want 53", len(actions))
	}
	if len(rhinAPIBenchActionExpectations) != 53 {
		b.Fatalf("expectation count=%d, want 53", len(rhinAPIBenchActionExpectations))
	}
	for _, d := range actions {
		d := d
		want, ok := rhinAPIBenchActionExpectations[d.Source]
		if !ok {
			b.Fatalf("missing BuildArgs expectation for %s", d.Source)
		}
		wantCmd, ok := rhinapiExpectedCommands[d.Source]
		if !ok {
			b.Fatalf("missing command inventory entry for %s", d.Source)
		}
		raw, ok := fixtures[d.Source]
		if !ok {
			b.Fatalf("missing shared fixture for %s", d.Source)
		}
		rawMsg := json.RawMessage(raw)
		req, err := d.Build(rawMsg)
		if err != nil {
			b.Fatalf("Build(%s) preflight: %v", d.Source, err)
		}
		if req.Source != d.Source || req.Command != wantCmd ||
			req.RawArgs != want.rawArgs || req.URL != want.url {
			b.Fatalf("Build(%s) preflight mismatch: req=%+v", d.Source, req)
		}

		b.Run(d.Source, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				req, err := d.Build(rawMsg)
				if err != nil {
					b.Fatalf("Build(%s): %v", d.Source, err)
				}
				if req.Source != d.Source || req.Command != wantCmd ||
					req.RawArgs != want.rawArgs || req.URL != want.url {
					b.Fatalf("Build(%s) mismatch: %+v", d.Source, req)
				}
			}
		})
	}
}

// BenchmarkRhinAPIPerfManifestWrappers individually exercises all 117 offered
// manifest wrappers (64 legacy + 53 RhinAPI) through their real Build and
// ToolSpec name wrapper. Native memory_save and 8 inventory-only declarations
// are intentionally excluded by the offered list.
func BenchmarkRhinAPIPerfManifestWrappers(b *testing.B) {
	offered := localBenchOfferedDescriptors()
	fixtures := localBenchActionFixtures()
	if len(offered) != 117 || len(fixtures) != 117 {
		b.Fatalf("offered=%d fixtures=%d, want 117/117", len(offered), len(fixtures))
	}
	for _, d := range offered {
		d := d
		raw, ok := fixtures[d.Source]
		if !ok {
			b.Fatalf("missing shared fixture for %s", d.Source)
		}
		rawMsg := json.RawMessage(raw)
		wantName := "action_" + d.Source
		if d.Name != wantName || !json.Valid(d.Parameters) {
			b.Fatalf("manifest wrapper %s: name=%q parameters valid=%t", d.Source, d.Name, json.Valid(d.Parameters))
		}
		if wantCmd, ok := rhinapiExpectedCommands[d.Source]; ok && d.Command != wantCmd {
			b.Fatalf("RhinAPI wrapper %s command=%q, want %q", d.Source, d.Command, wantCmd)
		}
		req, err := d.Build(rawMsg)
		if err != nil {
			b.Fatalf("Build(%s) preflight: %v", d.Source, err)
		}
		if req.Source != d.Source || d.ToolSpec().Name != wantName {
			b.Fatalf("wrapper %s preflight mismatch: req.source=%q spec.name=%q", d.Source, req.Source, d.ToolSpec().Name)
		}

		b.Run(d.Source, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				req, err := d.Build(rawMsg)
				if err != nil {
					b.Fatalf("Build(%s): %v", d.Source, err)
				}
				spec := d.ToolSpec()
				if req.Source != d.Source || spec.Name != wantName {
					b.Fatalf("wrapper %s mismatch: req.source=%q spec.name=%q", d.Source, req.Source, spec.Name)
				}
			}
		})
	}
}
