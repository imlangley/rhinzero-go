package actions

import (
	"encoding/json"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func TestPackAndBurikActions(t *testing.T) {
	byName := map[string]Descriptor{}
	for _, d := range All() {
		byName[d.Source] = d
	}
	if _, ok := byName["rhinapi_media_compress_video"]; ok {
		t.Error("compress_video has no provider and must not be offered to the AI")
	}
	for _, tc := range []struct{ source, in, command, args string }{
		{"pack", `{"op":"list"}`, "pack", "list"},
		{"pack", `{"op":"send","number":"2"}`, "pack", "send 2"},
		{"burik", `{}`, "burik", ""},
		{"burik", `{"effect":"blur"}`, "blur", ""},
	} {
		req, err := byName[tc.source].Build(json.RawMessage(tc.in))
		if err != nil || req.Command != tc.command || req.RawArgs != tc.args {
			t.Errorf("%s %s = %q %q %v, want %q %q", tc.source, tc.in, req.Command, req.RawArgs, err, tc.command, tc.args)
		}
	}
	for _, bad := range []string{`{"op":"send"}`, `{"op":"send","number":"0"}`, `{"op":"send","number":"2 x"}`} {
		if _, err := byName["pack"].Build(json.RawMessage(bad)); err == nil {
			t.Errorf("pack %s accepted", bad)
		}
	}
	burik := byName["burik"]
	for kind, want := range map[string]bool{"image": true, "sticker": true, "video": true, "audio": true, "document": false, "": false} {
		if got := burik.Eligible(ai.ToolContext{MediaKind: kind}); got != want {
			t.Errorf("burik eligible for %q = %v, want %v", kind, got, want)
		}
	}
}
