package actions

import (
	"encoding/json"
	"strings"
	"testing"
)

// One tool covers every still-image source; the old per-source tools are gone.
func TestOneImageSearchAction(t *testing.T) {
	byName := map[string]Descriptor{}
	for _, d := range All() {
		byName[d.Source] = d
	}
	for _, old := range []string{"pinterest", "googleimage", "safebooru", "danbooru", "waifu", "neko", "openimg", "pixiv", "rhinapi_carigambar"} {
		if _, ok := byName[old]; ok {
			t.Errorf("%s duplicates image_search", old)
		}
	}
	d, ok := byName["image_search"]
	if !ok {
		t.Fatal("image_search is missing")
	}
	sources := []string{"pinterest", "google", "bing", "openverse", "wikimedia", "wallpaper", "safebooru", "danbooru", "pixiv", "yande", "konachan", "waifu", "neko"}
	for _, source := range sources {
		if !strings.Contains(d.Description, source) {
			t.Errorf("the model is not told what %q is for", source)
		}
		req, err := d.Build(json.RawMessage(`{"source":"` + source + `","query":"blue sky"}`))
		command, args := "carigambar", "-"+source+" blue sky"
		if source == "neko" {
			command, args = "neko", "blue sky"
		}
		if source == "waifu" { // random only: RhinAPI refuses tags
			args = "-waifu"
		}
		if err != nil || req.Command != command || req.RawArgs != args {
			t.Errorf("%s = %q %q %v, want %q %q", source, req.Command, req.RawArgs, err, command, args)
		}
	}
	for _, purpose := range []string{"ideas, memes", "safe fanart", "openly licensed", "anime wallpapers"} {
		if !strings.Contains(d.Description, purpose) {
			t.Errorf("description lost the purpose %q", purpose)
		}
	}
	for _, random := range []string{"waifu", "neko"} {
		if _, err := d.Build(json.RawMessage(`{"source":"` + random + `"}`)); err != nil {
			t.Errorf("%s needs no query: %v", random, err)
		}
	}
	for _, bad := range []string{`{"source":"google"}`, `{"query":"x"}`, `{"source":"nope","query":"x"}`, `{"source":"google","query":"x --confirm"}`} {
		if _, err := d.Build(json.RawMessage(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
