package actions

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func mustBuild(t *testing.T, source string, raw string) Request {
	t.Helper()
	req, err := descriptor(t, source).Build(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("Build(%s): %v", source, err)
	}
	return req
}

func lookupDescriptor(source string) (Descriptor, bool) {
	for _, d := range All() {
		if d.Source == source {
			return d, true
		}
	}
	return Descriptor{}, false
}

func descriptor(t *testing.T, source string) Descriptor {
	t.Helper()
	d, ok := lookupDescriptor(source)
	if !ok {
		t.Fatalf("missing descriptor %q", source)
	}
	return d
}

func TestAIParityActionManifestComplete(t *testing.T) {
	urlTools := []string{"yt", "tt", "ig", "fb", "x", "rd", "sc"}
	runtimeTools := []string{
		"text2img", "removebg", "tourl", "transcribe", "whatmusic", "ssweb",
		"objectdetection", "docinfo", "pdftext", "img2prompt", "remini",
		"animesearch", "pinsticker", "textdoc", "getchid", "hextorgba",
		"rgbatohex", "profile", "stats", "reactionmenu", "infogc", "afk",
	}
	staticTools := []string{
		"download_choice", "download_platform_list", "voice", "voice_limit",
		"remind", "checklist", "memory_save", "long_answer_delivery",
		"image_source_chooser", "image_search", "pinterestvideo", "pinterestdl",
		"sticker", "soundsticker", "smeme",
		"convert_media", "ytdlp", "lyrics", "menu", "opengroup", "closegroup",
		"kick", "promote", "demote", "grouplink", "setdesc", "setname",
		"hidetag", "add", "toggle", "resetlink",
	}
	special := []string{"imageedit", "videoenhance", "docask"}
	interactive := []string{"send_button", "send_list"}
	want := append(append(append(append(urlTools, runtimeTools...), staticTools...), special...), interactive...)
	if len(rhinapiExpectedCommands) != len(rhinapiActions()) {
		t.Fatalf("approved RhinAPI inventory=%d descriptors=%d", len(rhinapiExpectedCommands), len(rhinapiActions()))
	}
	for source := range rhinapiExpectedCommands {
		want = append(want, source)
	}

	if len(All()) != 86+len(rhinapiExpectedCommands) {
		t.Fatalf("manifest size = %d, want 86 bot + %d approved RhinAPI actions", len(All()), len(rhinapiExpectedCommands))
	}
	for source, command := range rhinapiExpectedCommands {
		d, ok := lookupDescriptor(source)
		if !ok || d.Command != command {
			t.Errorf("RhinAPI action %q = (%v, command %q), want fixed command %q", source, ok, d.Command, command)
		}
	}
	if len(urlTools) != 7 || len(runtimeTools) != 22 || len(staticTools) != 31 || len(special) != 3 || len(interactive) != 2 {
		t.Fatalf("source family counts changed: %d/%d/%d/%d/%d", len(urlTools), len(runtimeTools), len(staticTools), len(special), len(interactive))
	}
	seen := map[string]bool{}
	for _, d := range All() {
		if d.Name != "action_"+d.Source {
			t.Errorf("%s name = %q", d.Source, d.Name)
		}
		if seen[d.Name] {
			t.Errorf("duplicate tool name %q", d.Name)
		}
		seen[d.Name] = true
		if d.Description == "" {
			t.Errorf("%s has no description", d.Source)
		}
		if d.Eligible == nil {
			t.Errorf("%s has no eligibility", d.Source)
		}
		var schema map[string]any
		if err := json.Unmarshal(d.Parameters, &schema); err != nil {
			t.Errorf("%s schema is not JSON: %v", d.Source, err)
		}
		if schema["type"] != "object" {
			t.Errorf("%s schema type = %v", d.Source, schema["type"])
		}
	}
	for _, source := range want {
		if _, ok := lookupDescriptor(source); !ok {
			t.Errorf("manifest missing source %q", source)
		}
	}
	// Removed download platforms must not come back as callable URL tools.
	for _, removed := range []string{"vm", "dm", "tw"} {
		if _, ok := lookupDescriptor(removed); ok {
			t.Errorf("removed platform action %q is still in the catalog", removed)
		}
	}
	for _, forbidden := range []string{"rhin", "autoai", "aichat", "ai_interactive", "resetaichat", "clearsesichat"} {
		for _, d := range All() {
			if d.Command == forbidden {
				t.Errorf("recursive AI command exposed: %s -> %s", d.Source, d.Command)
			}
		}
	}
	if d := descriptor(t, "memory_save"); !d.Native {
		t.Error("memory_save must reuse the native tool, not a wrapper action")
	}
	for _, source := range []string{"setdesc", "setname"} {
		d := descriptor(t, source)
		if d.Command != source {
			t.Errorf("%s must be a fixed route now: %+v", source, d)
		}
	}
	for _, source := range []string{"getchid", "hextorgba", "rgbatohex", "profile", "stats", "reactionmenu", "infogc", "afk"} {
		if d := descriptor(t, source); d.Command != source {
			t.Errorf("%s command = %q, want an offered fixed route", source, d.Command)
		}
	}
	if d := descriptor(t, "rgbatohex"); d.Command != "rgbatohex" {
		t.Errorf("rgbatohex command = %q", d.Command)
	}
	if d := descriptor(t, "stats"); d.Command != "stats" {
		t.Errorf("stats command = %q", d.Command)
	}
	if d := descriptor(t, "reactionmenu"); d.Command != "reactionmenu" {
		t.Errorf("reactionmenu command = %q", d.Command)
	}
	for _, source := range []string{"download_choice", "download_platform_list", "send_button", "send_list", "image_source_chooser", "long_answer_delivery", "voice_limit"} {
		if d := descriptor(t, source); !d.Output || d.OutputCommand == "" {
			t.Errorf("%s must be an output callback descriptor", source)
		}
	}
	if d := descriptor(t, "voice_limit"); !strings.Contains(strings.ToLower(d.Description), "quota") ||
		strings.Contains(strings.ToLower(d.Description), "sariawan") {
		t.Errorf("voice_limit description must state the real limit: %q", d.Description)
	}
}

