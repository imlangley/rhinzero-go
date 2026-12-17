package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Env is the typed, validated view of process environment variables covering
// all runtime subsystems. Build it via LoadEnv; tests pass a custom lookup so
// no global state is touched.
type Env struct {
	// Runtime
	Mode            string   // ENV_MODE: development|production
	Port            int      // PORT (default 8080)
	WAPhoneNumber   string   // WA_PHONE_NUMBER (digits only, enables pairing code)
	BotOwnerNumbers []string // BOT_OWNER_NUMBERS (comma-separated)
	TempRoot        string   // TEMP_ROOT (default: OS tmpdir)
	StrictPreflight bool     // STRICT_PREFLIGHT
	GOMemLimit      string   // GO_MEM_LIMIT (Go runtime GOMEMLIMIT format, e.g. "512MiB")

	// WhatsApp session
	SessionID         string        // WA_SESSION_ID fallback ZAPO_SESSION_ID (default "default")
	AuthDir           string        // WA_AUTH_DIR (default ".auth")
	MaxReconnect      int           // WA_MAX_RECONNECT fallback ZAPO_MAX_RECONNECT (default 10)
	PairingMode       string        // WA_PAIRING_MODE normalized to "code"|"qr"
	PairingRetry      time.Duration // WA_PAIRING_RETRY_MS (default 90s)
	PairingRetryMax   int           // WA_PAIRING_RETRY_MAX (default 8)
	QRPNGPath         string        // WA_QR_PNG_PATH (default ".auth/wa-qr.png")
	MarkOnline        bool          // WA_MARK_ONLINE (default true)
	DeviceBrowser     string        // WA_DEVICE_BROWSER
	DeviceOSName      string        // WA_DEVICE_OS_NAME
	DeviceOSVersion   string        // WA_DEVICE_OS_VERSION
	MediaFetchTimeout time.Duration // WA_MEDIA_FETCH_TIMEOUT_MS (default 90s)
	GroupMetaTTL      time.Duration // WA_GROUP_META_TTL_MS (default 5m)
	// WA_PROCESS_AFTER_MS drops inbound events older than this epoch-ms cutoff;
	// 0 (unset) disables the filter and keeps default behaviour.
	ProcessAfterMS int64

	// AI
	APIKey                string // RHIN_API_KEY
	APIBaseURL            string // RHIN_API_BASE_URL
	Model                 string // AI_MODEL (turn model)
	FastModel             string // FAST_MODEL (PEL post-tool rounds)
	FallbackModel         string // FALLBACK_MODEL
	VisionModel           string // VISION_MODEL
	ImageEditModel        string // IMAGE_EDIT_MODEL
	SearchModel           string // SEARCH_MODEL
	SearchFallbackModel   string // SEARCH_FALLBACK_MODEL (optional v1 search backend override)
	PersonSearchModel     string // PERSON_SEARCH_MODEL (optional v1 public-person search backend override)
	WebFetchModel         string // WEB_FETCH_MODEL
	FetchURLsMax          int    // WEB_FETCH_URLS_MAX (default 5, clamped 1-8)
	WebFetchContextBudget int    // WEB_FETCH_CONTEXT_CHAR_BUDGET (default 16000, clamped 2000-40000)
	AIInputMaxChars       int    // AI_INPUT_MAX_CHARS (default 4000 UTF-16 units, minimum 500)
	PELEnabled            bool   // PEL_ENABLED (default true)

	MaxTokens        int           // AI_MAX_TOKENS (default 4096)
	MaxToolRounds    int           // AI_MAX_TOOL_ROUNDS (default 24)
	TurnBudget       time.Duration // AI_TURN_BUDGET_MS (default 150s, 0 disables)
	PELMaxSearch     int           // PEL_MAX_SEARCH (default 5)
	PELMaxFetch      int           // PEL_MAX_FETCH (default 6)
	ToolResultBudget int           // AI_TOOL_RESULT_CHAR_BUDGET (default 12000)

	// v1 chatClient.js:394-397. Only "low"|"medium"|"high" reach a reasoning
	// model as reasoning_effort; anything else is dropped to none.
	ThinkingEffort string // THINKING_EFFORT

	// Image generation/editing options (v1 rhinImageEdit.js:29-60). Each enum is
	// validated against the source's allowed set and falls back to its source
	// default; these are the ONLY fields the /images/generations body consumes.
	ImageEditSize        string // IMAGE_EDIT_SIZE (default "auto")
	ImageEditQuality     string // IMAGE_EDIT_QUALITY (default "low")
	ImageEditBackground  string // IMAGE_EDIT_BACKGROUND (default "auto")
	ImageEditDetail      string // IMAGE_EDIT_DETAIL (default "low")
	ImageEditCodec       string // IMAGE_EDIT_CODEC (default "png")
	ImageEditResponseFmt string // IMAGE_EDIT_RESPONSE_FORMAT (default "json")
	ImageEditCompression int    // IMAGE_EDIT_COMPRESSION (default 80, clamped 0-100)
	ImageEditMaxOutputMB int    // IMAGE_EDIT_MAX_OUTPUT_MB (default 15, clamped <=16)

	// Storage (Cloudflare R2; v1 toolkit/storage/r2.js). Uploads stay off until
	// R2_ENABLED is true and every credential below is present; R2_BACKUP_ENABLED
	// is intentionally NOT modeled (no automatic live-data backup consumer).
	R2Enabled         bool   // R2_ENABLED
	R2AccountID       string // R2_ACCOUNT_ID
	R2AccessKeyID     string // R2_ACCESS_KEY_ID
	R2SecretAccessKey string // R2_SECRET_ACCESS_KEY
	R2Bucket          string // R2_BUCKET (default "rhinzero")
	R2PublicBaseURL   string // R2_PUBLIC_BASE_URL (no default: public URL only when set)
	R2SignedURLTTL    int    // R2_SIGNED_URL_TTL_SECONDS (default 3600)
	R2MaxUploadMB     int    // R2_MAX_UPLOAD_MB (default 16, hard cap 32 for bot RAM)
	R2PublicStickers  bool   // R2_PUBLIC_STICKERS (opt-in public sticker visibility)

	// Downloaders
	YTDLPConcurrency     int    // YTDLP_CONCURRENCY (default 2)
	YTDLPMaxQueue        int    // YTDLP_MAX_QUEUE (default 50)
	YTDLPPriority        bool   // YTDLP_PRIVATE_PRIORITY (only "1" enables)
	GalleryDLConcurrency int    // GALLERY_DL_CONCURRENCY (default 3)
	GalleryDLMaxQueue    int    // GALLERY_DL_MAX_QUEUE (default 50)
	GalleryDLBinary      string // GALLERY_DL_BINARY
	DownloaderProxy      string // DOWNLOADER_PROXY
	YTDLPCookies         string // YTDLP_COOKIES
	GalleryDLCookies     string // GALLERY_DL_COOKIES

	// Tool auto-update (v1 yt-dlp / gallery-dl binary refresh).
	YTDLPAutoUpdate                   bool   // YTDLP_AUTO_UPDATE (default true; only the exact value "false" disables)
	YTDLPAutoUpdateHours              int    // YTDLP_AUTO_UPDATE_HOURS (default 24)
	YTDLPAutoUpdateInitialSeconds     int    // YTDLP_AUTO_UPDATE_INITIAL_SECONDS (default 120)
	GalleryDLAutoUpdate               bool   // GALLERY_DL_AUTO_UPDATE (default true; only the exact value "false" disables)
	GalleryDLAutoUpdateHours          int    // GALLERY_DL_AUTO_UPDATE_HOURS (default 24)
	GalleryDLAutoUpdateInitialSeconds int    // GALLERY_DL_AUTO_UPDATE_INITIAL_SECONDS (default 180)
	ToolBinDir                        string // RHIN_TOOL_BIN_DIR (default /opt/rhinzero-go/.bin)

	// RhinAPI gateway (separate service; independent from RhinAI chat API).
	// Empty base means unconfigured; no fallback to other provider env names.
	RhinAPIBaseURL string // RHINAPI_BASE_URL
	RhinAPIAPIKey  string // RHINAPI_API_KEY

	// Keys
	XTermAPIKey       string // XTERM_API_KEY / TERMAI_API_KEY
	XTermAPIURL       string // XTERM_API_URL / TERMAI_API_URL
	TermauCDNKey      string // TERMAI_CDN_KEY
	TenorAPIKey       string // TENOR_API_KEY
	PixivRefreshToken string // PIXIV_REFRESH_TOKEN

	// Observability
	LogLevel                string        // LOG_LEVEL: debug|info|warn|error (default info)
	PanelRedaction          string        // PANEL_REDACTION: off|full (default off)
	HealthReadinessCacheTTL time.Duration // HEALTH_READINESS_CACHE_MS (default 30s)

	// DiagnosticRecording opts into the private bot-interaction transcript
	// (DIAGNOSTIC_RECORDING, default false). It records only interactions with
	// the bot, never unrelated group chatter, and never changes runtime outcomes.
	DiagnosticRecording bool
}

