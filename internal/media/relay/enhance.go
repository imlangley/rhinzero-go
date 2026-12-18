// Package relay holds the bounded provider-stream parsing and ffmpeg filter
// work for the media-tools command family, ported from v1
// services/media/videoEnhancer.js (NDJSON/SSE video-enhance stream) and
// helpers/Events/maker.js#pinkgreen (one ffmpeg -vf filter chain).
//
// It is deliberately transport-free: the caller owns the HTTP POST and the
// command layer owns the reply, so every parser here is a pure function with a
// unit test that needs no network and no ffmpeg.
package relay

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/media"
)

var (
	// lineBreak splits NDJSON/SSE lines exactly like v1's /\r?\n/.
	lineBreak = regexp.MustCompile(`\r?\n`)
	// rxEnhFail{A,B} are v1's two-part failure-verb + failure-word test.
	rxEnhFailA = regexp.MustCompile(`(?i)(exhausted|token|quota|limit|unauthorized|invalid key|no account)`)
	rxEnhFailB = regexp.MustCompile(`(?i)(fail|error|exhausted|habis|penuh|limit|denied|invalid)`)

	rxWinkToken     = regexp.MustCompile(`(?i)wink tokens? are exhausted|add new meitu/wink`)
	rxCloudflare524 = regexp.MustCompile(`(?i)cloudflare 524|origin_response_timeout|proxy read timeout`)
	rxStreamCut     = regexp.MustCompile(`(?i)stream putus|stream ended without result`)
)

// ParseEnhanceStreamChunk splits carry+chunk on newlines, parses each complete
// line as one SSE/NDJSON event, and returns the parsed events plus the trailing
// incomplete line for the next call. Blank lines and ":" comments are skipped;
// a non-JSON line is dropped (v1 ignored partial/non-json noise).
func ParseEnhanceStreamChunk(chunkText, carry string) ([]map[string]any, string) {
	parts := lineBreak.Split(carry+chunkText, -1)
	rest := ""
	if len(parts) > 0 {
		rest = parts[len(parts)-1]
		parts = parts[:len(parts)-1]
	}
	var events []map[string]any
	for _, raw := range parts {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		payload := line
		if strings.HasPrefix(line, "data:") {
			payload = strings.TrimSpace(line[len("data:"):])
		}
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(payload), &ev); err == nil && ev != nil {
			events = append(events, ev)
		}
	}
	return events, rest
}

// PickEnhanceVideoURL returns the first http(s) result URL among v1's candidate
// paths (video.url, url, data.video.url, data.url, result.url,
// result.video.url, output, output.url).
func PickEnhanceVideoURL(ev map[string]any) string {
	candidates := []any{
		nested(ev, "video", "url"),
		ev["url"],
		nested(ev, "data", "video", "url"),
		nested(ev, "data", "url"),
		nested(ev, "result", "url"),
		nested(ev, "result", "video", "url"),
		ev["output"],
		nested(ev, "output", "url"),
	}
	for _, c := range candidates {
		s, ok := c.(string)
		if !ok {
			continue
		}
		if s = strings.TrimSpace(s); isHTTPURL(s) {
			return s
		}
	}
	return ""
}

// IsEnhanceFailure reports whether one stream event is a terminal failure
// (failed/error status, ok:false, HTTP status >= 400, cloudflare_error, or a
// quota/token failure message).
func IsEnhanceFailure(ev map[string]any) bool {
	status := strings.ToLower(firstString(ev, "status", "task_status", "error_name"))
	switch status {
	case "failed", "error", "fail", "origin_response_timeout":
		return true
	}
	if b, ok := ev["ok"].(bool); ok && !b {
		return true
	}
	if b, ok := ev["success"].(bool); ok && !b {
		return true
	}
	if n, ok := toFloat(ev["status"]); ok && n >= 400 {
		return true
	}
	if b, ok := ev["cloudflare_error"].(bool); ok && b {
		return true
	}
	msg := strings.ToLower(firstString(ev, "msg", "message", "detail", "error"))
	if msg != "" && rxEnhFailA.MatchString(msg) && rxEnhFailB.MatchString(msg) {
		return true
	}
	return false
}

// IsEnhanceComplete reports whether an event is terminal success: a
// completed/done/success/finished status, or any event already carrying a
// result URL.
func IsEnhanceComplete(ev map[string]any) bool {
	switch strings.ToLower(firstString(ev, "status", "task_status")) {
	case "completed", "done", "success", "finished":
		return true
	}
	return PickEnhanceVideoURL(ev) != ""
}

// HumanizeEnhanceError maps v1's provider-specific failure text onto a short,
// SAFE Indonesian explanation. The provider's own text is never echoed back: it
// can carry the API key or the user's prompt, and it turned out to be the body
// of the stream event (finding: raw bodies reached Error()/logs). Unknown
// failures get a generic label, only matched patterns are named.
func HumanizeEnhanceError(msg string) string {
	switch {
	case rxWinkToken.MatchString(msg):
		return "kuota layanan edit video sedang habis. bukan bug bot — coba lagi nanti."
	case rxCloudflare524.MatchString(msg):
		return "layanan edit video timeout karena prosesnya terlalu lama. coba video lebih pendek (<30s)."
	case rxStreamCut.MatchString(msg):
		return "layanan edit video putus koneksi di job panjang / antrean. coba video pendek."
	default:
		return "layanan gagal memproses video (detail disembunyikan). coba video pendek / lagi nanti."
	}
}

