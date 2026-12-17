package actions

import (
	"encoding/json"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func TestRhinAPIActionInventoryAndSchemas(t *testing.T) {
	actions := rhinapiActions()
	if len(actions) != len(rhinapiExpectedCommands) {
		t.Fatalf("descriptors=%d expected=%d", len(actions), len(rhinapiExpectedCommands))
	}
	if len(rhinapiExpectedCommands) != 53 {
		t.Fatalf("RhinAPI inventory=%d, want 53", len(rhinapiExpectedCommands))
	}
	seen := map[string]int{}
	for _, d := range actions {
		seen[d.Source]++
		want, ok := rhinapiExpectedCommands[d.Source]
		if !ok || want != d.Command {
			t.Errorf("unexpected source/command %q/%q", d.Source, d.Command)
		}
		if d.Description == "" {
			t.Errorf("%s empty description", d.Source)
		}
		fields := map[string]bool{}
		for _, f := range d.fields {
			if fields[f.Name] {
				t.Errorf("%s duplicate field %q", d.Source, f.Name)
			}
			fields[f.Name] = true
			if f.Description == "" {
				t.Errorf("%s.%s empty description", d.Source, f.Name)
			}
		}
	}
	for source := range rhinapiExpectedCommands {
		if seen[source] != 1 {
			t.Errorf("%s descriptor count=%d, want 1", source, seen[source])
		}
		if _, ok := lookupDescriptor(source); !ok {
			t.Errorf("%s missing from global catalog", source)
		}
	}
	for _, forbidden := range []string{"samp", "alkitab", "islamic", "carigambar_nsfw"} {
		if _, ok := lookupDescriptor(forbidden); ok {
			t.Errorf("unexpected alias/cancelled action %q", forbidden)
		}
	}
}

func TestRhinAPIActionsBuildFixedCommandArgsAndURL(t *testing.T) {
	cases := []struct{ source, payload, cmd, args, url string }{
		{"rhinapi_stalk", `{"msg":"m","platform":"threads","username":"alice","zone":"global"}`, "stalk", "threads alice global", ""},
		{"rhinapi_cari", `{"msg":"m","source":"spotify","query":"song"}`, "cari", "spotify song", ""},
		{"rhinapi_carivideo", `{"msg":"m","source":"youtube","query":"music"}`, "carivideo", "youtube music", ""},
		{"rhinapi_kbbi", `{"msg":"m","query":"kata"}`, "kbbi", "kata", ""},
		{"rhinapi_carigambar", `{"msg":"m","source":"bing","query":"mountain","count":"2"}`, "carigambar", "bing mountain --geser 2", ""},
		{"rhinapi_catalog_anime", `{"msg":"m","op":"search","q":"frieren"}`, "apianime", "search --q frieren", ""},
		{"rhinapi_mlbbapi", `{"msg":"m","mode":"build","query":"hero"}`, "mlbbapi", "build hero", ""},
		{"rhinapi_gameapi", `{"msg":"m","source":"pokemon","query":"pika","platform":"pc"}`, "gameapi", "pokemon pika --platform pc", ""},
		{"rhinapi_kuis", `{"msg":"m","type":"family100"}`, "kuis", "family100", ""},
		{"rhinapi_jawab", `{"msg":"m","text":"answer"}`, "jawab", "answer", ""},
		{"rhinapi_batalkuis", `{"msg":"m"}`, "batalkuis", "", ""},
		{"rhinapi_info_cuaca", `{"msg":"m","q":"Jakarta Selatan"}`, "cuaca", "--q Jakarta Selatan", ""},
		{"rhinapi_info_shalat", `{"msg":"m","city":"Jakarta"}`, "shalat", "--city Jakarta", ""},
		{"rhinapi_info_primbon", `{"msg":"m","type":"zodiak","date":"1990-01-01"}`, "primbon", "--type zodiak --date 1990-01-01", ""},
		{"rhinapi_info_quran", `{"msg":"m","mode":"search","q":"hati tenang"}`, "quran", "--mode search --q hati tenang", ""},
		{"rhinapi_catalog_drama", `{"msg":"m","op":"search","q":"drama","platform":"dramabox"}`, "apidrama", "search --q drama --platform dramabox", ""},
		{"rhinapi_info_qr", `{"msg":"m","text":"https://example.com"}`, "qr", "--text https://example.com", ""},
		{"rhinapi_info_random", `{"msg":"m","source":"cat"}`, "random", "--source cat", ""},
		{"rhinapi_info_kitab", `{"msg":"m","q":"scripture"}`, "kitab", "--q scripture", ""},
		{"rhinapi_media_translate", `{"msg":"m","language":"en","text":"halo"}`, "terjemahkan", "en halo", ""},
		{"rhinapi_media_baby", `{"msg":"m","gender":"girl"}`, "baby", "girl", ""},
		{"rhinapi_media_editfilter", `{"msg":"m","prompt":"soft glow"}`, "editfilter", "soft glow", ""},
		{"rhinapi_media_canvas", `{"msg":"m","style":"quote","text":"hi"}`, "canvas", "quote hi", ""},
		{"rhinapi_media_textpro", `{"msg":"m","theme":"neon","text":"hi"}`, "textpro", "neon hi", ""},
		{"rhinapi_media_subtitle_youtube", `{"msg":"m","url":"https://youtube.com/watch?v=abc"}`, "subtitleyt", "https://youtube.com/watch?v=abc", "https://youtube.com/watch?v=abc"},
		{"rhinapi_threads", `{"msg":"m","url":"https://threads.net/@a/post/b"}`, "threadsdl", "https://threads.net/@a/post/b", "https://threads.net/@a/post/b"},
	}
	for _, tc := range cases {
		t.Run(tc.source, func(t *testing.T) {
			d := descriptor(t, tc.source)
			req, err := d.Build(json.RawMessage(tc.payload))
			if err != nil {
				t.Fatal(err)
			}
			if req.Command != tc.cmd || req.RawArgs != tc.args || req.URL != tc.url {
				t.Fatalf("got command=%q args=%q url=%q; want %q/%q/%q", req.Command, req.RawArgs, req.URL, tc.cmd, tc.args, tc.url)
			}
			var props map[string]json.RawMessage
			if err := json.Unmarshal([]byte(tc.payload), &props); err != nil {
				t.Fatal(err)
			}
			props["command"] = json.RawMessage(`"owner"`)
			bad, _ := json.Marshal(props)
			if _, err := d.Build(bad); err == nil {
				t.Fatal("unknown command injection property accepted")
			}
		})
	}
}

func TestRhinAPIActionsRejectInvalidEnumsAndEnforceEligibility(t *testing.T) {
	for _, tc := range []struct{ source, payload string }{
		{"rhinapi_stalk", `{"msg":"m","platform":"samp","username":"x"}`},
		{"rhinapi_carigambar", `{"msg":"m","source":"gis","query":"x"}`},
		{"rhinapi_kuis", `{"msg":"m","type":"anime"}`},
		{"rhinapi_media_baby", `{"msg":"m","gender":"other"}`},
		{"rhinapi_gameapi", `{"msg":"m","source":"samp"}`},
		{"rhinapi_info_random", `{"msg":"m","source":"nsfw"}`},
	} {
		if _, err := descriptor(t, tc.source).Build(json.RawMessage(tc.payload)); err == nil {
			t.Errorf("%s accepted invalid enum", tc.source)
		}
	}
	imageCtx := ai.ToolContext{HasMedia: true, MediaKind: "image"}
	videoCtx := ai.ToolContext{HasMedia: true, MediaKind: "video"}
	for _, source := range []string{"rhinapi_media_ocr", "rhinapi_media_describe", "rhinapi_media_colorize", "rhinapi_media_unblur", "rhinapi_media_clay", "rhinapi_media_zombie", "rhinapi_media_baby", "rhinapi_media_editfilter"} {
		d := descriptor(t, source)
		if d.Eligible(ai.ToolContext{}) {
			t.Errorf("%s eligible without image", source)
		}
		if !d.Eligible(imageCtx) {
			t.Errorf("%s ineligible with image", source)
		}
	}
	if d := descriptor(t, "rhinapi_media_compress_video"); d.Eligible(ai.ToolContext{}) || !d.Eligible(videoCtx) {
		t.Error("video compression eligibility mismatch")
	}
	for _, source := range []string{"rhinapi_threads", "rhinapi_media_subtitle_youtube"} {
		d := descriptor(t, source)
		if d.Eligible(ai.ToolContext{}) || !d.Eligible(ai.ToolContext{HasURL: true}) {
			t.Errorf("%s URL eligibility mismatch", source)
		}
	}
}
