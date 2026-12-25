// Package rhinapi is a small stdlib HTTP client for the RhinAPI gateway.
// Base URL and key come only from RHINAPI_BASE_URL/RHINAPI_API_KEY, never from
// RhinAI, Termai or other provider settings.
package rhinapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const defaultTimeout = 75 * time.Second

// imageEditTimeout sits just above the 3 minutes RhinAPI may spend moving an
// image edit from one provider to the next, so the bot never gives up first.
const imageEditTimeout = 190 * time.Second

// ErrNotConfigured means RHINAPI_BASE_URL is empty. A nil *Client also returns
// it from Get so callers can fail closed without a nil check.
var ErrNotConfigured = errors.New("rhinapi: RHINAPI_BASE_URL belum diset")

var errRedirect = errors.New("rhinapi: redirects are not allowed")

// Client calls one configured RhinAPI service. It performs no retries and
// never follows redirects.
type Client struct {
	baseURL       string
	key           string
	http          *http.Client
	customTimeout bool
	// OnCall receives whether the service answered; set it before the first call.
	OnCall func(ok bool, took time.Duration)
}

// Meta is the success envelope metadata returned by RhinAPI. Binary responses
// fill RequestID/Provider/Attempts from X-Request-ID/X-Rhin-Provider/
// X-Rhin-Attempts; Cached/LatencyMS stay zero because those headers do not
// carry them.
type Meta struct {
	RequestID string `json:"request_id"`
	Provider  string `json:"provider"`
	Attempts  int    `json:"attempts"`
	Cached    bool   `json:"cached"`
	LatencyMS int64  `json:"latency_ms"`
	// ProcessingTime is actual upstream processing metadata, not gateway latency.
	ProcessingTime string `json:"-"`
}

// Media is one bounded binary response body plus its declared content type.
// The client does not sniff or rewrite the bytes.
type Media struct {
	Data        []byte
	ContentType string
}

// Error is a safe, typed RhinAPI failure. Error() never includes the upstream
// message/body, request URL or API key. The cause stays reachable through
// Unwrap via a scrubbed wrapper so errors.Is/As works for context/transport.
type Error struct {
	Status         int
	Code           string
	Retryable      bool
	OutcomeUnknown bool
	cause          error
}

func (e *Error) Error() string {
	if e == nil {
		return "rhinapi: error"
	}
	msg := "rhinapi: request failed"
	if e.Status != 0 {
		msg = fmt.Sprintf("rhinapi: HTTP %d", e.Status)
	}
	if e.Code != "" {
		msg += " (" + e.Code + ")"
	}
	return fmt.Sprintf("%s retryable=%t outcome_unknown=%t", msg, e.Retryable, e.OutcomeUnknown)
}

// Unwrap exposes the sanitized cause chain (context/transport errors only).
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

type scrubbedErr struct{ err error }

func (e *scrubbedErr) Error() string { return "rhinapi: upstream request failed" }
func (e *scrubbedErr) Unwrap() error { return e.err }

// New validates the configured service base URL and builds a client without
// any network request. The key is optional because the service allows keyless
// loopback operation. The supplied http.Client is cloned, never mutated.
func New(baseURL, key string, httpClient *http.Client) (*Client, error) {
	raw := strings.TrimSpace(baseURL)
	if raw == "" {
		return nil, ErrNotConfigured
	}
	if strings.ContainsAny(raw, " \t\r\n\\") || strings.Contains(raw, "#") {
		return nil, errors.New("rhinapi: base URL tidak valid")
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" || u.Opaque != "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("rhinapi: base URL tidak valid")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return nil, errors.New("rhinapi: base URL harus http atau https")
	}
	if u.Hostname() == "" {
		return nil, errors.New("rhinapi: base URL tidak valid")
	}

	key = strings.TrimSpace(key)
	for _, r := range key {
		if r < 0x20 || r == 0x7f {
			return nil, errors.New("rhinapi: API key tidak valid")
		}
	}

	var client *http.Client
	if httpClient == nil {
		client = &http.Client{Timeout: defaultTimeout}
	} else {
		clone := *httpClient
		if clone.Timeout <= 0 {
			clone.Timeout = defaultTimeout
		}
		client = &clone
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return errRedirect
	}
	return &Client{
		baseURL:       strings.TrimRight(raw, "/"),
		key:           key,
		http:          client,
		customTimeout: httpClient != nil && httpClient.Timeout > 0,
	}, nil
}

