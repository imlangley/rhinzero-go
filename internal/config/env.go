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

	// AI
	APIKey         string // RHIN_API_KEY
	APIBaseURL     string // RHIN_API_BASE_URL
	Model          string // AI_MODEL (turn model)
	FastModel      string // FAST_MODEL (PEL post-tool rounds)
	FallbackModel  string // FALLBACK_MODEL
	VisionModel    string // VISION_MODEL
	ImageEditModel string // IMAGE_EDIT_MODEL
	SearchModel    string // SEARCH_MODEL
	WebFetchModel  string // WEB_FETCH_MODEL
	PELEnabled     bool   // PEL_ENABLED (default true)

	MaxTokens        int           // AI_MAX_TOKENS (default 4096)
	MaxToolRounds    int           // AI_MAX_TOOL_ROUNDS (default 24)
	TurnBudget       time.Duration // AI_TURN_BUDGET_MS (default 150s, 0 disables)
	PELMaxSearch     int           // PEL_MAX_SEARCH (default 5)
	PELMaxFetch      int           // PEL_MAX_FETCH (default 6)
	ToolResultBudget int           // AI_TOOL_RESULT_CHAR_BUDGET (default 12000)

	// Downloaders
	YTDLPConcurrency int    // YTDLP_CONCURRENCY (default 2)
	YTDLPMaxQueue    int    // YTDLP_MAX_QUEUE (default 50)
	GalleryDLBinary  string // GALLERY_DL_BINARY
	DownloaderProxy  string // DOWNLOADER_PROXY

	// Storage (Cloudflare R2)
	R2 R2Config

	// Keys
	XTermAPIKey       string // XTERM_API_KEY
	TermauCDNKey      string // TERMAI_CDN_KEY
	TenorAPIKey       string // TENOR_API_KEY
	PixivRefreshToken string // PIXIV_REFRESH_TOKEN

	// Observability
	LogLevel                string        // LOG_LEVEL: debug|info|warn|error (default info)
	PanelRedaction          string        // PANEL_REDACTION: off|full (default off)
	HealthReadinessCacheTTL time.Duration // HEALTH_READINESS_CACHE_MS (default 30s)
}

// R2Config holds Cloudflare R2 upload credentials.
type R2Config struct {
	Enabled         bool          // R2_ENABLED
	AccountID       string        // R2_ACCOUNT_ID
	AccessKeyID     string        // R2_ACCESS_KEY_ID
	SecretAccessKey string        // R2_SECRET_ACCESS_KEY
	Bucket          string        // R2_BUCKET
	PublicBaseURL   string        // R2_PUBLIC_BASE_URL
	SignedURLTTL    time.Duration // R2_SIGNED_URL_TTL_SECONDS
	MaxUploadMB     int           // R2_MAX_UPLOAD_MB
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
	}
	// giFallback reads two env names in priority order (canonical then legacy alias).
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
	gs := func(name string, def time.Duration) time.Duration {
		if v, ok := lookup(name); ok {
			if s, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && s > 0 {
				return time.Duration(s) * time.Second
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

		APIKey:         g("RHIN_API_KEY"),
		APIBaseURL:     g("RHIN_API_BASE_URL"),
		Model:          g("AI_MODEL"),
		FastModel:      g("FAST_MODEL"),
		FallbackModel:  g("FALLBACK_MODEL"),
		VisionModel:    g("VISION_MODEL"),
		ImageEditModel: g("IMAGE_EDIT_MODEL"),
		SearchModel:    g("SEARCH_MODEL"),
		WebFetchModel:  g("WEB_FETCH_MODEL"),
		PELEnabled:     gb("PEL_ENABLED", true),

		MaxTokens:        gi("AI_MAX_TOKENS", 4096),
		MaxToolRounds:    gi("AI_MAX_TOOL_ROUNDS", 24),
		TurnBudget:       gd("AI_TURN_BUDGET_MS", 150*time.Second),
		PELMaxSearch:     gi("PEL_MAX_SEARCH", 5),
		PELMaxFetch:      gi("PEL_MAX_FETCH", 6),
		ToolResultBudget: gi("AI_TOOL_RESULT_CHAR_BUDGET", 12000),

		YTDLPConcurrency: gi("YTDLP_CONCURRENCY", 2),
		YTDLPMaxQueue:    gi("YTDLP_MAX_QUEUE", 50),
		GalleryDLBinary:  g("GALLERY_DL_BINARY"),
		DownloaderProxy:  g("DOWNLOADER_PROXY"),

		R2: R2Config{
			Enabled:         gb("R2_ENABLED", false),
			AccountID:       g("R2_ACCOUNT_ID"),
			AccessKeyID:     g("R2_ACCESS_KEY_ID"),
			SecretAccessKey: g("R2_SECRET_ACCESS_KEY"),
			Bucket:          g("R2_BUCKET"),
			PublicBaseURL:   g("R2_PUBLIC_BASE_URL"),
			SignedURLTTL:    gs("R2_SIGNED_URL_TTL_SECONDS", time.Hour),
			MaxUploadMB:     gi("R2_MAX_UPLOAD_MB", 512),
		},

		XTermAPIKey:       g("XTERM_API_KEY"),
		TermauCDNKey:      g("TERMAI_CDN_KEY"),
		TenorAPIKey:       g("TENOR_API_KEY"),
		PixivRefreshToken: g("PIXIV_REFRESH_TOKEN"),

		LogLevel:                firstNonEmpty(strings.ToLower(strings.TrimSpace(g("LOG_LEVEL"))), "info"),
		PanelRedaction:          firstNonEmpty(strings.ToLower(strings.TrimSpace(g("PANEL_REDACTION"))), "off"),
		HealthReadinessCacheTTL: gd("HEALTH_READINESS_CACHE_MS", 30*time.Second),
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
