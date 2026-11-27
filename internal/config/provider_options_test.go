package config

import (
	"reflect"
	"strings"
	"testing"
)

// TestProviderOptionEnvDefaultsMatchSource pins the defaults that v1
// rhinImageEdit.js / r2.js apply when a variable is absent or blank. These are
// the values the provider and R2 consumers rely on, so a silent default change
// must fail here first.
func TestProviderOptionEnvDefaultsMatchSource(t *testing.T) {
	env := LoadEnv(lookupFrom(nil))
	if env.ThinkingEffort != "" {
		t.Errorf("THINKING_EFFORT default = %q, want empty (v1 sends no effort)", env.ThinkingEffort)
	}
	if env.R2Enabled {
		t.Error("R2_ENABLED must default off")
	}
	if env.R2Bucket != "rhinzero" {
		t.Errorf("R2_BUCKET default = %q, want rhinzero (r2.js:7)", env.R2Bucket)
	}
	if env.R2PublicBaseURL != "" {
		t.Errorf("R2_PUBLIC_BASE_URL default = %q, want empty (public URL only when configured)", env.R2PublicBaseURL)
	}
	if env.R2SignedURLTTL != 3600 {
		t.Errorf("R2_SIGNED_URL_TTL_SECONDS default = %d, want 3600 (r2.js:9)", env.R2SignedURLTTL)
	}
	if env.R2MaxUploadMB != 16 {
		t.Errorf("R2_MAX_UPLOAD_MB default = %d, want 16 (bot-RAM cap)", env.R2MaxUploadMB)
	}
	if env.R2PublicStickers {
		t.Error("R2_PUBLIC_STICKERS must default off (privacy opt-in)")
	}
	if env.R2AccountID != "" || env.R2AccessKeyID != "" || env.R2SecretAccessKey != "" {
		t.Error("R2 credentials must default empty")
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
func TestR2EnvParsing(t *testing.T) {
	env := LoadEnv(lookupFrom(map[string]string{
		"R2_ENABLED":                "true",
		"R2_ACCOUNT_ID":             "  0123456789abcdef0123456789abcdef  ",
		"R2_ACCESS_KEY_ID":          "  ak  ",
		"R2_SECRET_ACCESS_KEY":      "  sk  ",
		"R2_BUCKET":                 "  custom-bucket  ",
		"R2_PUBLIC_BASE_URL":        "  https://cdn.example.test/  ",
		"R2_SIGNED_URL_TTL_SECONDS": " 900 ",
		"R2_MAX_UPLOAD_MB":          "24",
		"R2_PUBLIC_STICKERS":        "true",
	}))
	// Compare field by field: never dump the whole Env, which carries the secret.
	if !env.R2Enabled {
		t.Error("R2Enabled not parsed")
	}
	if env.R2AccountID != "0123456789abcdef0123456789abcdef" {
		t.Errorf("R2AccountID = %q", env.R2AccountID)
	}
	if env.R2AccessKeyID != "ak" {
		t.Errorf("R2AccessKeyID = %q", env.R2AccessKeyID)
	}
	if env.R2SecretAccessKey != "sk" {
		t.Error("R2SecretAccessKey mismatch (value redacted)")
	}
	if env.R2Bucket != "custom-bucket" {
		t.Errorf("R2Bucket = %q", env.R2Bucket)
	}
	if env.R2PublicBaseURL != "https://cdn.example.test" {
		t.Errorf("R2PublicBaseURL = %q", env.R2PublicBaseURL)
	}
	if env.R2SignedURLTTL != 900 || env.R2MaxUploadMB != 24 || !env.R2PublicStickers {
		t.Errorf("numeric/bool R2 fields not parsed: ttl=%d maxMB=%d public=%v",
			env.R2SignedURLTTL, env.R2MaxUploadMB, env.R2PublicStickers)
	}
}

// TestR2MaxUploadClampedToBotRAMCap: an operator value above the hard cap must
// be clamped, so a configured number can never force an oversized allocation.
func TestR2MaxUploadClampedToBotRAMCap(t *testing.T) {
	env := LoadEnv(lookupFrom(map[string]string{"R2_MAX_UPLOAD_MB": "512"}))
	if env.R2MaxUploadMB != 32 {
		t.Fatalf("R2_MAX_UPLOAD_MB=512 -> %d, want clamped 32", env.R2MaxUploadMB)
	}
}

// TestR2InvalidNumbersFallBack: garbage is the default; an out-of-range number
// clamps to its bound rather than becoming 0 (no uploads / instant expiry).
func TestR2InvalidNumbersFallBack(t *testing.T) {
	for _, raw := range []string{"abc", ""} {
		env := LoadEnv(lookupFrom(map[string]string{
			"R2_SIGNED_URL_TTL_SECONDS": raw,
			"R2_MAX_UPLOAD_MB":          raw,
		}))
		if env.R2SignedURLTTL != 3600 {
			t.Errorf("R2_SIGNED_URL_TTL_SECONDS=%q -> %d, want default 3600", raw, env.R2SignedURLTTL)
		}
		if env.R2MaxUploadMB != 16 {
			t.Errorf("R2_MAX_UPLOAD_MB=%q -> %d, want default 16", raw, env.R2MaxUploadMB)
		}
	}
	for _, raw := range []string{"0", "-5"} {
		env := LoadEnv(lookupFrom(map[string]string{"R2_MAX_UPLOAD_MB": raw}))
		if env.R2MaxUploadMB != 1 {
			t.Errorf("R2_MAX_UPLOAD_MB=%q -> %d, want clamped min 1", raw, env.R2MaxUploadMB)
		}
	}
}

// TestR2BackupEnabledIsNotModeled documents the deliberate omission: v1's
// R2_BACKUP_ENABLED only ever gated a full live-data tarball upload, which this
// bot does not perform, so setting it must not enable anything here.
func TestR2BackupEnabledIsNotModeled(t *testing.T) {
	env := LoadEnv(lookupFrom(map[string]string{"R2_BACKUP_ENABLED": "true"}))
	if env.R2Enabled {
		t.Fatal("R2_BACKUP_ENABLED must not enable R2 uploads")
	}
	// Guard against a future field re-appearing without a backing consumer: the
	// typed Env must expose no backup toggle at all.
	typ := reflect.TypeOf(env)
	for i := 0; i < typ.NumField(); i++ {
		if name := typ.Field(i).Name; strings.Contains(name, "Backup") {
			t.Fatalf("Env gained field %q; R2_BACKUP_ENABLED has no safe consumer", name)
		}
	}
}
