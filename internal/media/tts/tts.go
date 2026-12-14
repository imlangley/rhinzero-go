// Package tts is the voice/TTS engine behind .voice/.elevenlabs: it cleans
// user text the way v1 helpers/Events/tts.js did, resolves a voice name
// against the operator's catalog, and calls the ElevenLabs relay endpoint
// (v1: api.xterm.url + /api/text2speech/elevenlabs?voice&key&text&speed).
//
// Fetching defaults to the existing SSRF-safe tools.SafeFetch (public
// http/https only, redirect re-validation), so no bespoke HTTP layer or cache
// is introduced here.
package tts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/media"
)

// Constants mirror the v1 tts.js defaults.
const (
	// DefaultBaseURL is v1's DEFAULT_XTERM_URL (toolkit/set/xtermApi.js).
	DefaultBaseURL = "https://api.termai.cc"
	// PathElevenLabs is the relay path v1 builds a URL against.
	PathElevenLabs = "/api/text2speech/elevenlabs"
	// DefaultSpeed is v1 ELEVENLABS_TTS_SPEED ("0.9").
	DefaultSpeed = "0.9"
	// MaxAudioBytes is the v1 ELEVENLABS_MAX_AUDIO_BYTES default (15 MiB). It is
	// the shared TTS bound so the relay and the .gtts path cannot drift.
	MaxAudioBytes = media.MaxTTSBytes
	// RequestTimeout is the v1 ELEVENLABS_TIMEOUT_MS (30s).
	RequestTimeout = 30 * time.Second
)

// Sentinel errors let callers map a failure to one user-facing message (and,
// later, to the parent's usage seam for no-charge replies).
var (
	// ErrUsage means the request itself is unusable (missing voice/text, no
	// provider key, or a body that cleaned down to nothing).
	ErrUsage = errors.New("tts: usage")
	// ErrProviderLimit means the relay answered 200 with a JSON limiter body
	// (v1 elevenlabs_json_failed) — not audio.
	ErrProviderLimit = errors.New("tts: provider limit")
	// ErrNotAudio means the 200 body was neither JSON nor a known audio
	// container (v1 responseToBoundedBuffer expectedContentType guard).
	ErrNotAudio = errors.New("tts: response was not audio")
	// ErrTooLarge means the body exceeded MaxAudioBytes.
	ErrTooLarge = errors.New("tts: response too large")
)

// FetchFunc is the HTTP seam. Production leaves Options.Fetch nil and gets the
// SSRF-safe tools.SafeFetch; tests inject a fake so no socket is opened.
type FetchFunc func(ctx context.Context, rawURL string, maxBytes int) ([]byte, error)

// Options configures a Client. Zero values are safe: BaseURL falls back to
// DefaultBaseURL and HTTP to a 30s-timeout client.
type Options struct {
	BaseURL string
	// APIKey is the XTerm/Termai relay key. Empty ⇒ Configured reports false
	// and synthesis refuses without a request.
	APIKey string
	// HTTP is the transport seam (tests inject a fake RoundTripper).
	HTTP *http.Client
	// Fetch overrides the default SafeFetch transport.
	Fetch FetchFunc
}

// Client synthesizes ElevenLabs speech through the Termai relay.
type Client struct {
	base  string
	key   string
	fetch FetchFunc
}

// NewClient builds a Client, normalizing the base URL and fetcher.
func NewClient(o Options) *Client {
	base := strings.TrimRight(strings.TrimSpace(o.BaseURL), "/")
	if base == "" {
		base = DefaultBaseURL
	}
	f := o.Fetch
	if f == nil {
		h := o.HTTP
		if h == nil {
			h = &http.Client{Timeout: RequestTimeout}
		}
		f = func(ctx context.Context, rawURL string, maxBytes int) ([]byte, error) {
			body, _, err := aitools.SafeFetch(ctx, h, rawURL, maxBytes)
			return body, err
		}
	}
	return &Client{base: base, key: strings.TrimSpace(o.APIKey), fetch: f}
}

// Configured reports whether a provider key is present.
func (c *Client) Configured() bool {
	return c != nil && c.key != ""
}

