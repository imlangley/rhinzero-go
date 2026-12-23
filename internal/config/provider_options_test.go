package config

import (
	"testing"
)

// TestProviderOptionEnvDefaultsMatchSource pins the defaults that v1
// rhinImageEdit.js / r2.js apply when a variable is absent or blank. These are
// the values the provider relies on, so a silent default change
// must fail here first.
func TestProviderOptionEnvDefaultsMatchSource(t *testing.T) {
	env := LoadEnv(lookupFrom(nil))
	if env.ThinkingEffort != "" {
		t.Errorf("THINKING_EFFORT default = %q, want empty (v1 sends no effort)", env.ThinkingEffort)
	}
}

// TestThinkingEffortValidation keeps only v1-accepted values; anything else is
// treated as unset so no bogus reasoning_effort is ever sent upstream.
func TestThinkingEffortValidation(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"low", "low"},
		{" HIGH ", "high"},
		{"Medium", "medium"},
		{"", ""},
		{"extreme", ""},
		{"none", ""},
		{"0", ""},
	} {
		env := LoadEnv(lookupFrom(map[string]string{"THINKING_EFFORT": tc.raw}))
		if env.ThinkingEffort != tc.want {
			t.Errorf("THINKING_EFFORT=%q -> %q, want %q", tc.raw, env.ThinkingEffort, tc.want)
		}
	}
}

// TestImageEditOptionEnvParsing pins the seven source option names: each is
// trimmed/lowercased, accepted only from its source set, else the source default.
func TestImageEditOptionEnvParsing(t *testing.T) {
	env := LoadEnv(lookupFrom(map[string]string{
		"IMAGE_EDIT_SIZE":            " 1024X1536 ",
		"IMAGE_EDIT_QUALITY":         "HD",
		"IMAGE_EDIT_BACKGROUND":      " Transparent ",
		"IMAGE_EDIT_DETAIL":          "ORIGINAL",
		"IMAGE_EDIT_CODEC":           " WebP ",
		"IMAGE_EDIT_RESPONSE_FORMAT": "Binary",
		"IMAGE_EDIT_COMPRESSION":     "55",
		"IMAGE_EDIT_MAX_OUTPUT_MB":   "12",
	}))
	if env.ImageEditSize != "1024x1536" || env.ImageEditQuality != "hd" ||
		env.ImageEditBackground != "transparent" || env.ImageEditDetail != "original" ||
		env.ImageEditCodec != "webp" || env.ImageEditResponseFmt != "binary" ||
		env.ImageEditCompression != 55 || env.ImageEditMaxOutputMB != 12 {
		t.Fatalf("image-edit options not parsed: size=%q q=%q bg=%q detail=%q codec=%q fmt=%q comp=%d max=%d",
			env.ImageEditSize, env.ImageEditQuality, env.ImageEditBackground, env.ImageEditDetail,
			env.ImageEditCodec, env.ImageEditResponseFmt, env.ImageEditCompression, env.ImageEditMaxOutputMB)
	}
}

// TestImageEditOptionDefaultsAndRejects: unknown values fall back to the source
// defaults (v1 rhinImageEdit.js:29-59), and IMAGE_EDIT_MAX_OUTPUT_MB clamps to
// the bot cap so a configured value cannot request an unbounded decode.
func TestImageEditOptionDefaultsAndRejects(t *testing.T) {
	env := LoadEnv(lookupFrom(map[string]string{
		"IMAGE_EDIT_SIZE":            "9999x9999",
		"IMAGE_EDIT_QUALITY":         "ultra",
		"IMAGE_EDIT_BACKGROUND":      "rainbow",
		"IMAGE_EDIT_DETAIL":          "max",
		"IMAGE_EDIT_CODEC":           "avif",
		"IMAGE_EDIT_RESPONSE_FORMAT": "xml",
		"IMAGE_EDIT_COMPRESSION":     "garbage",
		"IMAGE_EDIT_MAX_OUTPUT_MB":   "9999",
	}))
	if env.ImageEditSize != "auto" || env.ImageEditQuality != "low" ||
		env.ImageEditBackground != "auto" || env.ImageEditDetail != "low" ||
		env.ImageEditCodec != "png" || env.ImageEditResponseFmt != "json" ||
		env.ImageEditCompression != 80 || env.ImageEditMaxOutputMB != 16 {
		t.Fatalf("defaults wrong: size=%q q=%q bg=%q detail=%q codec=%q fmt=%q comp=%d max=%d",
			env.ImageEditSize, env.ImageEditQuality, env.ImageEditBackground, env.ImageEditDetail,
			env.ImageEditCodec, env.ImageEditResponseFmt, env.ImageEditCompression, env.ImageEditMaxOutputMB)
	}
}