func TestImageSearchAllowsTwoChainStages(t *testing.T) {
	if got := descriptor(t, "image_search").ToolSpec().MaxSuccessPerTurn; got != 3 {
		t.Errorf("image_search MaxSuccessPerTurn=%d, want 3", got)
	}
	for _, source := range []string{"pinterestvideo", "sticker", "smeme", "pinsticker"} {
		if got := descriptor(t, source).ToolSpec().MaxSuccessPerTurn; got != 2 {
			t.Errorf("%s MaxSuccessPerTurn=%d, want 2 for an explicit multi-output chain", source, got)
		}
	}
	for _, source := range []string{"remind", "download_choice"} {
		if got := descriptor(t, source).ToolSpec().MaxSuccessPerTurn; got != 1 {
			t.Errorf("%s MaxSuccessPerTurn=%d, want 1", source, got)
		}
	}
}

func TestAIParityActionBuildFamilies(t *testing.T) {
	cases := []struct {
		source string
		raw    string
		cmd    string
		args   string
		target string
		url    string
		output bool
	}{
		{"yt", `{"url":"https://youtu.be/abc","msg":"ok"}`, "yt", "https://youtu.be/abc", "", "https://youtu.be/abc", false},
		{"sc", `{"url":"https://soundcloud.com/a/b","type":"audio"}`, "soundcloud", "https://soundcloud.com/a/b", "", "https://soundcloud.com/a/b", false},
		{"sc", `{"url":"https://soundcloud.com/a/b"}`, "soundcloud", "https://soundcloud.com/a/b", "", "https://soundcloud.com/a/b", false},
		{"tt", `{"url":"https://www.tiktok.com/@a/video/1"}`, "tiktok", "https://www.tiktok.com/@a/video/1", "", "https://www.tiktok.com/@a/video/1", false},
		{"text2img", `{"args":"orange cat","msg":"bikin","gen":{"size":"1024x1024","seed":42}}`, "txt2img", "orange cat", "", "", false},
		{"imageedit", `{"prompt":"make it anime","confidence":0.9,"gen":{"size":"16:9"}}`, "imageedit", "make it anime", "", "", false},
		{"videoenhance", `{"msg":"enhance"}`, "vhd", "", "", "", false},
		{"docask", `{"question":"ringkas","pages":"1-2"}`, "docask", "1-2|ringkas", "", "", false},
		{"pdftext", `{"args":"3-4"}`, "pdftext", "3-4", "", "", false},
		{"docinfo", `{}`, "docinfo", "", "", "", false},
		{"image_search", `{"source":"pinterest","query":"raiden shogun"}`, "carigambar", "-pinterest raiden shogun", "", "", false},
		{"image_search", `{"source":"google","query":"mount fuji"}`, "carigambar", "-google mount fuji", "", "", false},
		{"image_search", `{"source":"pixiv","query":"hatsune miku"}`, "carigambar", "-pixiv hatsune miku", "", "", false},
		{"pinterestdl", `{"url":"https://pin.it/abc"}`, "pinterestdl", "https://pin.it/abc", "", "https://pin.it/abc", false},
		{"lyrics", `{"query":"lagu a"}`, "lyrics", "lagu a", "", "", false},
		{"remind", `{"action":"add","duration":"10 menit","text":"minum obat"}`, "remind", "add 10 menit|minum obat", "", "", false},
		{"remind", `{"action":"add","duration":"2026-12-09 19:30","text":"minum obat"}`, "remind", "add 2026-12-09 19:30|minum obat", "", "", false},
		{"remind", `{"action":"add","duration":"jumat 19:30","text":"olahraga"}`, "remind", "add jumat 19:30|olahraga", "", "", false},
		{"remind", `{"action":"add","duration":"besok jam 8 pagi","text":"olahraga"}`, "remind", "add besok jam 8 pagi|olahraga", "", "", false},
		{"remind", `{"action":"add","duration":"tiap hari 8 pagi","text":"minum obat"}`, "remind", "add tiap hari 8 pagi|minum obat", "", "", false},
		{"remind", `{"action":"add","duration":"tiap jumat 19:30 3 kali","text":"olahraga"}`, "remind", "add tiap jumat 19:30 3 kali|olahraga", "", "", false},
		{"checklist", `{"action":"add","title":"Belanja","items":["beras","telur"]}`, "checklist", "add Belanja|beras, telur", "", "", false},
		{"toggle", `{"feature":"welcome","enabled":false}`, "off", "welcome", "", "", false},
		{"opengroup", `{}`, "group", "open", "", "", false},
		{"resetlink", `{}`, "group", "resetlink", "", "", false},
		{"kick", `{"target":"628111111111"}`, "kick", "", "628111111111", "", false},
		{"promote", `{"target":"628111111111"}`, "promote", "", "628111111111", "", false},
		{"demote", `{"target":"628111111111"}`, "demote", "", "628111111111", "", false},
		{"add", `{"target":"628111111111"}`, "add", "", "628111111111", "", false},
		{"convert_media", `{"to":"gif"}`, "togif", "", "", "", false},
		{"convert_media", `{"to":"mp3"}`, "tomp3", "", "", "", false},
		{"voice", `{"msg":"halo semuanya"}`, "voice", "halo semuanya", "", "", false},
		{"sticker", `{}`, "s", "", "", "", false},
		{"smeme", `{"text":"atas|bawah"}`, "smeme", "atas|bawah", "", "", false},
		{"soundsticker", `{}`, "soundsticker", "", "", "", false},
		{"menu", `{}`, "menu", "", "", "", false},
		{"stats", `{}`, "stats", "", "", "", false},
		{"reactionmenu", `{}`, "reactionmenu", "", "", "", false},
		{"ssweb", `{"args":"https://example.com"}`, "ssweb", "https://example.com", "", "https://example.com", false},
		{"getchid", `{"args":"https://whatsapp.com/channel/abc"}`, "getchid", "https://whatsapp.com/channel/abc", "", "https://whatsapp.com/channel/abc", false},
		{"hextorgba", `{"args":"#ff5733"}`, "hextorgba", "#ff5733", "", "", false},
		{"rgbatohex", `{"args":"rgba(255,87,51,1)"}`, "rgbatohex", "rgba(255,87,51,1)", "", "", false},
		{"download_choice", `{"msg":"mau yang mana?","buttons":[{"displayText":"MP4","id":"download_mp4"}]}`, "", "", "", "", true},
		{"download_platform_list", `{"msg":"pilih","buttonText":"Platform","sections":[{"title":"Video","rows":[{"title":"YouTube","id":"platform_youtube"}]}]}`, "", "", "", "", true},
		{"image_source_chooser", `{"msg":"source?","query":"sakura"}`, "", "", "", "", true},
		{"long_answer_delivery", `{"msg":"panjang","delivery":{"offer":true}}`, "", "", "", "", true},
		{"voice_limit", `{"msg":"lagi sariawan"}`, "", "", "", "", true},
	}
	for _, tc := range cases {
		req := mustBuild(t, tc.source, tc.raw)
		if req.Command != tc.cmd || req.RawArgs != tc.args || req.Target != tc.target || req.URL != tc.url || req.Output != tc.output {
			t.Errorf("%s = {cmd:%q args:%q target:%q url:%q output:%v}, want {cmd:%q args:%q target:%q url:%q output:%v}",
				tc.source, req.Command, req.RawArgs, req.Target, req.URL, req.Output,
				tc.cmd, tc.args, tc.target, tc.url, tc.output)
		}
		if len(req.Config) == 0 || !json.Valid(req.Config) {
			t.Errorf("%s config is not valid JSON", tc.source)
		}
	}
}

