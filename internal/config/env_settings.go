package config

import "strings"

// EnvSetting is one .env entry as the panel may show it.
type EnvSetting struct {
	Name   string `json:"name"`
	Group  string `json:"group"`
	Hidden bool   `json:"hidden"` // Value is withheld; Set says if there is one
	Set    bool   `json:"set"`
	Value  string `json:"value,omitempty"`
	// Rule is set when the panel may change it.
	Rule *EnvRule `json:"rule,omitempty"`
	// FromFile is what .env says, Own what the panel set, and Waiting is true
	// while a change needs a restart.
	FromFile string `json:"fromFile,omitempty"`
	Own      string `json:"own,omitempty"`
	Waiting  bool   `json:"waiting,omitempty"`
}

// envSettings follows .env.example; group is the heading the panel shows.
// hidden entries hold a key, a password, a number or an address; their value
// never leaves the server.
var envSettings = []struct {
	name, group string
	hidden      bool
}{
	{"ENV_MODE", "Dasar", false},
	{"PORT", "Dasar", false},
	{"WA_PHONE_NUMBER", "Dasar", true},
	{"BOT_OWNER_NUMBERS", "Dasar", true},
	{"TEMP_ROOT", "Dasar", false},
	{"STRICT_PREFLIGHT", "Dasar", false},
	{"GO_MEM_LIMIT", "Dasar", false},
	{"WA_SESSION_ID", "Sesi WhatsApp", false},
	{"ZAPO_SESSION_ID", "Sesi WhatsApp", false},
	{"WA_AUTH_DIR", "Sesi WhatsApp", false},
	{"WA_MAX_RECONNECT", "Sesi WhatsApp", false},
	{"ZAPO_MAX_RECONNECT", "Sesi WhatsApp", false},
	{"WA_PAIRING_MODE", "Penautan WhatsApp", false},
	{"WA_PAIRING_RETRY_MS", "Penautan WhatsApp", false},
	{"WA_PAIRING_RETRY_MAX", "Penautan WhatsApp", false},
	{"WA_QR_PNG_PATH", "Penautan WhatsApp", false},
	{"WA_MARK_ONLINE", "Status dan perangkat WhatsApp", false},
	{"WA_DEVICE_BROWSER", "Status dan perangkat WhatsApp", false},
	{"WA_DEVICE_OS_NAME", "Status dan perangkat WhatsApp", false},
	{"WA_DEVICE_OS_VERSION", "Status dan perangkat WhatsApp", false},
	{"WA_GROUP_META_TTL_MS", "Status dan perangkat WhatsApp", false},
	{"WA_PROCESS_AFTER_MS", "Status dan perangkat WhatsApp", false},
	{"RHIN_API_KEY", "Model AI", true},
	{"RHIN_API_BASE_URL", "Model AI", true},
	{"AI_MODEL", "Model AI", false},
	{"FAST_MODEL", "Model AI", false},
	{"FALLBACK_MODEL", "Model AI", false},
	{"VISION_MODEL", "Model AI", false},
	{"STT_MODEL", "Model AI", false},
	{"IMAGE_EDIT_MODEL", "Model AI", false},
	{"SEARCH_MODEL", "Model AI", false},
	{"SEARCH_FALLBACK_MODEL", "Model AI", false},
	{"PERSON_SEARCH_MODEL", "Model AI", false},
	{"THINKING_EFFORT", "Model AI", false},
	{"WEB_FETCH_MODEL", "Model AI", false},
	{"WEB_FETCH_URLS_MAX", "Model AI", false},
	{"WEB_FETCH_CONTEXT_CHAR_BUDGET", "Model AI", false},
	{"IMAGE_EDIT_SIZE", "Buat dan edit gambar", false},
	{"IMAGE_EDIT_QUALITY", "Buat dan edit gambar", false},
	{"IMAGE_EDIT_BACKGROUND", "Buat dan edit gambar", false},
	{"IMAGE_EDIT_DETAIL", "Buat dan edit gambar", false},
	{"IMAGE_EDIT_CODEC", "Buat dan edit gambar", false},
	{"IMAGE_EDIT_COMPRESSION", "Buat dan edit gambar", false},
	{"IMAGE_EDIT_RESPONSE_FORMAT", "Buat dan edit gambar", false},
	{"IMAGE_EDIT_MAX_OUTPUT_MB", "Buat dan edit gambar", false},
	{"AI_INPUT_MAX_CHARS", "Batas AI", false},
	{"PEL_ENABLED", "Batas AI", false},
	{"AI_MAX_TOKENS", "Batas AI", false},
	{"AI_MAX_TOOL_ROUNDS", "Batas AI", false},
	{"AI_TURN_BUDGET_MS", "Batas AI", false},
	{"PEL_MAX_SEARCH", "Batas AI", false},
	{"PEL_MAX_FETCH", "Batas AI", false},
	{"AI_TOOL_RESULT_CHAR_BUDGET", "Batas AI", false},
	{"RHINAPI_BASE_URL", "RhinAPI", true},
	{"RHINAPI_API_KEY", "RhinAPI", true},
	{"TENOR_API_KEY", "Kunci layanan", true},
	{"YTDLP_CONCURRENCY", "Unduhan", false},
	{"YTDLP_MAX_QUEUE", "Unduhan", false},
	{"YTDLP_PRIVATE_PRIORITY", "Unduhan", false},
	{"GALLERY_DL_CONCURRENCY", "Unduhan", false},
	{"GALLERY_DL_MAX_QUEUE", "Unduhan", false},
	{"YTDLP_CONCURRENT_FRAGMENTS", "Unduhan", false},
	{"YTDLP_JS_RUNTIME", "Unduhan", false},
	{"YTDLP_REMOTE_COMPONENTS", "Unduhan", false},
	{"YTDLP_YOUTUBE_CLIENT", "Unduhan", false},
	{"GALLERY_DL_BINARY", "Unduhan", false},
	{"YTDLP_COOKIES", "Unduhan", false},
	{"GALLERY_DL_COOKIES", "Unduhan", false},
	{"DOWNLOADER_PROXY", "Unduhan", true},
	{"YTDLP_AUTO_UPDATE", "Unduhan", false},
	{"YTDLP_AUTO_UPDATE_HOURS", "Unduhan", false},
	{"YTDLP_AUTO_UPDATE_INITIAL_SECONDS", "Unduhan", false},
	{"GALLERY_DL_AUTO_UPDATE", "Unduhan", false},
	{"GALLERY_DL_AUTO_UPDATE_HOURS", "Unduhan", false},
	{"GALLERY_DL_AUTO_UPDATE_INITIAL_SECONDS", "Unduhan", false},
	{"RHIN_TOOL_BIN_DIR", "Unduhan", false},
	{"FFMPEG_BINARY", "Program dan berkas lokal", false},
	{"FFPROBE_BINARY", "Program dan berkas lokal", false},
	{"CWEBP_BINARY", "Program dan berkas lokal", false},
	{"RHINZERO_IOS_FONT", "Program dan berkas lokal", false},
	{"RHINZERO_MEME_FONT", "Program dan berkas lokal", false},
	{"RHINZERO_MENU_THUMBNAIL", "Program dan berkas lokal", false},
	{"RHINZERO_BATCH_STYLE", "Program dan berkas lokal", false},
	{"LOG_LEVEL", "Log dan pemeriksaan awal", false},
	{"DIAGNOSTIC_RECORDING", "Log dan pemeriksaan awal", false},
	{"HEALTH_READINESS_CACHE_MS", "Log dan pemeriksaan awal", false},
	{"PANEL_ENABLED", "Panel web", false},
	{"PANEL_PORT", "Panel web", false},
	{"PANEL_HOST", "Panel web", true},
	{"PANEL_PASSWORD", "Panel web", true},
	{"PANEL_ALLOWED_USERS", "Panel web", true},
}

// DescribeEnv lists every setting with its current value.
func DescribeEnv(lookup func(string) (string, bool)) []EnvSetting {
	out := make([]EnvSetting, 0, len(envSettings))
	for _, e := range envSettings {
		value, _ := lookup(e.name)
		value = strings.TrimSpace(value)
		s := EnvSetting{Name: e.name, Group: e.group, Hidden: e.hidden, Set: value != ""}
		if !e.hidden {
			s.Value = value
		}
		out = append(out, s)
	}
	return out
}
