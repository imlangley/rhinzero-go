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

// envSettings follows .env.example. hidden entries hold a key, a password, a
// number or an address; their value never leaves the server.
var envSettings = []struct {
	name, group string
	hidden      bool
}{
	{"ENV_MODE", "Runtime", false},
	{"PORT", "Runtime", false},
	{"WA_PHONE_NUMBER", "Runtime", true},
	{"BOT_OWNER_NUMBERS", "Runtime", true},
	{"TEMP_ROOT", "Runtime", false},
	{"STRICT_PREFLIGHT", "Runtime", false},
	{"GO_MEM_LIMIT", "Runtime", false},
	{"WA_SESSION_ID", "WhatsApp session", false},
	{"ZAPO_SESSION_ID", "WhatsApp session", false},
	{"WA_AUTH_DIR", "WhatsApp session", false},
	{"WA_MAX_RECONNECT", "WhatsApp session", false},
	{"ZAPO_MAX_RECONNECT", "WhatsApp session", false},
	{"WA_PAIRING_MODE", "WhatsApp pairing", false},
	{"WA_PAIRING_RETRY_MS", "WhatsApp pairing", false},
	{"WA_PAIRING_RETRY_MAX", "WhatsApp pairing", false},
	{"WA_QR_PNG_PATH", "WhatsApp pairing", false},
	{"WA_MARK_ONLINE", "WhatsApp presence & device", false},
	{"WA_DEVICE_BROWSER", "WhatsApp presence & device", false},
	{"WA_DEVICE_OS_NAME", "WhatsApp presence & device", false},
	{"WA_DEVICE_OS_VERSION", "WhatsApp presence & device", false},
	{"WA_GROUP_META_TTL_MS", "WhatsApp presence & device", false},
	{"WA_PROCESS_AFTER_MS", "WhatsApp presence & device", false},
	{"RHIN_API_KEY", "AI models", true},
	{"RHIN_API_BASE_URL", "AI models", true},
	{"AI_MODEL", "AI models", false},
	{"FAST_MODEL", "AI models", false},
	{"FALLBACK_MODEL", "AI models", false},
	{"VISION_MODEL", "AI models", false},
	{"IMAGE_EDIT_MODEL", "AI models", false},
	{"SEARCH_MODEL", "AI models", false},
	{"SEARCH_FALLBACK_MODEL", "AI models", false},
	{"PERSON_SEARCH_MODEL", "AI models", false},
	{"THINKING_EFFORT", "AI models", false},
	{"WEB_FETCH_MODEL", "AI models", false},
	{"WEB_FETCH_URLS_MAX", "AI models", false},
	{"WEB_FETCH_CONTEXT_CHAR_BUDGET", "AI models", false},
	{"IMAGE_EDIT_SIZE", "Image generation and editing", false},
	{"IMAGE_EDIT_QUALITY", "Image generation and editing", false},
	{"IMAGE_EDIT_BACKGROUND", "Image generation and editing", false},
	{"IMAGE_EDIT_DETAIL", "Image generation and editing", false},
	{"IMAGE_EDIT_CODEC", "Image generation and editing", false},
	{"IMAGE_EDIT_COMPRESSION", "Image generation and editing", false},
	{"IMAGE_EDIT_RESPONSE_FORMAT", "Image generation and editing", false},
	{"IMAGE_EDIT_MAX_OUTPUT_MB", "Image generation and editing", false},
	{"AI_INPUT_MAX_CHARS", "AI budgets", false},
	{"PEL_ENABLED", "AI budgets", false},
	{"AI_MAX_TOKENS", "AI budgets", false},
	{"AI_MAX_TOOL_ROUNDS", "AI budgets", false},
	{"AI_TURN_BUDGET_MS", "AI budgets", false},
	{"PEL_MAX_SEARCH", "AI budgets", false},
	{"PEL_MAX_FETCH", "AI budgets", false},
	{"AI_TOOL_RESULT_CHAR_BUDGET", "AI budgets", false},
	{"RHINAPI_BASE_URL", "RhinAPI capability gateway", true},
	{"RHINAPI_API_KEY", "RhinAPI capability gateway", true},
	{"XTERM_API_KEY", "Provider keys", true},
	{"XTERM_API_URL", "Provider keys", true},
	{"TENOR_API_KEY", "Provider keys", true},
	{"YTDLP_CONCURRENCY", "Downloaders", false},
	{"YTDLP_MAX_QUEUE", "Downloaders", false},
	{"YTDLP_PRIVATE_PRIORITY", "Downloaders", false},
	{"GALLERY_DL_CONCURRENCY", "Downloaders", false},
	{"GALLERY_DL_MAX_QUEUE", "Downloaders", false},
	{"YTDLP_CONCURRENT_FRAGMENTS", "Downloaders", false},
	{"YTDLP_JS_RUNTIME", "Downloaders", false},
	{"YTDLP_REMOTE_COMPONENTS", "Downloaders", false},
	{"YTDLP_YOUTUBE_CLIENT", "Downloaders", false},
	{"GALLERY_DL_BINARY", "Downloaders", false},
	{"YTDLP_COOKIES", "Downloaders", false},
	{"GALLERY_DL_COOKIES", "Downloaders", false},
	{"DOWNLOADER_PROXY", "Downloaders", true},
	{"YTDLP_AUTO_UPDATE", "Downloaders", false},
	{"YTDLP_AUTO_UPDATE_HOURS", "Downloaders", false},
	{"YTDLP_AUTO_UPDATE_INITIAL_SECONDS", "Downloaders", false},
	{"GALLERY_DL_AUTO_UPDATE", "Downloaders", false},
	{"GALLERY_DL_AUTO_UPDATE_HOURS", "Downloaders", false},
	{"GALLERY_DL_AUTO_UPDATE_INITIAL_SECONDS", "Downloaders", false},
	{"RHIN_TOOL_BIN_DIR", "Downloaders", false},
	{"FFMPEG_BINARY", "Local tools & assets", false},
	{"FFPROBE_BINARY", "Local tools & assets", false},
	{"CWEBP_BINARY", "Local tools & assets", false},
	{"RHINZERO_IOS_FONT", "Local tools & assets", false},
	{"RHINZERO_MEME_FONT", "Local tools & assets", false},
	{"RHINZERO_MENU_THUMBNAIL", "Local tools & assets", false},
	{"RHINZERO_BATCH_STYLE", "Local tools & assets", false},
	{"LOG_LEVEL", "Observability & preflight", false},
	{"DIAGNOSTIC_RECORDING", "Observability & preflight", false},
	{"HEALTH_READINESS_CACHE_MS", "Observability & preflight", false},
	{"PANEL_ENABLED", "Web panel", false},
	{"PANEL_PORT", "Web panel", false},
	{"PANEL_HOST", "Web panel", true},
	{"PANEL_PASSWORD", "Web panel", true},
	{"PANEL_ALLOWED_USERS", "Web panel", true},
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
