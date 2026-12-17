package actions

// W5 — the compatible-composition contract on the action descriptors.
//
// A consumer advertises an optional "ref" field and the artifact kinds it can
// consume; Build accepts a ref-only call (payload resolved later by the trusted
// bridge) and rejects a malformed or non-token ref so no URL/path can be
// smuggled through it.

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func TestW5RefBuildResolvesPayloadLater(t *testing.T) {
	req := mustBuild(t, "ytdlp", `{"ref":"item:2","type":"mp3"}`)
	if req.Command != "ytmp3" {
		t.Fatalf("command = %q, want ytmp3 (type still selects the route)", req.Command)
	}
	if req.RawArgs != "" {
		t.Fatalf("raw args = %q, want empty (bridge fills from the resolved ref)", req.RawArgs)
	}
	if req.Ref != "item:2" {
		t.Fatalf("ref = %q", req.Ref)
	}
	if !slices.Contains(req.RefConsumes, "url") {
		t.Fatalf("consumes = %v, want url", req.RefConsumes)
	}
	if !slices.Contains(req.Produces, "url") {
		t.Fatalf("produces = %v, want url", req.Produces)
	}
}

func TestW5RefBuildTextConsumer(t *testing.T) {
	req := mustBuild(t, "textdoc", `{"ref":"quote"}`)
	if req.Ref != "quote" || req.RawArgs != "" {
		t.Fatalf("textdoc ref = %+v", req)
	}
	if !slices.Contains(req.RefConsumes, "text") {
		t.Fatalf("consumes = %v, want text", req.RefConsumes)
	}
}

func TestW5ResolvedPayloadKeepsMapperFields(t *testing.T) {
	req := mustBuild(t, "remind", `{"action":"add","duration":"10 menit","ref":"prev"}`)
	resolved, err := ResolvePayload(req, "panggil ibu")
	if err != nil || resolved.RawArgs != "add 10 menit|panggil ibu" {
		t.Fatalf("remind=%+v err=%v", resolved, err)
	}
	req = mustBuild(t, "voice", `{"ref":"prev"}`)
	resolved, err = ResolvePayload(req, "hasil analisis")
	if err != nil || resolved.Message != "hasil analisis" || resolved.RawArgs != "hasil analisis" {
		t.Fatalf("voice=%+v err=%v", resolved, err)
	}
	req = mustBuild(t, "ytdlp", `{"type":"mp3","ref":"prev"}`)
	resolved, err = ResolvePayload(req, "https://example.com/video")
	if err != nil || resolved.Command != "ytmp3" || resolved.URL == "" {
		t.Fatalf("URL=%+v err=%v", resolved, err)
	}
	for _, raw := range []string{`{"args":"cat","continue":"true"}`, `{"args":"cat","continue":1}`} {
		if _, err := descriptor(t, "text2img").Build(json.RawMessage(raw)); err == nil {
			t.Fatal("nonboolean continuation accepted")
		}
	}
}

func TestW5ResolvedPayloadClampsToConsumerField(t *testing.T) {
	req := mustBuild(t, "lyrics", `{"ref":"prev"}`)
	resolved, err := ResolvePayload(req, strings.Repeat("x", 500))
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal(resolved.Config, &config); err != nil {
		t.Fatal(err)
	}
	if got := len([]rune(config["query"].(string))); got != 300 {
		t.Fatalf("resolved query runes=%d, want consumer limit 300", got)
	}
}

// TestW5RefMediaConsumerKeepsPayload: a media consumer takes the produced bytes
// through ref but still needs its own arguments (convert target, edit prompt),
// so Build must not relax or drop them.
func TestW5RefMediaConsumerKeepsPayload(t *testing.T) {
	req := mustBuild(t, "convert_media", `{"to":"mp3","ref":"prev"}`)
	if req.Command != "tomp3" || req.Ref != "prev" {
		t.Fatalf("convert_media ref = %+v", req)
	}
	if !slices.Contains(req.RefConsumes, "audio") || !slices.Contains(req.RefConsumes, "image") {
		t.Fatalf("convert_media consumes = %v", req.RefConsumes)
	}
	req = mustBuild(t, "imageedit", `{"prompt":"make anime","ref":"prev"}`)
	if req.RawArgs != "make anime" || req.Ref != "prev" {
		t.Fatalf("imageedit ref = %+v", req)
	}
	// The consumer's own required field is still enforced.
	if _, err := descriptor(t, "convert_media").Build(json.RawMessage(`{"ref":"prev"}`)); err == nil {
		t.Fatal("convert_media accepted a ref without its target")
	}
}

func TestW5RefRejectsMalformed(t *testing.T) {
	for _, raw := range []string{
		`{"ref":"http://evil.example/x"}`, // a URL is not a reference token
		`{"ref":"item:0"}`,
		`{"ref":"item:abc"}`,
		`{"ref":"item:9"}`,
		`{"ref":"artifact:"}`,
		`{"ref":"nonsense"}`,
	} {
		if _, err := descriptor(t, "ytdlp").Build(json.RawMessage(raw)); err == nil {
			t.Errorf("ytdlp accepted malformed ref %s", raw)
		}
	}
}

func TestW5RefEligibilityURLOrRef(t *testing.T) {
	d := descriptor(t, "ytdlp")
	if d.Eligible(ai.ToolContext{}) {
		t.Fatal("ytdlp offered with neither URL nor result ref")
	}
	if !d.Eligible(ai.ToolContext{HasURL: true}) {
		t.Fatal("ytdlp not offered with a trusted URL")
	}
	if !d.Eligible(ai.ToolContext{HasResultRef: true}) {
		t.Fatal("ytdlp not offered with a durable result ref")
	}
}

func TestW5RefSchemaAdvertisedButNotOnMenu(t *testing.T) {
	for _, source := range []string{"yt", "ytdlp", "ssweb", "text2img", "textdoc", "sticker", "transcribe", "convert_media"} {
		var schema struct {
			Properties map[string]struct {
				Type string `json:"type"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(descriptor(t, source).Parameters, &schema); err != nil {
			t.Fatalf("%s schema: %v", source, err)
		}
		if schema.Properties["ref"].Type != "string" {
			t.Errorf("%s missing string ref property: %+v", source, schema.Properties)
		}
	}
	// The fixed no-arg menu keeps its exact single-property schema.
	var menu struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(descriptor(t, "menu").Parameters, &menu); err != nil {
		t.Fatalf("menu schema: %v", err)
	}
	if _, ok := menu.Properties["ref"]; ok {
		t.Fatal("menu gained a ref field")
	}
}

// TestW5RefManifestReconciled keeps the catalog size and the inventory-only
// boundary intact: composition adds a field, never a descriptor or a hidden
// offered tool.
func TestW5RefManifestReconciled(t *testing.T) {
	if len(All()) != 73+len(rhinapiExpectedCommands) {
		t.Fatalf("manifest = %d, want 73 legacy + %d approved RhinAPI actions", len(All()), len(rhinapiExpectedCommands))
	}
	notOffered := 0
	for _, d := range All() {
		if d.NotOffered {
			notOffered++
		}
	}
	if notOffered != 8 {
		t.Fatalf("inventory-only = %d, want 8", notOffered)
	}
}