// ElevenLabs requests voice/text/speed as audio bytes. The body is capped at
// MaxAudioBytes and validated by container magic (ID3/MPEG sync/OggS/ftyp),
// so a 200 JSON limiter body can never be mistaken for audio. ErrUsage,
// ErrProviderLimit, ErrTooLarge and ErrNotAudio classify the outcome;
// transport errors are returned scrubbed of the API key. Deadline/cancel
// errors stay inspectable through errors.Is.
func (c *Client) ElevenLabs(ctx context.Context, voice, text, speed string) ([]byte, error) {
	if !c.Configured() {
		return nil, fmt.Errorf("%w: elevenlabs key not configured", ErrUsage)
	}
	voice = strings.TrimSpace(voice)
	text = strings.TrimSpace(text)
	if voice == "" || text == "" {
		return nil, fmt.Errorf("%w: voice and text are required", ErrUsage)
	}
	if strings.TrimSpace(speed) == "" {
		speed = DefaultSpeed
	}
	u, err := url.Parse(c.base + PathElevenLabs)
	if err != nil {
		return nil, fmt.Errorf("tts: build url: %w", err)
	}
	q := u.Query()
	q.Set("voice", voice)
	q.Set("key", c.key)
	q.Set("text", text)
	q.Set("speed", speed)
	u.RawQuery = q.Encode()

	body, err := c.fetch(ctx, u.String(), MaxAudioBytes)
	if err != nil {
		return nil, redactError(err, c.key)
	}
	if len(body) > MaxAudioBytes {
		// The fetch itself is capped, so the total is unknown; the read length
		// is the minimum that proves it, so report a floor, never a fake total.
		return nil, fmt.Errorf("%w: %w", ErrTooLarge, media.AtLeast(uint64(len(body)), MaxAudioBytes))
	}
	if looksLikeJSON(body) {
		return nil, ErrProviderLimit
	}
	if !IsAudio(body) {
		return nil, ErrNotAudio
	}
	return body, nil
}

// looksLikeJSON reports whether a response body opens as a JSON object — the
// relay's limiter error is served as a 200 JSON payload, which is never audio.
func looksLikeJSON(b []byte) bool {
	t := bytes.TrimSpace(b)
	return len(t) > 0 && t[0] == '{'
}

// IsAudio reports whether a response body opens as a known audio container by
// magic bytes: MP3 (ID3 tag or MPEG frame sync), Ogg, or MP4/M4A (ftyp). It is
// the guard that keeps a 200 JSON/HTML body from being sent as audio.
func IsAudio(b []byte) bool {
	switch {
	case len(b) >= 3 && string(b[:3]) == "ID3":
		return true
	case len(b) >= 2 && b[0] == 0xFF && b[1]&0xE0 == 0xE0:
		return true
	case len(b) >= 4 && string(b[:4]) == "OggS":
		return true
	case len(b) >= 12 && string(b[4:8]) == "ftyp":
		return true
	}
	return false
}

// redactedError preserves errors.Is/As through Unwrap while its message never
// carries the relay key (SafeFetch echoes the failing URL, query string and
// all). Both the raw and percent-encoded key forms are scrubbed.
func redactError(err error, key string) error {
	msg := err.Error()
	if key != "" {
		msg = strings.ReplaceAll(msg, key, "***")
		msg = strings.ReplaceAll(msg, url.QueryEscape(key), "***")
		msg = strings.ReplaceAll(msg, url.PathEscape(key), "***")
	}
	return fmt.Errorf("tts: fetch: %w", &scrubbed{msg: msg, err: err})
}

type scrubbed struct {
	msg string
	err error
}

func (e *scrubbed) Error() string { return e.msg }
func (e *scrubbed) Unwrap() error { return e.err }

var (
	laughRE     = regexp.MustCompile(`(?i)\bw+k+w+k\w*\b`)
	multiSpace  = regexp.MustCompile(`[ \t]{2,}`)
	doubleComma = regexp.MustCompile(`,\s*,+`)
	multiNL     = regexp.MustCompile(`\n{3,}`)
)

// CleanText is the v1 cleanTtsText: drop wkwk-style laughter, collapse runs of
// spaces/double commas/blank lines, then trim. UTF-8 is preserved as-is.
func CleanText(s string) string {
	s = laughRE.ReplaceAllString(s, "")
	s = multiSpace.ReplaceAllString(s, " ")
	s = doubleComma.ReplaceAllString(s, ",")
	s = multiNL.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

// ResolveVoice maps a user-typed voice to its catalog entry, case-insensitively
// (v1 resolveVoiceName). It returns "" when the catalog has no match.
func ResolveVoice(value string, voices []string) string {
	v := strings.ToLower(strings.TrimSpace(value))
	if v == "" {
		return ""
	}
	for _, name := range voices {
		if strings.ToLower(name) == v {
			return name
		}
	}
	return ""
}

// ParseVoiceText splits "voice|text" or "voice text" (v1 parseElevenlabsInput)
// and resolves the voice against the catalog. Either half may be empty.
func ParseVoiceText(raw string, voices []string) (voice, text string) {
	s := strings.TrimSpace(raw)
	var head string
	if strings.Contains(s, "|") {
		var tail string
		head, tail, _ = strings.Cut(s, "|")
		return ResolveVoice(head, voices), strings.TrimSpace(tail)
	}
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return "", ""
	}
	return ResolveVoice(fields[0], voices), strings.Join(fields[1:], " ")
}