func TestAIParityConversionConsumerAliases(t *testing.T) {
	// v1 helpers/interactive/aiResponseDispatch.js:235-249 is the execution
	// contract, including consumer aliases omitted by its prose schema.
	for target, command := range map[string]string{
		"mp4": "tomp4", "video": "tomp4", "gif": "togif",
		"image": "toimage", "img": "toimage", "jpg": "webp2jpg",
		"jpeg": "webp2jpg", "png": "webp2png", "audio": "toaudio",
		"mp3": "tomp3", "vn": "tovn",
	} {
		t.Run(target, func(t *testing.T) {
			req := mustBuild(t, "convert_media", `{"to":"`+target+`"}`)
			if req.Command != command {
				t.Fatalf("target=%s command=%s want=%s", target, req.Command, command)
			}
		})
	}
}

func TestAIParityActionBuildRemainingFamilies(t *testing.T) {
	cases := []struct {
		source string
		raw    string
		cmd    string
		args   string
	}{
		{"tt", `{"url":"https://www.tiktok.com/@a/video/1"}`, "tiktok", "https://www.tiktok.com/@a/video/1"},
		{"ig", `{"url":"https://instagram.com/p/abc"}`, "instagramdl", "https://instagram.com/p/abc"},
		{"fb", `{"url":"https://facebook.com/watch/1"}`, "facebookdl", "https://facebook.com/watch/1"},
		{"x", `{"url":"https://x.com/a/status/1"}`, "x", "https://x.com/a/status/1"},
		{"rd", `{"url":"https://reddit.com/r/a/1"}`, "rd", "https://reddit.com/r/a/1"},
		{"removebg", `{}`, "removebg", ""},
		{"tourl", `{}`, "tourl", ""},
		{"transcribe", `{}`, "transcribe", ""},
		{"whatmusic", `{}`, "whatmusic", ""},
		{"objectdetection", `{}`, "objectdetection", ""},
		{"img2prompt", `{}`, "img2prompt", ""},
		{"remini", `{}`, "hd", ""},
		{"remini", `{"mode":"phox4"}`, "hd", "phox4"},
		{"animesearch", `{}`, "animesearch", ""},
		{"pinsticker", `{"args":"cat"}`, "pinstik", "cat"},
		{"textdoc", `{"args":"hello"}`, "textdoc", "hello"},
		{"profile", `{}`, "profile", ""},
		{"infogc", `{}`, "infogc", ""},
		{"afk", `{"args":"makan"}`, "afk", "makan"},
		{"pinterestvideo", `{"query":"cat"}`, "pinvid", "cat"},
		{"image_search", `{"source":"safebooru","query":"miku"}`, "carigambar", "-safebooru miku"},
		{"image_search", `{"source":"danbooru","query":"miku"}`, "carigambar", "-danbooru miku"},
		{"image_search", `{"source":"waifu","query":"maid"}`, "carigambar", "-waifu"},
		{"image_search", `{"source":"neko","query":"cat"}`, "neko", "cat"},
		{"image_search", `{"source":"neko"}`, "neko", ""},
		{"image_search", `{"source":"neko","amount":5}`, "neko", ""},
		{"image_search", `{"source":"openverse","query":"fuji"}`, "carigambar", "-openverse fuji"},
		{"grouplink", `{}`, "group", "linkgc"},
		{"closegroup", `{}`, "group", "close"},
		{"hidetag", `{"msg":"hai"}`, "hidetag", "hai"},
		{"ytdlp", `{"url":"https://youtu.be/x","type":"vn"}`, "playvn", "https://youtu.be/x"},
		{"ytdlp", `{"url":"https://youtu.be/x","type":"mp3"}`, "ytmp3", "https://youtu.be/x"},
		{"ytdlp", `{"url":"https://youtu.be/x","type":"audio"}`, "ytm4a", "https://youtu.be/x"},
		{"ytdlp", `{"url":"https://youtu.be/x"}`, "ytdlp", "https://youtu.be/x"},
		{"send_button", `{"msg":"pilih","buttons":[{"displayText":"A","id":"a"}]}`, "", ""},
		{"send_list", `{"msg":"pilih","buttonText":"List","sections":[{"title":"A","rows":[{"title":"A","id":"a"}]}]}`, "", ""},
	}
	for _, tc := range cases {
		req := mustBuild(t, tc.source, tc.raw)
		if req.Command != tc.cmd || req.RawArgs != tc.args {
			t.Errorf("%s = {cmd:%q args:%q}, want {cmd:%q args:%q}", tc.source, req.Command, req.RawArgs, tc.cmd, tc.args)
		}
	}
	if req := mustBuild(t, "setdesc", `{"value":"new"}`); req.Command != "setdesc" || req.RawArgs != "new" {
		t.Errorf("setdesc route = %+v", req)
	}
	if req := mustBuild(t, "setname", `{"value":"new"}`); req.Command != "setname" || req.RawArgs != "new" {
		t.Errorf("setname route = %+v", req)
	}
	if req := mustBuild(t, "memory_save", `{"facts":[{"key":"a","value":"b"}]}`); !req.Native || req.Command != "" {
		t.Errorf("memory_save must stay native: %+v", req)
	}
}