// EnhanceFailure is a typed terminal provider failure carrying the already-safe
// user reason separately from its internal cause. Provider text is never kept.
type EnhanceFailure struct {
	Note string
	Err  error
}

// Error implements error.
func (e *EnhanceFailure) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Note
}

// Unwrap exposes the internal cause for errors.Is/As.
func (e *EnhanceFailure) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func enhanceFailureEvent(ev map[string]any) error {
	raw := firstString(ev, "msg", "message", "detail", "error")
	note := HumanizeEnhanceError(raw)
	if raw == "" && (enhanceStatusIs524(ev["status"]) || enhanceStatusIs524(ev["error_code"])) {
		note = HumanizeEnhanceError("cloudflare 524")
	}
	return &EnhanceFailure{Note: note, Err: errors.New(note)}
}

func enhanceStatusIs524(v any) bool {
	n, ok := toFloat(v)
	return ok && n == 524
}

// ScanEnhanceStream reads an NDJSON/SSE body until a terminal event and returns
// the result URL. It is bounded by maxBytes of total input and stops at the
// first terminal event. Cancellation is checked before each read and again
// after a read/terminal event, so a ctx canceled while the body was in flight
// is still honored (the caller's HTTP context owns unblocking a Reader stuck
// inside Read; this loop cannot interrupt an arbitrary Reader, and the doc
// deliberately does not claim it can). An over-limit body is an error rather
// than a silent truncation; a stream that ends without any terminal event is an
// error, never a fabricated success.
func ScanEnhanceStream(ctx context.Context, r io.Reader, maxBytes int64) (string, error) {
	if maxBytes <= 0 {
		maxBytes = 4 << 20
	}
	br := bufio.NewReaderSize(io.LimitReader(r, maxBytes+1), 32*1024)
	var carry strings.Builder
	var preview strings.Builder
	total := int64(0)
	sawEvent := false

	feed := func(fragment string) (string, bool, error) {
		events, rest := ParseEnhanceStreamChunk(fragment, carry.String())
		carry.Reset()
		carry.WriteString(rest)
		for _, ev := range events {
			sawEvent = true
			if IsEnhanceFailure(ev) {
				return "", false, enhanceFailureEvent(ev)
			}
			if IsEnhanceComplete(ev) {
				u := PickEnhanceVideoURL(ev)
				if u == "" {
					return "", false, &EnhanceFailure{
						Note: HumanizeEnhanceError("enhance completed without video url"),
						Err:  errors.New("enhance completed without video url"),
					}
				}
				return u, true, nil
			}
		}
		return "", false, nil
	}

	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		line, err := br.ReadString('\n')
		// A read that finished after the caller canceled must not be turned
		// into work: honor the cancellation before interpreting bytes.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		if line != "" {
			total += int64(len(line))
			if total > maxBytes {
				return "", fmt.Errorf("enhance stream exceeded limit: %w", media.AtLeast(uint64(total), maxBytes))
			}
			if preview.Len() < 400 {
				preview.WriteString(line)
			}
			if u, done, ferr := feed(line); ferr != nil {
				return "", ferr
			} else if done {
				// Same for a terminal event that arrived after cancel.
				if ctxErr := ctx.Err(); ctxErr != nil {
					return "", ctxErr
				}
				return u, nil
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return "", err
		}
	}

	// Trailing partial line, then a whole-body JSON with no newlines.
	if rest := strings.TrimSpace(carry.String()); rest != "" {
		if u, done, ferr := feed(rest + "\n"); ferr != nil {
			return "", ferr
		} else if done {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", ctxErr
			}
			return u, nil
		}
	}
	if !sawEvent {
		if body := strings.TrimSpace(preview.String()); strings.HasPrefix(body, "{") {
			if u, done, ferr := feed(body + "\n"); ferr != nil {
				return "", ferr
			} else if done {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return "", ctxErr
				}
				return u, nil
			}
		}
	}
	return "", &EnhanceFailure{
		Note: HumanizeEnhanceError("stream ended without result"),
		Err:  errors.New("enhance stream ended without result"),
	}
}

// nested walks keys through nested JSON objects, returning nil when any level
// is absent or not an object.
func nested(ev map[string]any, keys ...string) any {
	var cur any = ev
	for _, k := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[k]
	}
	return cur
}

// firstString returns the first named field that stringifies non-empty
// (JS's `a || b || c` truthy chain).
func firstString(ev map[string]any, keys ...string) string {
	for _, k := range keys {
		v, ok := ev[k]
		if !ok || v == nil {
			continue
		}
		if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
			return s
		}
	}
	return ""
}

// toFloat accepts a JSON number or a numeric string (JS Number()).
func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func isHTTPURL(raw string) bool {
	lower := strings.ToLower(raw)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}
