package actions

// Local-only benchmarks for the finite AI action catalog. These exercise the
// REAL Build validators and eligibility closures; no dispatcher, provider,
// network, store or model is involved. Every offered source has one valid request fixture.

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
		// URL tools (7).
		"yt": `{"url":"https://youtu.be/bench","msg":"ok"}`,
		"tt": `{"url":"https://www.tiktok.com/@bench/video/1"}`,
		"ig": `{"url":"https://instagram.com/p/bench"}`,
		"fb": `{"url":"https://facebook.com/watch/bench"}`,
		"x":  `{"url":"https://x.com/bench/status/1"}`,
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
		"pinterest":                      `{"query":"raiden shogun"}`,
		"pinsticker":                     `{"args":"bench cat"}`,
		"pinterestvideo":                 `{"query":"bench cat"}`,
		"pinterestdl":                    `{"url":"https://pin.it/bench"}`,
		"googleimage":                    `{"query":"mount fuji"}`,
		"safebooru":                      `{"query":"miku"}`,
		"danbooru":                       `{"query":"miku"}`,
		"waifu":                          `{"query":"maid"}`,
		"neko":                           `{}`,
		"openimg":                        `{"query":"fuji"}`,
		"pixiv_safe":                     `{"query":"hatsune miku"}`,
		"pixiv_nsfw":                     `{"query":"hatsune miku"}`,
		"sticker":                        `{}`,
		"soundsticker":                   `{}`,
		"smeme":                          `{"text":"atas|bawah"}`,
		"convert_media":                  `{"to":"gif"}`,
		"ytdlp":                          `{"url":"https://youtu.be/bench"}`,
		"lyrics":                         `{"query":"lagu bench"}`,
		"rhinapi_stalk":                  `{"msg":"m","platform":"threads","username":"rhin"}`,
		"rhinapi_cari":                   `{"msg":"m","source":"spotify","query":"frieren"}`,
		"rhinapi_carivideo":              `{"msg":"m","source":"youtube","query":"music"}`,
		"rhinapi_kbbi":                   `{"msg":"m","query":"kata"}`,
		"rhinapi_carigambar":             `{"msg":"m","source":"bing","query":"mountain","count":"1"}`,
		"rhinapi_catalog_anime":          `{"msg":"m","op":"search","q":"frieren"}`,
		"rhinapi_catalog_komik":          `{"msg":"m","op":"search","q":"comic"}`,
		"rhinapi_catalog_film":           `{"msg":"m","op":"search","q":"film"}`,
		"rhinapi_catalog_drama":          `{"msg":"m","op":"search","q":"drama"}`,
		"rhinapi_mlbbapi":                `{"msg":"m","mode":"build","query":"hero"}`,
		"rhinapi_gameapi":                `{"msg":"m","source":"pokemon","query":"pika"}`,
		"rhinapi_kuis":                   `{"msg":"m","type":"family100"}`,
		"rhinapi_jawab":                  `{"msg":"m","text":"answer"}`,
		"rhinapi_batalkuis":              `{"msg":"m"}`,
		"rhinapi_info_cuaca":             `{"msg":"m","q":"Jakarta"}`,
		"rhinapi_info_gempa":             `{"msg":"m"}`,
		"rhinapi_info_libur":             `{"msg":"m","date":"2026"}`,
		"rhinapi_info_krl":               `{"msg":"m","from":"A","to":"B"}`,
		"rhinapi_info_tv":                `{"msg":"m","channel":"tv"}`,
		"rhinapi_info_berita":            `{"msg":"m","source":"kompas","q":"nasional"}`,
		"rhinapi_info_shalat":            `{"msg":"m","city":"Jakarta"}`,
		"rhinapi_info_quran":             `{"msg":"m","mode":"surah","number":"1"}`,
		"rhinapi_info_hadis":             `{"msg":"m","mode":"books"}`,
		"rhinapi_info_kitab":             `{"msg":"m","q":"John 3:16"}`,
		"rhinapi_info_islami":            `{"msg":"m","type":"doa"}`,
		"rhinapi_info_lokasi":            `{"msg":"m","mode":"city","q":"Jakarta"}`,
		"rhinapi_info_bola":              `{"msg":"m","mode":"live"}`,
		"rhinapi_info_kripto":            `{"msg":"m","q":"BTC"}`,
		"rhinapi_info_primbon":           `{"msg":"m","type":"zodiak"}`,
		"rhinapi_info_radio":             `{"msg":"m","tag":"rock"}`,
		"rhinapi_info_random":            `{"msg":"m","source":"cat"}`,
		"rhinapi_info_whois":             `{"msg":"m","domain":"example.com"}`,
		"rhinapi_info_aksara":            `{"msg":"m","direction":"latin-jawa","text":"halo"}`,
		"rhinapi_info_qr":                `{"msg":"m","text":"https://example.com"}`,
		"rhinapi_media_ocr":              `{"msg":"m"}`,
		"rhinapi_media_describe":         `{"msg":"m"}`,
		"rhinapi_media_translate":        `{"msg":"m","language":"en","text":"halo"}`,
		"rhinapi_media_detect_text":      `{"msg":"m","text":"test"}`,
		"rhinapi_media_colorize":         `{"msg":"m"}`,
		"rhinapi_media_unblur":           `{"msg":"m"}`,
		"rhinapi_media_clay":             `{"msg":"m"}`,
		"rhinapi_media_zombie":           `{"msg":"m"}`,
		"rhinapi_media_baby":             `{"msg":"m","gender":"girl"}`,
		"rhinapi_media_editfilter":       `{"msg":"m","prompt":"soft glow"}`,
		"rhinapi_media_compress_video":   `{"msg":"m"}`,
		"rhinapi_media_subtitle_youtube": `{"msg":"m","url":"https://youtube.com/watch?v=abc"}`,
		"rhinapi_media_canvas":           `{"msg":"m","style":"quote","text":"hi"}`,
		"rhinapi_media_igqc":             `{"msg":"m","text":"hi"}`,
		"rhinapi_media_ttqc":             `{"msg":"m","text":"hi"}`,
		"rhinapi_media_textpro":          `{"msg":"m","theme":"neon","text":"hi"}`,
		"rhinapi_media_photooxy":         `{"msg":"m","theme":"neon","text":"hi"}`,
		"rhinapi_media_ephoto360":        `{"msg":"m","theme":"neon","text":"hi"}`,
		"rhinapi_threads":                `{"msg":"m","url":"https://threads.net/@a/post/b"}`,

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
		"getchid":                `{"args":"https://whatsapp.com/channel/AbC"}`,
		"hextorgba":              `{"args":"#ff5733"}`,
		"rgbatohex":              `{"args":"rgb(1,2,3)"}`,
		"profile":                `{}`,
		"stats":                  `{}`,
		"reactionmenu":           `{}`,
		"infogc":                 `{}`,
		"afk":                    `{"args":"tidur"}`,
		"setwelcome":             `{"event":"welcome","text":"halo"}`,
		"closetime":              `{"action":"close","when":"1 jam"}`,
		"schedule":               `{"op":"add","time":"22:00","action":"close","text":"tutup ya"}`,
		"schedule_list":          `{}`,
		"warn":                   `{"target":"628111111111","reason":"spam"}`,
		"unwarn":                 `{"target":"628111111111"}`,
		"resetwarn":              `{"target":"628111111111"}`,
		"warnlist":               `{}`,
		"memory":                 `{}`,
		"enhance":                `{"mode":"phox2"}`,
		"triggered":              `{}`,
		"swm":                    `{"pack":"punya gua"}`,
		"brat":                   `{"text":"halo"}`,
		"bratv":                  `{"text":"halo"}`,
		"iqc":                    `{"text":"halo"}`,
		"gtts":                   `{"lang":"id","text":"halo"}`,
		"elevenlabs":             `{"voice":"adam","text":"halo"}`,
		"mediafire":              `{"url":"https://www.mediafire.com/file/a/b"}`,
		"spotify":                `{"url":"https://open.spotify.com/track/a"}`,
		"gitclone":               `{"url":"https://github.com/a/b"}`,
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
		if d.Native {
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
	legacyOffered := 0
	for _, d := range offered {
		if _, added := rhinapiExpectedCommands[d.Source]; !added {
			legacyOffered++
		}
	}
	if legacyOffered != 92 {
		t.Fatalf("offered bot descriptors = %d, want 92", legacyOffered)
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
		if len(All()) != 93+len(rhinapiExpectedCommands) {
			b.Fatalf("manifest size changed: %d (want 93 bot + %d approved RhinAPI actions)", len(All()), len(rhinapiExpectedCommands))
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
			d, ok := localBenchDescriptor(tc.source)
			if !ok {
				b.Fatalf("missing descriptor %q", tc.source)
			}
			if _, err := d.Build(json.RawMessage(tc.raw)); err == nil {
				b.Fatalf("%s accepted invalid request", tc.source)
			}
		}
	}
}

// localBenchDescriptor resolves one catalog source without the removed Lookup
// helper, for the benchmark-only callers in this file.
func localBenchDescriptor(source string) (Descriptor, bool) {
	for _, d := range All() {
		if d.Source == source {
			return d, true
		}
	}
	return Descriptor{}, false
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
