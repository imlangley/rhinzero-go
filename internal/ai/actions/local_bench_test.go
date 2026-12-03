package actions

// Local-only benchmarks for the finite AI action catalog. These exercise the
// REAL Build validators and eligibility closures; no dispatcher, provider,
// network, store or model is involved. Every offered source (66 of the 76
// declarations) has one valid request fixture.

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// localBenchActionFixtures is the valid request for every OFFERED source.
// Fixtures mirror the focused catalog tests; they contain no real PN/LID,
// credentials or private data.
func localBenchActionFixtures() map[string]string {
	return map[string]string{
		// URL tools (10).
		"yt": `{"url":"https://youtu.be/bench","msg":"ok"}`,
		"tt": `{"url":"https://www.tiktok.com/@bench/video/1"}`,
		"ig": `{"url":"https://instagram.com/p/bench"}`,
		"fb": `{"url":"https://facebook.com/watch/bench"}`,
		"x":  `{"url":"https://x.com/bench/status/1"}`,
		"vm": `{"url":"https://vimeo.com/1"}`,
		"dm": `{"url":"https://dai.ly/bench"}`,
		"tw": `{"url":"https://twitch.tv/bench"}`,
		"rd": `{"url":"https://reddit.com/r/bench/1"}`,
		"sc": `{"url":"https://soundcloud.com/bench/track","type":"audio"}`,

		// Runtime tools (13 offered of 22; 9 are inventory-only).
		"text2img":        `{"args":"orange cat","msg":"bikin","gen":{"size":"1024x1024","seed":42}}`,
		"removebg":        `{}`,
		"tourl":           `{}`,
		"transcribe":      `{}`,
		"whatmusic":       `{}`,
		"ssweb":           `{"args":"https://example.com/bench"}`,
		"objectdetection": `{}`,
		"docinfo":         `{}`,
		"pdftext":         `{"args":"1-2"}`,
		"img2prompt":      `{}`,
		"remini":          `{}`,
		"animesearch":     `{}`,
		"textdoc":         `{"args":"isi dokumen sintetis"}`,

		// Special providers (3).
		"imageedit":    `{"prompt":"make it anime","confidence":0.9,"gen":{"size":"1K"}}`,
		"videoenhance": `{"msg":"enhance"}`,
		"docask":       `{"question":"ringkas","pages":"1-2"}`,

		// Image search / media tools (offered static family).
		"pinterest":      `{"query":"raiden shogun"}`,
		"pinterestvideo": `{"query":"bench cat"}`,
		"pinterestdl":    `{"url":"https://pin.it/bench"}`,
		"googleimage":    `{"query":"mount fuji"}`,
		"safebooru":      `{"query":"miku"}`,
		"danbooru":       `{"query":"miku"}`,
		"waifu":          `{"query":"maid"}`,
		"neko":           `{}`,
		"openimg":        `{"query":"fuji"}`,
		"pixiv_safe":     `{"query":"hatsune miku"}`,
		"pixiv_nsfw":     `{"query":"hatsune miku"}`,
		"sticker":        `{}`,
		"soundsticker":   `{}`,
		"smeme":          `{"text":"atas|bawah"}`,
		"convert_media":  `{"to":"gif"}`,
		"ytdlp":          `{"url":"https://youtu.be/bench"}`,
		"lyrics":         `{"query":"lagu bench"}`,

		// Personal / group / interactive.
		"menu":                   `{}`,
		"opengroup":              `{}`,
		"closegroup":             `{}`,
		"kick":                   `{"target":"628111111111"}`,
		"promote":                `{"target":"628111111111"}`,
		"demote":                 `{"target":"628111111111"}`,
		"grouplink":              `{}`,
		"setdesc":                `{"value":"deskripsi sintetis"}`,
		"setname":                `{"value":"nama sintetis"}`,
		"hidetag":                `{"msg":"hai"}`,
		"add":                    `{"target":"628111111111"}`,
		"toggle":                 `{"feature":"welcome","enabled":false}`,
		"resetlink":              `{}`,
		"voice":                  `{"msg":"halo semuanya"}`,
		"voice_limit":            `{"msg":"kuota suara habis"}`,
		"remind":                 `{"action":"add","duration":"10 menit","text":"minum obat"}`,
		"checklist":              `{"action":"add","title":"Belanja","items":["beras","telur"]}`,
		"long_answer_delivery":   `{"msg":"jawaban panjang","delivery":{"offer":true}}`,
		"image_source_chooser":   `{"msg":"sumber?","query":"sakura"}`,
		"download_choice":        `{"msg":"mau yang mana?","buttons":[{"displayText":"MP4","id":"download_mp4"}]}`,
		"download_platform_list": `{"msg":"pilih","buttonText":"Platform","sections":[{"title":"Video","rows":[{"title":"YouTube","id":"platform_youtube"}]}]}`,
		"send_button":            `{"msg":"pilih","buttons":[{"displayText":"A","id":"a"}]}`,
		"send_list":              `{"msg":"pilih","buttonText":"List","sections":[{"title":"A","rows":[{"title":"A","id":"a"}]}]}`,
	}
}