// WithKey returns a shallow clone that sends another key (auth.key-status
// introspects the presented key). The original client is unchanged.
func (c *Client) WithKey(key string) (*Client, error) {
	if c == nil {
		return nil, ErrNotConfigured
	}
	key = strings.TrimSpace(key)
	for _, r := range key {
		if r < 0x20 || r == 0x7f {
			return nil, errors.New("rhinapi: API key tidak valid")
		}
	}
	clone := *c
	clone.key = key
	return &clone, nil
}

// Get performs one bounded GET JSON request against the configured service.
// It rejects unsafe routes, non-2xx responses, oversized/truncated/trailing or
// malformed JSON, and a success envelope without data.
func (c *Client) Get(ctx context.Context, route string, params url.Values, maxBytes int64, out any) (Meta, error) {
	if err := c.validateCall(ctx, route, maxBytes); err != nil {
		return Meta{}, err
	}
	resp, err := c.do(ctx, http.MethodGet, route, params, nil, maxBytes, "application/json", "", false)
	if err != nil {
		return Meta{}, err
	}
	if resp.status < 200 || resp.status > 299 {
		return Meta{}, parseHTTPError(resp.status, resp.body)
	}
	return decodeJSONEnvelope(resp.status, resp.body, out, false)
}

// GetBinary performs one bounded GET binary request. A 2xx body is accepted
// only with a declared image/audio/video/octet-stream content type and non-empty
// bytes; JSON/HTML error responses are rejected without echoing the body.
func (c *Client) GetBinary(ctx context.Context, route string, params url.Values, maxBytes int64) (Media, Meta, error) {
	if err := c.validateCall(ctx, route, maxBytes); err != nil {
		return Media{}, Meta{}, err
	}
	resp, err := c.do(ctx, http.MethodGet, route, params, nil, maxBytes, "*/*", "", false)
	if err != nil {
		return Media{}, Meta{}, err
	}
	if resp.status < 200 || resp.status > 299 {
		return Media{}, Meta{}, parseHTTPError(resp.status, resp.body)
	}
	return decodeBinaryResponse(resp.status, resp.header, resp.body, false)
}

// Post performs one bounded raw-octet-stream POST expecting a JSON envelope.
// Input overflow is rejected before any request. Any transport/read/parse/limit
// failure after the POST is marked OutcomeUnknown unless the service returned a
// valid typed error (whose retryable/outcome_unknown flags are preserved).
func (c *Client) Post(ctx context.Context, route string, params url.Values, data []byte, maxInput, maxOutput int64, out any) (Meta, error) {
	if err := c.validateCall(ctx, route, maxOutput); err != nil {
		return Meta{}, err
	}
	if maxInput <= 0 || maxInput == 1<<63-1 {
		return Meta{}, errors.New("rhinapi: maxInput tidak valid")
	}
	if int64(len(data)) > maxInput {
		return Meta{}, &Error{Code: "input_too_large"}
	}
	resp, err := c.do(ctx, http.MethodPost, route, params, data, maxOutput, "application/json", "application/octet-stream", true)
	if err != nil {
		return Meta{}, err
	}
	if resp.status < 200 || resp.status > 299 {
		return Meta{}, parseHTTPErrorPost(resp.status, resp.body)
	}
	return decodeJSONEnvelope(resp.status, resp.body, out, true)
}

// PostBinary performs one bounded raw-octet-stream POST expecting binary media.
// Its ambiguity and content-type rules match Post plus GetBinary.
func (c *Client) PostBinary(ctx context.Context, route string, params url.Values, data []byte, maxInput, maxOutput int64) (Media, Meta, error) {
	if err := c.validateCall(ctx, route, maxOutput); err != nil {
		return Media{}, Meta{}, err
	}
	if maxInput <= 0 || maxInput == 1<<63-1 {
		return Media{}, Meta{}, errors.New("rhinapi: maxInput tidak valid")
	}
	if int64(len(data)) > maxInput {
		return Media{}, Meta{}, &Error{Code: "input_too_large"}
	}
	resp, err := c.do(ctx, http.MethodPost, route, params, data, maxOutput, "*/*", "application/octet-stream", true)
	if err != nil {
		return Media{}, Meta{}, err
	}
	if resp.status < 200 || resp.status > 299 {
		return Media{}, Meta{}, parseHTTPErrorPost(resp.status, resp.body)
	}
	return decodeBinaryResponse(resp.status, resp.header, resp.body, true)
}

