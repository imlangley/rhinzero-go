// Package tts is the voice/TTS engine behind .voice/.elevenlabs: it cleans
// user text the way v1 helpers/Events/tts.js did, resolves a voice name
// against the operator's catalog, and calls the shared RhinAPI gateway
// GET /v1/ai/tts endpoint.
package tts

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

// Constants mirror the v1 tts.js defaults and the service contract.
const (
	// DefaultSpeed is v1 ELEVENLABS_TTS_SPEED ("0.9").
	DefaultSpeed = "0.9"
	// MaxAudioBytes is the v1 ELEVENLABS_MAX_AUDIO_BYTES default (15 MiB). It is
	// the shared TTS bound so the relay and the .gtts path cannot drift.
	MaxAudioBytes = media.MaxTTSBytes
	// MaxTextRunes is the ElevenLabs provider cap for explicit voice requests.
	MaxTextRunes = 350
)

// Sentinel errors let callers map a failure to one user-facing message (and,
// later, to the parent's usage seam for no-charge replies).
var (
	// ErrUsage means the request itself is unusable (missing voice/text, no
	// configured RhinAPI client, or a body that cleaned down to nothing).
	ErrUsage = errors.New("tts: usage")
	// ErrTextTooLong means the cleaned text exceeds MaxTextRunes.
	ErrTextTooLong = errors.New("tts: text too long")
	// ErrProviderLimit is kept as the voice-breaker failure class; the new
	// RhinAPI path returns typed *rhinapi.Error values instead.
	ErrProviderLimit = errors.New("tts: provider limit")
	// ErrNotAudio means the response was not strict MP3 audio/mpeg bytes.
	ErrNotAudio = errors.New("tts: response was not audio")
	// ErrTooLarge means the body exceeded MaxAudioBytes.
	ErrTooLarge = errors.New("tts: response too large")
)

// Options configures a Client. RhinAPI is the shared gateway client; nil means
// the voice feature is unconfigured and synthesis refuses without a request.
type Options struct {
	RhinAPI *rhinapi.Client
}

// Client synthesizes ElevenLabs speech through the shared RhinAPI gateway.
type Client struct {
	api *rhinapi.Client
}

// NewClient builds a Client around the injected shared RhinAPI client.
func NewClient(o Options) *Client {
	return &Client{api: o.RhinAPI}
}

// Configured reports whether the shared RhinAPI client is present.
func (c *Client) Configured() bool {
	return c != nil && c.api != nil
}

// ElevenLabs requests text/voice/speed/pitch/format as strict MP3 bytes via
// GET /v1/ai/tts. Local validation rejects missing voice/text and text over
// MaxTextRunes before any network call; exactly one request is made and the
// service owns provider fallback. The body is capped at MaxAudioBytes and must
// be declared audio/mpeg with actual MPEG/ID3 bytes (never AAC ADTS, WAV, Ogg
// or MP4 relabeled as MP3).
func (c *Client) ElevenLabs(ctx context.Context, voice, text, speed string) ([]byte, error) {
	if !c.Configured() {
		return nil, fmt.Errorf("%w: rhinapi client not configured", ErrUsage)
	}
	voice = strings.TrimSpace(voice)
	text = strings.TrimSpace(text)
	if voice == "" || text == "" {
		return nil, fmt.Errorf("%w: voice and text are required", ErrUsage)
	}
	if utf8.RuneCountInString(text) > MaxTextRunes {
		return nil, fmt.Errorf("%w: %w: maks %d karakter", ErrUsage, ErrTextTooLong, MaxTextRunes)
	}
	if strings.TrimSpace(speed) == "" {
		speed = DefaultSpeed
	}
	params := url.Values{
		"text":   {text},
		"voice":  {voice},
		"speed":  {speed},
		"pitch":  {"0"},
		"format": {"mp3"},
	}
	mediaResp, _, err := c.api.GetBinary(ctx, "/v1/ai/tts", params, MaxAudioBytes)
	if err != nil {
		if errors.Is(err, rhinapi.ErrNotConfigured) {
			return nil, fmt.Errorf("%w: %w", ErrUsage, err)
		}
		var apiErr *rhinapi.Error
		if errors.As(err, &apiErr) && apiErr.Code == "response_too_large" {
			return nil, fmt.Errorf("%w: %w", ErrTooLarge, err)
		}
		return nil, err
	}
	if mediaResp.ContentType != "audio/mpeg" || len(mediaResp.Data) == 0 || !IsMP3(mediaResp.Data) {
		return nil, ErrNotAudio
	}
	return mediaResp.Data, nil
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

// IsMP3 reports strict MP3 bytes: an ID3v2 tag or an MPEG audio frame header
// with a non-reserved version and Layer III. AAC ADTS and MPEG Layer I/II
// are not MP3; WAV/Ogg/MP4 are rejected too.
func IsMP3(b []byte) bool {
	if len(b) >= 3 && string(b[:3]) == "ID3" {
		return true
	}
	if len(b) < 4 {
		return false
	}
	if b[0] != 0xFF || b[1]&0xE0 != 0xE0 {
		return false
	}
	if (b[1]>>3)&0x03 == 0x01 { // MPEG version reserved
		return false
	}
	if (b[1]>>1)&0x03 != 0x01 { // Layer III only
		return false
	}
	if (b[2]>>4)&0x0F == 0x0F { // bitrate index bad
		return false
	}
	if (b[2]>>2)&0x03 == 0x03 { // sample-rate index reserved
		return false
	}
	return true
}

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