func localBenchOfferedDescriptors() []Descriptor {
	all := All()
	out := make([]Descriptor, 0, len(all))
	for _, d := range all {
		if d.Native || d.NotOffered {
			continue
		}
		out = append(out, d)
	}
	return out
}

// TestLocalActionBenchFixtureCoverage is the mapping-correctness safety net for
// the benchmark fixtures: every offered source must build exactly once.
func TestLocalActionBenchFixtureCoverage(t *testing.T) {
	fixtures := localBenchActionFixtures()
	offered := localBenchOfferedDescriptors()
	if len(offered) != 66 {
		t.Fatalf("offered descriptors = %d, want 66", len(offered))
	}
	if len(fixtures) != len(offered) {
		t.Fatalf("fixture count = %d, offered = %d", len(fixtures), len(offered))
	}
	for _, d := range offered {
		raw, ok := fixtures[d.Source]
		if !ok {
			t.Errorf("missing benchmark fixture for offered source %q", d.Source)
			continue
		}
		if _, err := d.Build(json.RawMessage(raw)); err != nil {
			t.Errorf("fixture for %q does not build: %v", d.Source, err)
		}
	}
}

func BenchmarkLocalActionCatalogAll(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(All()) != 76 {
			b.Fatalf("manifest size changed: %d", len(All()))
		}
	}
}

func BenchmarkLocalActionLookup(b *testing.B) {
	sources := []string{"text2img", "pinterest", "remind", "toggle", "menu", "imageedit", "docask"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, source := range sources {
			if _, ok := Lookup(source); !ok {
				b.Fatalf("Lookup(%q) missed", source)
			}
		}
	}
}

// BenchmarkLocalActionBuild runs the real descriptor validator for every
// offered source with a valid request. The subbenchmark name is the source, so
// the stable benchtime reference is BenchmarkLocalActionBuild/<source>.
func BenchmarkLocalActionBuild(b *testing.B) {
	fixtures := localBenchActionFixtures()
	for _, d := range localBenchOfferedDescriptors() {
		raw := json.RawMessage(fixtures[d.Source])
		b.Run(d.Source, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := d.Build(raw); err != nil {
					b.Fatalf("Build(%s): %v", d.Source, err)
				}
			}
		})
	}
}

// BenchmarkLocalActionBuildRejects exercises the trust-boundary rejection path
// (unknown field, null, oversized, bad enum) once per offered family.
func BenchmarkLocalActionBuildRejects(b *testing.B) {
	cases := []struct {
		source string
		raw    string
	}{
		{"text2img", `{"args":null}`},
		{"pinterest", `{"query":"x","jid":"628111111111@s.whatsapp.net"}`},
		{"pixiv_nsfw", `{"query":"miku --confirm"}`},
		{"send_button", `{"msg":"x","buttons":[]}`},
		{"ytdlp", `{"url":"file:///bench"}`},
		{"text2img", fmt.Sprintf(`{"args":%q}`, make([]byte, MaxPayloadBytes+1))},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, tc := range cases {
			if _, err := Build(tc.source, json.RawMessage(tc.raw)); err == nil {
				b.Fatalf("%s accepted invalid request", tc.source)
			}
		}
	}
}

// BenchmarkLocalActionEligibility runs the real per-turn gates against a small
// trusted matrix (DM, owner, group admin, media, URL, voice quota).
func BenchmarkLocalActionEligibility(b *testing.B) {
	contexts := []ai.ToolContext{
		{ChatJID: "bench@s.whatsapp.net", SenderJID: "bench@s.whatsapp.net"},
		{ChatJID: "bench@s.whatsapp.net", SenderJID: "bench@s.whatsapp.net", IsOwner: true, MemoryConsent: true},
		{ChatJID: "bench@g.us", SenderJID: "bench@s.whatsapp.net", IsGroup: true, IsAdmin: true, IsBotAdmin: true, HasURL: true, HasMedia: true, MediaKind: "image"},
		{ChatJID: "bench@g.us", SenderJID: "bench@s.whatsapp.net", IsGroup: true, VoiceLimitHit: true},
	}
	offered := localBenchOfferedDescriptors()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, d := range offered {
			for _, tc := range contexts {
				_ = d.Eligible(tc)
			}
		}
	}
}