// LoadEnv reads the typed env contract using lookup for variable access so
// tests stay hermetic. Apply dotenv first if you want file values included:
//
//	env := config.LoadEnv(os.LookupEnv)
func LoadEnv(lookup func(string) (string, bool)) Env {
	g := func(name string) string {
		if v, ok := lookup(name); ok {
			return v
		}
		return ""
	}
	gi := func(name string, def int) int {
		if v, ok := lookup(name); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
				return n
			}
		}
		return def
	} // giFallback reads two env names in priority order (canonical then legacy alias).
	giFallback := func(primary, legacy string, def int) int {
		if primary != "" {
			if n, err := strconv.Atoi(strings.TrimSpace(primary)); err == nil && n > 0 {
				return n
			}
		}
		if legacy != "" {
			if n, err := strconv.Atoi(strings.TrimSpace(legacy)); err == nil && n > 0 {
				return n
			}
		}
		return def
	}
	gd := func(name string, def time.Duration) time.Duration {
		if v, ok := lookup(name); ok {
			if ms, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && ms > 0 {
				return time.Duration(ms) * time.Millisecond
			}
		}
		return def
	}
	gb := func(name string, def bool) bool {
		if v, ok := lookup(name); ok {
			if b, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
				return b
			}
		}
		return def
	}
	// autoOn mirrors v1's tool-update guard: a tool keeps auto-updating unless
	// its variable is exactly "false" (any other value, including whitespace or
	// "FALSE", leaves it enabled).
	autoOn := func(name string) bool {
		if v, ok := lookup(name); ok {
			return v != "false"
		}
		return true
	}
	// giClamped clamps a numeric env value into [min,max]; blank/garbage -> def.
	giClamped := func(name string, def, min, max int) int {
		if v, ok := lookup(name); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				if n < min {
					return min
				}
				if n > max {
					return max
				}
				return n
			}
		}
		return def
	}

	mode := strings.ToLower(strings.TrimSpace(g("ENV_MODE")))
	if mode == "" {
		mode = "production"
	}

	return Env{
		Mode:            mode,
		Port:            gi("PORT", 8080),
		WAPhoneNumber:   strings.TrimSpace(g("WA_PHONE_NUMBER")),
		BotOwnerNumbers: splitList(g("BOT_OWNER_NUMBERS")),
		TempRoot:        strings.TrimSpace(g("TEMP_ROOT")),
		StrictPreflight: gb("STRICT_PREFLIGHT", false),
		GOMemLimit:      strings.TrimSpace(g("GO_MEM_LIMIT")),

		SessionID:         firstNonEmpty(g("WA_SESSION_ID"), g("ZAPO_SESSION_ID"), "default"),
		AuthDir:           firstNonEmpty(g("WA_AUTH_DIR"), ".auth"),
		MaxReconnect:      giFallback(g("WA_MAX_RECONNECT"), g("ZAPO_MAX_RECONNECT"), 10),
		PairingMode:       normalizePairingMode(g("WA_PAIRING_MODE")),
		PairingRetry:      gd("WA_PAIRING_RETRY_MS", 90*time.Second),
		PairingRetryMax:   gi("WA_PAIRING_RETRY_MAX", 8),
		QRPNGPath:         firstNonEmpty(g("WA_QR_PNG_PATH"), ".auth/wa-qr.png"),
		MarkOnline:        gb("WA_MARK_ONLINE", true),
		DeviceBrowser:     g("WA_DEVICE_BROWSER"),
		DeviceOSName:      g("WA_DEVICE_OS_NAME"),
		DeviceOSVersion:   g("WA_DEVICE_OS_VERSION"),
		MediaFetchTimeout: gd("WA_MEDIA_FETCH_TIMEOUT_MS", 90*time.Second),
		GroupMetaTTL:      gd("WA_GROUP_META_TTL_MS", 5*time.Minute),
		ProcessAfterMS:    epochMS(g("WA_PROCESS_AFTER_MS")),

		APIKey:                g("RHIN_API_KEY"),
		APIBaseURL:            g("RHIN_API_BASE_URL"),
		Model:                 g("AI_MODEL"),
		FastModel:             g("FAST_MODEL"),
		FallbackModel:         g("FALLBACK_MODEL"),
		VisionModel:           g("VISION_MODEL"),
		ImageEditModel:        g("IMAGE_EDIT_MODEL"),
		SearchModel:           g("SEARCH_MODEL"),
		SearchFallbackModel:   g("SEARCH_FALLBACK_MODEL"),
		PersonSearchModel:     g("PERSON_SEARCH_MODEL"),
		WebFetchModel:         g("WEB_FETCH_MODEL"),
		FetchURLsMax:          giClamped("WEB_FETCH_URLS_MAX", 5, 1, 8),
		WebFetchContextBudget: giClamped("WEB_FETCH_CONTEXT_CHAR_BUDGET", 16000, 2000, 40000),
		AIInputMaxChars:       max(500, gi("AI_INPUT_MAX_CHARS", 4000)),
		PELEnabled:            gb("PEL_ENABLED", true),

		MaxTokens:        giClamped("AI_MAX_TOKENS", 4096, 256, 128000),
		MaxToolRounds:    gi("AI_MAX_TOOL_ROUNDS", 24),
		TurnBudget:       gd("AI_TURN_BUDGET_MS", 150*time.Second),
		PELMaxSearch:     gi("PEL_MAX_SEARCH", 5),
		PELMaxFetch:      gi("PEL_MAX_FETCH", 6),
		ToolResultBudget: gi("AI_TOOL_RESULT_CHAR_BUDGET", 12000),

		ThinkingEffort: normalizeThinkingEffort(g("THINKING_EFFORT")),

		ImageEditSize:        imageEnum(g("IMAGE_EDIT_SIZE"), imageEditSizes, "auto"),
		ImageEditQuality:     imageEnum(g("IMAGE_EDIT_QUALITY"), imageEditQualities, "low"),
		ImageEditBackground:  imageEnum(g("IMAGE_EDIT_BACKGROUND"), imageEditBackgrounds, "auto"),
		ImageEditDetail:      imageEnum(g("IMAGE_EDIT_DETAIL"), imageEditDetails, "low"),
		ImageEditCodec:       imageEnum(g("IMAGE_EDIT_CODEC"), imageEditCodecs, "png"),
		ImageEditResponseFmt: imageEnum(g("IMAGE_EDIT_RESPONSE_FORMAT"), imageEditResponseFmts, "json"),
		ImageEditCompression: giClamped("IMAGE_EDIT_COMPRESSION", 80, 0, 100),
		ImageEditMaxOutputMB: giClamped("IMAGE_EDIT_MAX_OUTPUT_MB", 15, 1, maxImageOutputMB),

		R2Enabled:         gb("R2_ENABLED", false),
		R2AccountID:       strings.TrimSpace(g("R2_ACCOUNT_ID")),
		R2AccessKeyID:     strings.TrimSpace(g("R2_ACCESS_KEY_ID")),
		R2SecretAccessKey: strings.TrimSpace(g("R2_SECRET_ACCESS_KEY")),
		R2Bucket:          firstNonEmpty(strings.TrimSpace(g("R2_BUCKET")), "rhinzero"),
		R2PublicBaseURL:   strings.TrimSuffix(strings.TrimSpace(g("R2_PUBLIC_BASE_URL")), "/"),
		R2SignedURLTTL:    gi("R2_SIGNED_URL_TTL_SECONDS", 3600),
		R2MaxUploadMB:     giClamped("R2_MAX_UPLOAD_MB", 16, 1, maxR2UploadMB),
		R2PublicStickers:  gb("R2_PUBLIC_STICKERS", false),

		YTDLPConcurrency: gi("YTDLP_CONCURRENCY", 2),
		YTDLPMaxQueue:    gi("YTDLP_MAX_QUEUE", 50),
		// v1 uses === "1"; ParseBool in gb would also accept "true".
		YTDLPPriority:        strings.TrimSpace(g("YTDLP_PRIVATE_PRIORITY")) == "1",
		GalleryDLConcurrency: gi("GALLERY_DL_CONCURRENCY", 3),
		GalleryDLMaxQueue:    gi("GALLERY_DL_MAX_QUEUE", 50),
		GalleryDLBinary:      g("GALLERY_DL_BINARY"),
		DownloaderProxy:      g("DOWNLOADER_PROXY"),
		YTDLPCookies:         strings.TrimSpace(g("YTDLP_COOKIES")),
		GalleryDLCookies:     strings.TrimSpace(g("GALLERY_DL_COOKIES")),

		YTDLPAutoUpdate:                   autoOn("YTDLP_AUTO_UPDATE"),
		YTDLPAutoUpdateHours:              gi("YTDLP_AUTO_UPDATE_HOURS", 24),
		YTDLPAutoUpdateInitialSeconds:     gi("YTDLP_AUTO_UPDATE_INITIAL_SECONDS", 120),
		GalleryDLAutoUpdate:               autoOn("GALLERY_DL_AUTO_UPDATE"),
		GalleryDLAutoUpdateHours:          gi("GALLERY_DL_AUTO_UPDATE_HOURS", 24),
		GalleryDLAutoUpdateInitialSeconds: gi("GALLERY_DL_AUTO_UPDATE_INITIAL_SECONDS", 180),
		ToolBinDir:                        firstNonEmpty(strings.TrimSpace(g("RHIN_TOOL_BIN_DIR")), "/opt/rhinzero-go/.bin"),

		RhinAPIBaseURL: g("RHINAPI_BASE_URL"),
		RhinAPIAPIKey:  g("RHINAPI_API_KEY"),

		XTermAPIKey:       firstNonEmpty(g("XTERM_API_KEY"), g("TERMAI_API_KEY")),
		XTermAPIURL:       strings.TrimSpace(firstNonEmpty(g("XTERM_API_URL"), g("TERMAI_API_URL"))),
		TermauCDNKey:      g("TERMAI_CDN_KEY"),
		TenorAPIKey:       g("TENOR_API_KEY"),
		PixivRefreshToken: g("PIXIV_REFRESH_TOKEN"),

		LogLevel:                firstNonEmpty(strings.ToLower(strings.TrimSpace(g("LOG_LEVEL"))), "info"),
		PanelRedaction:          firstNonEmpty(strings.ToLower(strings.TrimSpace(g("PANEL_REDACTION"))), "off"),
		HealthReadinessCacheTTL: gd("HEALTH_READINESS_CACHE_MS", 30*time.Second),

		DiagnosticRecording: gb("DIAGNOSTIC_RECORDING", false),
	}
}