func TestAIParityActionRejectsUnsafeJSON(t *testing.T) {
	cases := []struct {
		name   string
		source string
		raw    string
		want   string
	}{
		{"unknown field", "image_search", `{"source":"pinterest","query":"x","jid":"6281@s.whatsapp.net"}`, "unknown field"},
		{"null field", "text2img", `{"args":null}`, "null"},
		{"null payload", "menu", `null`, "null"},
		{"trailing", "text2img", `{"args":"x"} {}`, "trailing"},
		{"wrong type", "text2img", `{"args":123}`, "string"},
		{"missing required", "remind", `{"action":"add","duration":"10 menit"}`, "missing required"},
		{"empty required", "image_search", `{"source":"pinterest","query":"   "}`, "empty"},
		{"sticker text", "sticker", `{"text":"meme"}`, "smeme"},
		{"nsfw confirm", "image_search", `{"source":"pixiv","query":"miku --confirm"}`, "explicit user confirmation"},
		{"nsfw confirm danbooru", "image_search", `{"source":"danbooru","query":"miku --confirm"}`, "explicit user confirmation"},
		{"unsafe path", "long_answer_delivery", `{"msg":"x","delivery":{"offer":true,"files":[{"path":"../secret","content":"x"}]}}`, "delivery root"},
		{"absolute path", "long_answer_delivery", `{"msg":"x","delivery":{"offer":true,"files":[{"path":"C:/secret","content":"x"}]}}`, "relative"},
		{"bad url", "ytdlp", `{"url":"file:///etc/passwd"}`, "http"},
		{"bad button count", "download_choice", `{"msg":"x","buttons":[]}`, "at least"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := descriptor(t, tc.source).Build(json.RawMessage(tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}

	// The target is a hint only; no JID-shaped field can be smuggled into the
	// command args. The parent must resolve target against mentions/quote/self.
	req := mustBuild(t, "kick", `{"target":"628111111111"}`)
	if req.RawArgs != "" {
		t.Errorf("target must not become raw args: %q", req.RawArgs)
	}
	if req.Target != "628111111111" {
		t.Errorf("target hint = %q", req.Target)
	}
	if _, err := descriptor(t, "kick").Build(json.RawMessage(`{"target":"628111111111","jid":"628111111111@s.whatsapp.net"}`)); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("forged jid field err = %v", err)
	}

	big := `{"args":"` + strings.Repeat("a", MaxPayloadBytes+1) + `"}`
	if _, err := descriptor(t, "text2img").Build(json.RawMessage(big)); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized payload err = %v", err)
	}
}

func TestAIParityActionEligibility(t *testing.T) {
	base := ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net"}
	with := func(f func(*ai.ToolContext)) ai.ToolContext {
		tc := base
		f(&tc)
		return tc
	}
	cases := []struct {
		source string
		tc     ai.ToolContext
		want   bool
	}{
		{"imageedit", with(func(tc *ai.ToolContext) { tc.MediaKind = "image" }), true},
		{"imageedit", with(func(tc *ai.ToolContext) { tc.MediaKind = "sticker" }), true},
		{"imageedit", with(func(tc *ai.ToolContext) { tc.MediaKind = "video" }), false},
		{"sticker", with(func(tc *ai.ToolContext) { tc.MediaKind = "video" }), true},
		{"sticker", with(func(tc *ai.ToolContext) { tc.MediaKind = "audio" }), false},
		{"soundsticker", with(func(tc *ai.ToolContext) { tc.MediaKind = "video" }), true},
		{"soundsticker", with(func(tc *ai.ToolContext) { tc.MediaKind = "image" }), false},
		{"convert_media", with(func(tc *ai.ToolContext) { tc.MediaKind = "pdf" }), true},
		{"convert_media", with(func(tc *ai.ToolContext) { tc.MediaKind = "document" }), true},
		{"transcribe", with(func(tc *ai.ToolContext) { tc.MediaKind = "audio" }), true},
		{"transcribe", with(func(tc *ai.ToolContext) { tc.MediaKind = "image" }), false},
		{"docask", with(func(tc *ai.ToolContext) { tc.MediaKind = "pdf" }), true},
		{"docask", with(func(tc *ai.ToolContext) { tc.MediaKind = "document" }), false},
		{"ytdlp", with(func(tc *ai.ToolContext) { tc.HasURL = true }), true},
		{"ytdlp", with(func(tc *ai.ToolContext) { tc.HasURL = false }), false},
		{"kick", with(func(tc *ai.ToolContext) { tc.IsGroup = true; tc.IsBotAdmin = true; tc.IsAdmin = true }), true},
		{"kick", with(func(tc *ai.ToolContext) { tc.IsGroup = true; tc.IsBotAdmin = true; tc.IsAdmin = false }), false},
		{"kick", with(func(tc *ai.ToolContext) { tc.IsGroup = false; tc.IsOwner = true; tc.IsBotAdmin = true }), false},
		{"grouplink", with(func(tc *ai.ToolContext) { tc.IsGroup = true; tc.IsBotAdmin = true }), true},
		{"grouplink", with(func(tc *ai.ToolContext) { tc.IsGroup = true; tc.IsBotAdmin = false }), false},
		{"infogc", with(func(tc *ai.ToolContext) { tc.IsGroup = true }), true},
		{"infogc", base, false},
		{"memory", with(func(tc *ai.ToolContext) { tc.IsGroup = true }), false},
		{"memory", base, true},
		{"unwarn", with(func(tc *ai.ToolContext) { tc.IsGroup = true }), false},
		{"unwarn", with(func(tc *ai.ToolContext) { tc.IsGroup, tc.IsAdmin = true, true }), true},
		{"warn", with(func(tc *ai.ToolContext) { tc.IsGroup, tc.IsAdmin = true, true }), false},
		{"voice", with(func(tc *ai.ToolContext) { tc.VoiceLimitHit = false }), true},
		{"voice", with(func(tc *ai.ToolContext) { tc.VoiceLimitHit = true }), false},
		{"voice_limit", with(func(tc *ai.ToolContext) { tc.VoiceLimitHit = true }), true},
		{"voice_limit", with(func(tc *ai.ToolContext) { tc.VoiceLimitHit = false }), false},
		{"memory_save", with(func(tc *ai.ToolContext) { tc.MemoryConsent = true }), true},
		{"memory_save", with(func(tc *ai.ToolContext) { tc.MemoryConsent = true; tc.IsGroup = true }), false},
		{"memory_save", with(func(tc *ai.ToolContext) { tc.MemoryConsent = false }), false},
		{"menu", base, true},
	}
	for _, tc := range cases {
		d := descriptor(t, tc.source)
		if got := d.Eligible(tc.tc); got != tc.want {
			t.Errorf("%s eligible(%+v) = %v, want %v", tc.source, tc.tc, got, tc.want)
		}
	}
}

func TestAIParityActionURLIsHintOnly(t *testing.T) {
	d := descriptor(t, "ytdlp")
	// A model-invented URL is syntactically valid but the trusted context says
	// there is no URL, so the action is not offered/executable. When HasURL is
	// true the parent callback still rechecks the exact source envelope.
	req := mustBuild(t, "ytdlp", `{"url":"https://example.com/video"}`)
	if req.URL != "https://example.com/video" {
		t.Fatalf("url hint = %q", req.URL)
	}
	if d.Eligible(ai.ToolContext{}) {
		t.Error("ytdlp eligible without trusted HasURL")
	}
	if !d.Eligible(ai.ToolContext{HasURL: true}) {
		t.Error("ytdlp not eligible with trusted HasURL")
	}
}

func TestAIParityActionRejectsModelConfirmForEveryQuery(t *testing.T) {
	// Safe providers are included: their parsers can still interpret the token.
	calls := map[string][2]string{"pinterestvideo": {"pinterestvideo", ""}, "lyrics": {"lyrics", ""}}
	for _, source := range imageSearchSources {
		calls["image_search "+source] = [2]string{"image_search", `"source":"` + source + `",`}
	}
	for name, call := range calls {
		req := mustBuild(t, call[0], `{`+call[1]+`"query":"miku"}`)
		if strings.Contains(strings.ToLower(req.RawArgs), "--confirm") {
			t.Errorf("%s synthesized --confirm: %q", name, req.RawArgs)
		}
		for _, query := range []string{`miku --confirm`, `miku   --CONFIRM`, `miku\n--confirm`} {
			if _, err := descriptor(t, call[0]).Build(json.RawMessage(`{` + call[1] + `"query":"` + query + `"}`)); err == nil {
				t.Errorf("%s accepted model-supplied --confirm: %s", name, query)
			}
		}
	}
	if _, err := descriptor(t, "pinsticker").Build(json.RawMessage(`{"args":"cat --confirm"}`)); err == nil {
		t.Error("pinsticker accepted model-supplied --confirm")
	}
	if _, err := descriptor(t, "image_source_chooser").Build(json.RawMessage(`{"msg":"source?","query":"cat --confirm"}`)); err == nil {
		t.Error("image_source_chooser accepted model-supplied --confirm")
	}
}

func TestAIParityActionGenerationIsExposed(t *testing.T) {
	req := mustBuild(t, "text2img", `{"args":"cat","gen":{"size":"1024x1024","seed":2147483647,"negative_prompt":"blur","prompt_extend":true,"watermark":false}}`)
	if len(req.Gen) == 0 {
		t.Fatal("text2img gen was silently dropped")
	}
	var gen map[string]any
	if err := json.Unmarshal(req.Gen, &gen); err != nil {
		t.Fatalf("gen JSON: %v", err)
	}
	if gen["size"] != "1024x1024" || gen["negative_prompt"] != "blur" {
		t.Errorf("gen = %s", req.Gen)
	}
	req = mustBuild(t, "imageedit", `{"prompt":"x","gen":{"size":"9:16","thinking_mode":true}}`)
	if len(req.Gen) == 0 || !strings.Contains(string(req.Gen), "9:16") || !strings.Contains(string(req.Gen), "thinking_mode") {
		t.Errorf("imageedit gen = %s", req.Gen)
	}
	for _, raw := range []string{
		`{"args":"cat","gen":{"size":"huge"}}`,
		`{"args":"cat","gen":{"size":"4K"}}`,
		`{"args":"cat","gen":{"seed":-1}}`,
		`{"args":"cat","gen":{"seed":2147483648}}`,
	} {
		if _, err := descriptor(t, "text2img").Build(json.RawMessage(raw)); err == nil {
			t.Errorf("accepted invalid generation %s", raw)
		}
	}
}

// TestAIParityImageSearchAmountField proves the explicit image-count field
// exists for every image source. V1 carried the count as a --geser token in
// cfg.query; that legacy form stays accepted, and the structured field wins
// when both are present.
func TestAIParityImageSearchAmountField(t *testing.T) {
	sources := []string{"image_source_chooser", "image_search", "pinterestvideo"}
	for _, source := range sources {
		var schema struct {
			Properties map[string]struct {
				Type string `json:"type"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(descriptor(t, source).Parameters, &schema); err != nil {
			t.Fatalf("%s schema: %v", source, err)
		}
		if schema.Properties["amount"].Type != "integer" {
			t.Errorf("%s amount schema = %q, want integer", source, schema.Properties["amount"].Type)
		}
		raw := `{"msg":"Pilih sumber gambar","query":"sakura","amount":10}`
		if source == "image_search" {
			raw = `{"source":"google","msg":"Pilih sumber gambar","query":"sakura","amount":10}`
		}
		req := mustBuild(t, source, raw)
		if !strings.Contains(string(req.Config), `"amount":10`) {
			t.Errorf("%s dropped amount: %s", source, req.Config)
		}
	}
	req := mustBuild(t, "image_search", `{"source":"openverse","query":"sakura"}`)
	if strings.Contains(req.RawArgs, "--geser") {
		t.Errorf("absent amount leaked a flag: %q", req.RawArgs)
	}
	// V1 legacy form: --geser stays in the query text and the bridge lets the
	// structured field win when both are present.
	if req := mustBuild(t, "image_search", `{"source":"openverse","query":"sakura --geser 7"}`); req.RawArgs != "-openverse sakura --geser 7" {
		t.Errorf("legacy query flag = %q", req.RawArgs)
	}
	// V1's parseResultAmount did parseInt(String(value)), so a numeric string
	// is the same count; other non-integers are rejected by the schema.
	if req := mustBuild(t, "image_search", `{"source":"openverse","query":"sakura","amount":"10"}`); !strings.Contains(string(req.Config), `"amount":10`) {
		t.Errorf("numeric string amount = %s", req.Config)
	}
	for _, raw := range []string{
		`{"query":"sakura","amount":"banyak"}`,
		`{"query":"sakura","amount":1.5}`,
		`{"query":"sakura","amount":true}`,
	} {
		if _, err := descriptor(t, "image_search").Build(json.RawMessage(strings.Replace(raw, "{", `{"source":"openverse",`, 1))); err == nil {
			t.Errorf("accepted non-integer amount: %s", raw)
		}
	}
}

// TestAIParityActionMenuOptionalMsg locks the fixed no-arg menu action's
// optional acknowledgement field: a model may include msg (the command ignores
// it), but no args/query or arbitrary field may reach the route, and the schema
// stays closed (additionalProperties=false).
func TestAIParityActionMenuOptionalMsg(t *testing.T) {
	req := mustBuild(t, "menu", `{}`)
	if req.Command != "menu" || req.RawArgs != "" || req.Message != "" {
		t.Fatalf("menu empty = %+v", req)
	}
	req = mustBuild(t, "menu", `{"msg":"ini menu ya"}`)
	if req.Command != "menu" || req.RawArgs != "" || req.Message != "ini menu ya" {
		t.Fatalf("menu msg = %+v", req)
	}
	for _, raw := range []string{
		`{"args":"x"}`,
		`{"query":"x"}`,
		`{"msg":"x","unknown":true}`,
	} {
		if _, err := descriptor(t, "menu").Build(json.RawMessage(raw)); err == nil || !strings.Contains(err.Error(), "unknown field") {
			t.Errorf("menu %s err = %v, want unknown field", raw, err)
		}
	}
	var schema struct {
		Type                 string `json:"type"`
		AdditionalProperties bool   `json:"additionalProperties"`
		Properties           map[string]struct {
			Type      string `json:"type"`
			MaxLength int    `json:"maxLength"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(descriptor(t, "menu").Parameters, &schema); err != nil {
		t.Fatalf("menu schema: %v", err)
	}
	if schema.Type != "object" || schema.AdditionalProperties {
		t.Errorf("menu schema not closed object: %+v", schema)
	}
	if len(schema.Properties) != 1 || schema.Properties["msg"].Type != "string" {
		t.Errorf("menu schema properties = %+v", schema.Properties)
	}
}

// TestBuildSharedObjectPeekPreservesValidation locks the single-parse ref /
// continue peek against decodeObject's closed-object, duplicate-key and error
// precedence behavior.
func TestBuildSharedObjectPeekPreservesValidation(t *testing.T) {
	req := mustBuild(t, "text2img", `{"args":"cat","ref":" prev ","continue":true,"stage_only":true}`)
	if req.Ref != "prev" || !req.Continue || !req.ContinueSet || !req.StageOnly {
		t.Fatalf("valid peek = %+v", req)
	}
	req = mustBuild(t, "text2img", `{"args":"cat"}`)
	if req.Continue || req.ContinueSet {
		t.Fatalf("omitted continue = %+v", req)
	}
	req = mustBuild(t, "text2img", `{"args":"cat","continue":false}`)
	if req.Continue || !req.ContinueSet {
		t.Fatalf("explicit continue=false = %+v", req)
	}
	// encoding/json keeps the last duplicate key; the shared parse must too.
	req = mustBuild(t, "text2img", `{"args":"cat","continue":false,"continue":true,"ref":"bogus","ref":"prev"}`)
	if req.Ref != "prev" || !req.Continue || !req.ContinueSet {
		t.Fatalf("duplicate keys = %+v", req)
	}
	cases := []struct {
		name, raw, want string
	}{
		{"null payload", `null`, "null payload is not allowed"},
		{"invalid JSON", `{`, "invalid JSON object"},
		{"trailing", `{"args":"cat","continue":true} {}`, "trailing JSON data"},
		{"null ref", `{"args":"cat","ref":null}`, "null is not allowed"},
		{"wrong ref type", `{"args":"cat","ref":123}`, "must be a string"},
		{"null continue", `{"args":"cat","continue":null}`, "null is not allowed"},
		{"wrong continue type", `{"args":"cat","continue":"true"}`, "must be a boolean"},
		{"unknown after peek", `{"args":"cat","ref":"prev","bogus":1}`, "unknown field"},
		{"unknown precedes field error", `{"args":"cat","ref":123,"bogus":1}`, "unknown field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := descriptor(t, "text2img").Build(json.RawMessage(tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