func (c *Client) validateCall(ctx context.Context, route string, maxBytes int64) error {
	if c == nil {
		return ErrNotConfigured
	}
	if ctx == nil {
		return errors.New("rhinapi: nil context")
	}
	if maxBytes <= 0 || maxBytes == 1<<63-1 {
		return errors.New("rhinapi: maxBytes tidak valid")
	}
	return validateRoute(route)
}

type httpResult struct {
	status int
	header http.Header
	body   []byte
}

// do runs request and reports whether the service itself worked: a refused
// input counts as an answer, a request the caller cancelled does not count.
func (c *Client) do(ctx context.Context, method, route string, params url.Values, data []byte, maxBytes int64, accept, contentType string, post bool) (*httpResult, error) {
	started := time.Now()
	res, err := c.request(ctx, method, route, params, data, maxBytes, accept, contentType, post)
	if c.OnCall != nil && !errors.Is(ctx.Err(), context.Canceled) {
		ok := err == nil && res.status < 500 && res.status != http.StatusUnauthorized && res.status != http.StatusTooManyRequests
		c.OnCall(ok, time.Since(started))
	}
	return res, err
}

// request is the single request/auth/redirect/read path shared by all methods.
func (c *Client) request(ctx context.Context, method, route string, params url.Values, data []byte, maxBytes int64, accept, contentType string, post bool) (*httpResult, error) {
	target := c.baseURL + route
	if q := params.Encode(); q != "" {
		target += "?" + q
	}
	var bodyReader io.Reader
	if method == http.MethodPost {
		bodyReader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bodyReader)
	if err != nil {
		return nil, &Error{Code: "invalid_request", cause: &scrubbedErr{err: err}}
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}

	client := c.http
	if !c.customTimeout {
		if _, ok := ctx.Deadline(); ok {
			// A caller deadline is the shared total budget; a per-request
			// http.Client timeout would shorten or reset it between calls.
			clone := *client
			clone.Timeout = 0
			client = &clone
		} else {
			timeout := defaultTimeout
			switch route {
			case "/v1/ai/video-enhance":
				timeout = 12 * time.Minute
			case "/v1/ai/video-compress":
				timeout = 5 * time.Minute
			case "/v1/ai/image-edit":
				timeout = imageEditTimeout
			}
			if timeout != defaultTimeout {
				// Long jobs keep their documented budget without mutating the shared client.
				clone := *client
				clone.Timeout = timeout
				client = &clone
			}
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		code := "transport_error"
		if errors.Is(err, errRedirect) {
			code = "redirect_blocked"
		}
		return nil, &Error{Code: code, OutcomeUnknown: post, cause: &scrubbedErr{err: err}}
	}
	defer resp.Body.Close()

	body, tooLarge, readErr := readBounded(resp.Body, maxBytes, resp.ContentLength)
	if readErr != nil {
		return nil, &Error{Code: "transport_error", OutcomeUnknown: post, cause: &scrubbedErr{err: readErr}}
	}
	if tooLarge {
		return nil, &Error{Status: resp.StatusCode, Code: "response_too_large", OutcomeUnknown: post}
	}
	return &httpResult{status: resp.StatusCode, header: resp.Header, body: body}, nil
}

func decodeJSONEnvelope(status int, body []byte, out any, outcomeUnknown bool) (Meta, error) {
	var env struct {
		Data json.RawMessage `json:"data"`
		Meta Meta            `json:"meta"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return Meta{}, &Error{Status: status, Code: "invalid_response", OutcomeUnknown: outcomeUnknown}
	}
	data := bytes.TrimSpace(env.Data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return Meta{}, &Error{Status: status, Code: "invalid_response", OutcomeUnknown: outcomeUnknown}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return Meta{}, &Error{Status: status, Code: "invalid_response", OutcomeUnknown: outcomeUnknown}
		}
	}
	return env.Meta, nil
}

func decodeBinaryResponse(status int, header http.Header, body []byte, outcomeUnknown bool) (Media, Meta, error) {
	ct := binaryContentType(header)
	if !allowedBinaryContentType(ct) {
		if e, ok := parseTypedHTTPError(status, body); ok {
			return Media{}, Meta{}, e
		}
		return Media{}, Meta{}, &Error{Status: status, Code: "invalid_response", OutcomeUnknown: outcomeUnknown}
	}
	if len(body) == 0 {
		return Media{}, Meta{}, &Error{Status: status, Code: "invalid_response", OutcomeUnknown: outcomeUnknown}
	}
	return Media{Data: body, ContentType: ct}, mediaMeta(header), nil
}

func binaryContentType(header http.Header) string {
	raw := header.Get("Content-Type")
	return strings.ToLower(strings.TrimSpace(strings.SplitN(raw, ";", 2)[0]))
}

func allowedBinaryContentType(ct string) bool {
	return strings.HasPrefix(ct, "image/") || strings.HasPrefix(ct, "audio/") ||
		strings.HasPrefix(ct, "video/") || ct == "application/octet-stream"
}

func mediaMeta(header http.Header) Meta {
	return Meta{
		RequestID:      header.Get("X-Request-ID"),
		Provider:       header.Get("X-Rhin-Provider"),
		Attempts:       parseAttempts(header.Get("X-Rhin-Attempts")),
		ProcessingTime: processingTime(header.Get("X-Rhin-Processing-Time")),
	}
}

func processingTime(value string) string {
	if value == "" || len(value) > 64 || strings.TrimSpace(value) != value {
		return ""
	}
	for i := range value {
		if value[i] < 0x20 || value[i] > 0x7e {
			return ""
		}
	}
	return value
}

func parseAttempts(raw string) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func validateRoute(route string) error {
	if route == "" || !strings.HasPrefix(route, "/") || strings.HasPrefix(route, "//") {
		return errors.New("rhinapi: route tidak valid")
	}
	if strings.ContainsAny(route, " ?#\\") {
		return errors.New("rhinapi: route tidak valid")
	}
	for _, r := range route {
		if r < 0x20 || r == 0x7f {
			return errors.New("rhinapi: route tidak valid")
		}
	}
	for _, seg := range strings.Split(route, "/") {
		decoded, err := url.PathUnescape(seg)
		if err != nil || decoded == "." || decoded == ".." ||
			strings.ContainsAny(decoded, "/\\?#") {
			return errors.New("rhinapi: route tidak valid")
		}
	}
	return nil
}

// maxReadAllocHint caps eager response buffering from an untrusted
// Content-Length; the byte bound is still enforced by LimitReader.
const maxReadAllocHint = 1 << 20

func readBounded(r io.Reader, maxBytes, contentLength int64) ([]byte, bool, error) {
	initialCap := 512
	if contentLength > 0 && maxBytes > 0 {
		hint := contentLength
		if hint > maxBytes {
			hint = maxBytes
		}
		if hint > maxReadAllocHint {
			hint = maxReadAllocHint
		}
		// One extra byte probes EOF for a truthful length without growing.
		initialCap = int(hint) + 1
	}
	data := make([]byte, 0, initialCap)
	bounded := io.LimitReader(r, maxBytes+1)
	for {
		if len(data) == cap(data) {
			data = append(data, 0)[:len(data)]
		}
		n, err := bounded.Read(data[len(data):cap(data)])
		data = data[:len(data)+n]
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, false, err
		}
		if int64(len(data)) > maxBytes {
			return nil, true, nil
		}
	}
	if int64(len(data)) > maxBytes {
		return nil, true, nil
	}
	return data, false, nil
}

func parseTypedHTTPError(status int, body []byte) (*Error, bool) {
	var env struct {
		Error *struct {
			Code           string `json:"code"`
			Retryable      bool   `json:"retryable"`
			OutcomeUnknown bool   `json:"outcome_unknown"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err == nil && env.Error != nil && knownErrorCode(env.Error.Code) {
		return &Error{
			Status:         status,
			Code:           env.Error.Code,
			Retryable:      env.Error.Retryable,
			OutcomeUnknown: env.Error.OutcomeUnknown,
		}, true
	}
	return nil, false
}

func parseHTTPError(status int, body []byte) error {
	if e, ok := parseTypedHTTPError(status, body); ok {
		return e
	}
	return &Error{Status: status, Code: "http_error"}
}

func parseHTTPErrorPost(status int, body []byte) error {
	if e, ok := parseTypedHTTPError(status, body); ok {
		return e
	}
	return &Error{Status: status, Code: "http_error", OutcomeUnknown: true}
}

// knownErrorCode mirrors the actual RhinAPI ErrorKind values so Error() can
// never echo an arbitrary upstream string from the error body.
func knownErrorCode(code string) bool {
	switch code {
	case "invalid_request", "not_found", "unsupported_capability", "unauthorized",
		"rate_limited", "upstream_unavailable", "upstream_invalid", "blocked", "internal_error",
		"method_not_allowed", "payload_too_large", "unsupported_media_type":
		return true
	default:
		return false
	}
}