// Image-edit option enum sets are copied verbatim from v1 rhinImageEdit.js:29-58.
var (
	imageEditSizes        = []string{"auto", "1024x1024", "1024x1536", "1536x1024", "1024x1792", "1792x1024"}
	imageEditQualities    = []string{"auto", "low", "medium", "high", "standard", "hd"}
	imageEditBackgrounds  = []string{"auto", "transparent", "opaque"}
	imageEditDetails      = []string{"auto", "low", "high", "original"}
	imageEditCodecs       = []string{"png", "jpeg", "webp"}
	imageEditResponseFmts = []string{"json", "b64_json", "binary"}
)

const (
	// maxImageOutputMB bounds IMAGE_EDIT_MAX_OUTPUT_MB (v1 default 15; this bot
	// caps at 16 MiB so one decoded result fits the bot's RAM budget).
	maxImageOutputMB = 16
	// maxR2UploadMB hard-caps R2_MAX_UPLOAD_MB regardless of operator input, so a
	// configured value can never force a multi-hundred-MiB in-memory buffer.
	maxR2UploadMB = 32
)

// imageEnum trims/lowercases and keeps only a source-listed value, else the
// source default (v1's `allowed()` helper, rhinImageEdit.js:24-27).
func imageEnum(raw string, allowed []string, fallback string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	for _, a := range allowed {
		if v == a {
			return v
		}
	}
	return fallback
}

// normalizeThinkingEffort keeps only the v1-accepted values (chatClient.js:396);
// anything else is treated as unset so no bogus reasoning_effort is sent.
func normalizeThinkingEffort(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "low", "medium", "high":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

// normalizePairingMode maps any pairing mode value onto "code"|"qr";
// "auto" and unknown values normalize to "code".
func normalizePairingMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "qr":
		return "qr"
	default:
		// "code", "auto", and anything unknown falls back to "code"
		return "code"
	}
}

// epochMS parses a positive epoch-millisecond env value; anything else -> 0
// (feature disabled).
func epochMS(raw string) int64 {
	if n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && n > 0 {
		return n
	}
	return 0
}

func splitList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// Validate cross-checks env values that cannot default sanely.
func (e Env) Validate() error {
	if e.Port <= 0 || e.Port > 65535 {
		return fmt.Errorf("config: PORT %d out of range", e.Port)
	}
	switch e.PairingMode {
	case "code", "qr":
	default:
		return fmt.Errorf("config: pairing mode %q must be code|qr", e.PairingMode)
	}
	if e.SessionID == "" {
		return fmt.Errorf("config: session id must not be empty")
	}
	return nil
}
