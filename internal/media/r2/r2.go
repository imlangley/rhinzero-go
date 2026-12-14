// Package r2 is the Cloudflare R2 (S3 SigV4) uploader behind an explicit
// operator opt-in, ported from v1 toolkit/storage/r2.js. It signs a PUT with
// the AWS4-HMAC-SHA256 scheme and, for a private object, returns a presigned
// GET URL. No AWS SDK: stdlib crypto/hmac + net/http only.
//
// The endpoint is always derived from a Cloudflare-shaped R2_ACCOUNT_ID; it is
// never taken from a caller-supplied URL. R2_BACKUP_ENABLED is deliberately not
// modeled: there is no automatic live-data backup consumer in this bot, so an
// operator setting it does nothing.
package r2

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/media"
)

const (
	region          = "auto"
	service         = "s3"
	unsignedPayload = "UNSIGNED-PAYLOAD"
	// maxPresignSeconds is the SigV4 / R2 presigned-URL ceiling (7 days).
	maxPresignSeconds = 7 * 24 * 60 * 60
	defaultKeyPrefix  = "delivery"
	maxKeyLength      = 900
	maxKeySegment     = 120
	// defaultUploadTimeout bounds a single upload when the caller's context
	// carries no deadline, so a background context cannot hang forever.
	defaultUploadTimeout = 60 * time.Second
	// defaultReadTimeout is the same bound for one list page or object GET.
	defaultReadTimeout = 60 * time.Second
	// maxListPageSize is the S3 ListObjectsV2 per-page ceiling.
	maxListPageSize = 1000
	// maxListXMLBytes bounds one list response before it is parsed.
	maxListXMLBytes = 4 << 20
	// defaultListPages matches v1's listObjects page cap.
	defaultListPages = 20
)

// ErrUnavailable is the typed "no usable R2 configuration" error. A caller
// validates Configured(env) before doing work, so this error is a programming
// guard, never a mid-flight failure that could trigger a partial refund.
var ErrUnavailable = errors.New("r2: not configured (R2_ENABLED plus R2_ACCOUNT_ID/ACCESS_KEY_ID/SECRET_ACCESS_KEY/BUCKET required)")

var accountIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// prefixSplitPattern splits object-key prefixes on runs of / or \. It is a
// constant pattern, compiled once instead of on every sanitizePrefix call.
var prefixSplitPattern = regexp.MustCompile(`[\\/]+`)

// Configured reports whether env carries a complete, usable R2 configuration.
// It is the single predicate behind New()/Client.Configured(), so a parent
// command can check it before starting work (mirrors tts.Client.Configured).
// It never performs I/O.
func Configured(env config.Env) bool {
	_, ok := resolveConfig(env)
	return ok
}

// resolveConfig is the one place that decides "usable R2". It returns the
// account-derived endpoint only when every prerequisite is present and the
// derived public base URL (if any) is well-formed. A malformed public base or
// bucket makes the client fail closed rather than silently upload.
func resolveConfig(env config.Env) (string, bool) {
	acct := strings.ToLower(strings.TrimSpace(env.R2AccountID))
	// Cloudflare account ids are exactly 32 lowercase hex chars; the shape check
	// is what keeps a guessed/hostile account string out of the endpoint host.
	if !env.R2Enabled || len(acct) != 32 || !accountIDPattern.MatchString(acct) {
		return "", false
	}
	if strings.TrimSpace(env.R2AccessKeyID) == "" ||
		strings.TrimSpace(env.R2SecretAccessKey) == "" ||
		strings.TrimSpace(env.R2Bucket) == "" {
		return "", false
	}
	if !validPublicBaseURL(env.R2PublicBaseURL) {
		return "", false
	}
	return "https://" + acct + ".r2.cloudflarestorage.com", true
}

// validPublicBaseURL accepts "" (unset: presigned URLs used instead) or an
// https URL with a host, no embedded credentials, and no query/fragment.
func validPublicBaseURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return false
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	return true
}

// Client uploads objects to one bucket. The zero value is disabled.
type Client struct {
	enabled         bool
	accountID       string
	accessKeyID     string
	secretAccessKey string
	bucket          string
	publicBaseURL   string
	signedURLTTL    int
	maxBytes        int64
	endpoint        string // https://<accountID>.r2.cloudflarestorage.com
	http            *http.Client
	uploadTimeout   time.Duration
	now             func() time.Time
	rand            io.Reader
}

// New builds a Client from operator env. Uploads stay disabled until every
// prerequisite is present, so nothing reaches the network by default.
func New(env config.Env) *Client {
	return newClient(env, nil, time.Now, rand.Reader)
}

// newClient is the private seam used by tests to inject a fake transport, a
// fixed clock and a deterministic random source.
func newClient(env config.Env, base *http.Client, now func() time.Time, r io.Reader) *Client {
	if now == nil {
		now = time.Now
	}
	if r == nil {
		r = rand.Reader
	}
	acct := strings.ToLower(strings.TrimSpace(env.R2AccountID))
	c := &Client{
		accountID:       acct,
		accessKeyID:     strings.TrimSpace(env.R2AccessKeyID),
		secretAccessKey: strings.TrimSpace(env.R2SecretAccessKey),
		bucket:          strings.TrimSpace(env.R2Bucket),
		publicBaseURL:   strings.TrimSuffix(strings.TrimSpace(env.R2PublicBaseURL), "/"),
		signedURLTTL:    clampTTL(env.R2SignedURLTTL),
		maxBytes:        int64(env.R2MaxUploadMB) << 20, // 0 stays 0: refuse all (put guards it)
		now:             now,
		rand:            r,
		uploadTimeout:   defaultUploadTimeout,
	}
	if endpoint, ok := resolveConfig(env); ok {
		c.enabled = true
		c.endpoint = endpoint
	}
	c.http = tools.NewPublicHTTPClient(base)
	// A signed request must never be replayed at another host: refuse every
	// redirect instead of re-sending the Authorization header down a hop.
	c.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

// Configured reports whether this client will upload (mirrors
// tts.Client.Configured). Callers must check it before doing work so an
// unconfigured store never surfaces as a mid-operation failure.
func (c *Client) Configured() bool { return c != nil && c.enabled }

// Upload stores data under the "delivery" prefix and returns a usable URL: the
// public base URL when one is configured, otherwise a presigned GET URL. The
// object stays private in R2 unless the operator has configured a public base.
// The returned URL may embed credentials; callers must not log it.
func (c *Client) Upload(ctx context.Context, data []byte, mime string) (string, error) {
	return c.put(ctx, data, mime, defaultKeyPrefix, c.publicBaseURL != "")
}

// UploadSticker stores a bot-produced sticker. It publishes publicly only when
// R2_PUBLIC_STICKERS is on; otherwise it returns a private presigned URL, so a
// sticker is never made public without the operator's opt-in.
func (c *Client) UploadSticker(ctx context.Context, env config.Env, data []byte, mime string) (string, error) {
	return c.put(ctx, data, mime, "stickers", env.R2PublicStickers)
}

// Close releases idle keep-alive connections. It is a no-op on a nil client and
// safe to call once at shutdown; the parent keeps one client, so it need not be
// called per upload.
func (c *Client) Close() {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

func (c *Client) put(ctx context.Context, data []byte, mime, prefix string, public bool) (string, error) {
	if !c.Configured() {
		return "", ErrUnavailable
	}
	if len(data) == 0 {
		return "", errors.New("r2: refusing to upload empty data")
	}
	if c.maxBytes <= 0 {
		// Belt-and-braces: a directly-built Client with no bound must fail closed.
		return "", errors.New("r2: no upload size budget configured")
	}
	if int64(len(data)) > c.maxBytes {
		return "", fmt.Errorf("r2: upload %w", media.TooLarge(uint64(len(data)), c.maxBytes))
	}
	// Own a short budget so a background/root context cannot hang the upload
	// forever; fail before generating a key or opening a connection.
	timeout := c.uploadTimeout
	if timeout <= 0 {
		timeout = defaultUploadTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	now := c.now()
	// A random-source failure must surface as an error, never panic.
	key, err := buildObjectKey(c.rand, now, prefix, fileNameForMime(mime))
	if err != nil {
		return "", fmt.Errorf("r2: %w", err)
	}
	payloadHash := sha256Hex(data)

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.objectURL(key), bytes.NewReader(data))
	if err != nil {
		return "", errors.New("r2: build request failed")
	}
	for name, value := range c.sign(methodPut, key, nil, payloadHash, now, map[string]string{"content-type": contentType(mime)}) {
		req.Header.Set(name, value)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// Keep the generic message but preserve the cause for errors.Is/As; the
		// wrapped *url.Error would echo the signed URL, so only wrap a sanitized
		// cause. Context deadline/cancel wins so callers can detect timeout.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		return "", fmt.Errorf("r2: upload request failed: %w", sanitizeTransportErr(err))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16)) // bounded drain for reuse
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Never echo the body: a 403 can carry the key or request text.
		return "", fmt.Errorf("r2: upload failed: HTTP %d", resp.StatusCode)
	}
	if public && c.publicBaseURL != "" {
		return c.publicBaseURL + "/" + encodeObjectKey(key), nil
	}
	return c.presignGET(key, c.signedURLTTL, now), nil
}

const methodPut = "PUT"

func (c *Client) objectURL(key string) string {
	return c.endpoint + storagePath(c.bucket, key)
}

func (c *Client) host() string {
	return strings.TrimPrefix(c.endpoint, "https://")
}

// sign builds the SigV4 headers for one object request. The canonical request
// includes "host" (which net/http sets from the URL), so the map returned here
// omits it.
func (c *Client) sign(method, key string, query []kv, payloadHash string, now time.Time, headers map[string]string) map[string]string {
	return c.signURI(method, storagePath(c.bucket, key), query, payloadHash, now, headers)
}

// signURI is sign for an explicit canonical URI. A bucket-level LIST must sign
// `/<bucket>` (storagePath with an empty key would add a trailing slash and
// break the signature).
func (c *Client) signURI(method, uri string, query []kv, payloadHash string, now time.Time, headers map[string]string) map[string]string {
	amzDate, dateStamp := formatAmzDate(now)
	host := c.host()
	signing := make(map[string]string, len(headers)+3)
	for k, v := range headers {
		signing[k] = v
	}
	signing["host"] = host
	signing["x-amz-content-sha256"] = payloadHash
	signing["x-amz-date"] = amzDate

	canonical, signedHeaders := canonicalRequest(method, uri, query, signing, payloadHash)
	scope := dateStamp + "/" + region + "/" + service + "/aws4_request"
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	sig := hex.EncodeToString(hmacSum(signingKey(c.secretAccessKey, dateStamp), []byte(stringToSign)))

	out := make(map[string]string, len(headers)+3)
	for k, v := range headers {
		out[k] = v
	}
	out["x-amz-content-sha256"] = payloadHash
	out["x-amz-date"] = amzDate
	out["Authorization"] = "AWS4-HMAC-SHA256 Credential=" + c.accessKeyID + "/" + scope +
		", SignedHeaders=" + signedHeaders + ", Signature=" + sig
	return out
}

// presignGET builds a presigned GET URL for key. The URL embeds the signing
// credential in its query string; callers must not log it.
func (c *Client) presignGET(key string, expires int, now time.Time) string {
	amzDate, dateStamp := formatAmzDate(now)
	scope := dateStamp + "/" + region + "/" + service + "/aws4_request"
	query := []kv{
		{"X-Amz-Algorithm", "AWS4-HMAC-SHA256"},
		{"X-Amz-Credential", c.accessKeyID + "/" + scope},
		{"X-Amz-Date", amzDate},
		{"X-Amz-Expires", strconv.Itoa(expires)},
		{"X-Amz-SignedHeaders", "host"},
	}
	canonical, _ := canonicalRequest("GET", storagePath(c.bucket, key), query, map[string]string{"host": c.host()}, unsignedPayload)
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	sig := hex.EncodeToString(hmacSum(signingKey(c.secretAccessKey, dateStamp), []byte(stringToSign)))
	query = append(query, kv{"X-Amz-Signature", sig})
	return c.endpoint + storagePath(c.bucket, key) + "?" + buildQuery(query)
}

// ListPrefix returns every object key under prefix (S3 ListObjectsV2). It
// paginates on NextContinuationToken and fails closed instead of returning a
// short list: a truncated page without a token, or more pages than maxPages,
// is an error. maxKeys is clamped to the S3 per-page ceiling, maxPages to
// defaultListPages*2 so an operator cap can never become unbounded work.
func (c *Client) ListPrefix(ctx context.Context, prefix string, maxKeys, maxPages int) ([]string, error) {
	if !c.Configured() {
		return nil, ErrUnavailable
	}
	if maxKeys <= 0 || maxKeys > maxListPageSize {
		maxKeys = maxListPageSize
	}
	if maxPages <= 0 {
		maxPages = defaultListPages
	}
	if maxPages > 2*defaultListPages {
		maxPages = 2 * defaultListPages
	}
	prefix = strings.TrimSpace(prefix)
	if strings.ContainsAny(prefix, "\x00\\") {
		return nil, errors.New("r2: invalid list prefix")
	}
	ctx, cancel := context.WithTimeout(ctx, defaultReadTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	uri := "/" + encodeSegment(c.bucket)
	totalCap := maxKeys * maxPages
	keys := make([]string, 0, min(maxKeys, 1024))
	token := ""
	for page := 0; page < maxPages; page++ {
		query := []kv{{"list-type", "2"}, {"max-keys", strconv.Itoa(maxKeys)}}
		if prefix != "" {
			query = append(query, kv{"prefix", prefix})
		}
		if token != "" {
			query = append(query, kv{"continuation-token", token})
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+uri+"?"+buildQuery(query), nil)
		if err != nil {
			return nil, errors.New("r2: build list request failed")
		}
		for name, value := range c.signURI(http.MethodGet, uri, query, unsignedPayload, c.now(), nil) {
			req.Header.Set(name, value)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, fmt.Errorf("r2: list request failed: %w", sanitizeTransportErr(err))
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxListXMLBytes+1))
		_ = resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("r2: list failed: HTTP %d", resp.StatusCode)
		}
		if readErr != nil {
			return nil, fmt.Errorf("r2: read list response: %w", readErr)
		}
		if len(body) > maxListXMLBytes {
			return nil, fmt.Errorf("r2: list response too large: %w", media.AtLeast(uint64(len(body)), maxListXMLBytes))
		}
		var result listBucketResult
		if err := xml.Unmarshal(body, &result); err != nil {
			return nil, errors.New("r2: invalid list response")
		}
		for _, obj := range result.Contents {
			if obj.Key == "" {
				continue
			}
			if len(keys) >= totalCap {
				return nil, fmt.Errorf("r2: list exceeds %d keys", totalCap)
			}
			keys = append(keys, obj.Key)
		}
		if !result.IsTruncated {
			return keys, nil
		}
		if result.NextContinuationToken == "" {
			return nil, errors.New("r2: truncated list without continuation token")
		}
		token = result.NextContinuationToken
	}
	return nil, fmt.Errorf("r2: list pagination exceeded %d pages", maxPages)
}

type listBucketResult struct {
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
	Contents              []struct {
		Key string `xml:"Key"`
	} `xml:"Contents"`
}

// GetObject reads one archived object into memory. The key must stay inside the
// "stickers/" namespace. A signed header GET is used (no presigned URL exists to
// leak); redirects are refused by the client and no URL/body is ever echoed in
// an error. Content-Length is checked before the body, the read is capped at
// maxBytes+1, and a short body is an error rather than truncated success.
func (c *Client) GetObject(ctx context.Context, key string, maxBytes int64) ([]byte, error) {
	if !c.Configured() {
		return nil, ErrUnavailable
	}
	if err := validArchiveKey(key); err != nil {
		return nil, err
	}
	if maxBytes <= 0 {
		return nil, errors.New("r2: get needs a positive byte limit")
	}
	ctx, cancel := context.WithTimeout(ctx, defaultReadTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.objectURL(key), nil)
	if err != nil {
		return nil, errors.New("r2: build get request failed")
	}
	for name, value := range c.sign(http.MethodGet, key, nil, unsignedPayload, c.now(), nil) {
		req.Header.Set(name, value)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("r2: get request failed: %w", sanitizeTransportErr(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return nil, fmt.Errorf("r2: get failed: HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength == 0 {
		return nil, errors.New("r2: get returned an empty object")
	}
	if resp.ContentLength > maxBytes {
		return nil, fmt.Errorf("r2: object too large: %w", media.TooLarge(uint64(resp.ContentLength), maxBytes))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("r2: read object response: %w", err)
	}
	if len(data) == 0 {
		return nil, errors.New("r2: get returned an empty object")
	}
	if int64(len(data)) > maxBytes {
		// Content-Length was unknown or lied; the read length is the minimum
		// actual size that proves the object is over the bound.
		return nil, fmt.Errorf("r2: object too large: %w", media.AtLeast(uint64(len(data)), maxBytes))
	}
	if resp.ContentLength >= 0 && int64(len(data)) != resp.ContentLength {
		return nil, errors.New("r2: object body length does not match Content-Length")
	}
	return data, nil
}

// validArchiveKey keeps a read inside the sticker archive: no absolute paths,
// no traversal/empty segments, bounded length, and the one known prefix.
func validArchiveKey(key string) error {
	if len(key) == 0 || len(key) > maxKeyLength || !strings.HasPrefix(key, "stickers/") {
		return errors.New("r2: invalid archive object key")
	}
	if strings.ContainsAny(key, "\x00\\") {
		return errors.New("r2: invalid archive object key")
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return errors.New("r2: invalid archive object key")
		}
	}
	return nil
}

func clampTTL(seconds int) int {
	if seconds <= 0 {
		return 3600
	}
	if seconds > maxPresignSeconds {
		return maxPresignSeconds
	}
	return seconds
}

// ── SigV4 primitives (kept in lockstep with v1 toolkit/storage/r2.js) ────────

type kv struct{ k, v string }

func signingKey(secret, dateStamp string) []byte {
	kDate := hmacSum([]byte("AWS4"+secret), []byte(dateStamp))
	kRegion := hmacSum(kDate, []byte(region))
	kService := hmacSum(kRegion, []byte(service))
	return hmacSum(kService, []byte("aws4_request"))
}

func hmacSum(key, data []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write(data)
	return h.Sum(nil)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func formatAmzDate(t time.Time) (amzDate, dateStamp string) {
	utc := t.UTC()
	amzDate = utc.Format("20060102T150405Z")
	return amzDate, amzDate[:8]
}

func canonicalRequest(method, uri string, query []kv, headers map[string]string, payloadHash string) (string, string) {
	normalized := normalizeHeaders(headers)
	var ch strings.Builder
	names := make([]string, 0, len(normalized))
	for _, h := range normalized {
		ch.WriteString(h.k)
		ch.WriteByte(':')
		ch.WriteString(h.v)
		ch.WriteByte('\n')
		names = append(names, h.k)
	}
	signedHeaders := strings.Join(names, ";")
	canonical := strings.ToUpper(method) + "\n" + uri + "\n" + buildQuery(query) + "\n" +
		ch.String() + "\n" + signedHeaders + "\n" + payloadHash
	return canonical, signedHeaders
}

func normalizeHeaders(headers map[string]string) []kv {
	out := make([]kv, 0, len(headers))
	for name, value := range headers {
		out = append(out, kv{strings.ToLower(name), strings.Join(strings.Fields(value), " ")})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].k < out[j].k })
	return out
}

func buildQuery(params []kv) string {
	sorted := append([]kv(nil), params...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].k != sorted[j].k {
			return sorted[i].k < sorted[j].k
		}
		return sorted[i].v < sorted[j].v
	})
	parts := make([]string, 0, len(sorted))
	for _, p := range sorted {
		parts = append(parts, encodeSegment(p.k)+"="+encodeSegment(p.v))
	}
	return strings.Join(parts, "&")
}

func storagePath(bucket, key string) string {
	return "/" + encodeSegment(bucket) + "/" + encodeObjectKey(key)
}

func encodeObjectKey(key string) string {
	segments := strings.Split(key, "/")
	for i, s := range segments {
		segments[i] = encodeSegment(s)
	}
	return strings.Join(segments, "/")
}

// encodeSegment matches JS encodeURIComponent: unreserved A-Za-z0-9 - _ . ~ are
// kept literally, everything else becomes %XX uppercase (UTF-8 bytes).
func encodeSegment(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		const hexDigits = "0123456789ABCDEF"
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&0x0f])
	}
	return b.String()
}

// sanitizeKeySegment mirrors v1's path-safe segment: runs of disallowed bytes
// collapse to a single "-", leading/trailing "-" are trimmed, and "."/".." or
// empty become "file". NFKD normalization is omitted: these names are ASCII
// media extensions, for which NFKD is a no-op.
func sanitizeKeySegment(value string) string {
	s := strings.ReplaceAll(value, "\\", "/")
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	var b strings.Builder
	prevDash := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
			prevDash = c == '-'
			continue
		}
		if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	segment := strings.Trim(b.String(), "-")
	if len(segment) > maxKeySegment {
		segment = segment[:maxKeySegment]
	}
	if segment == "" || segment == "." || segment == ".." {
		return "file"
	}
	return segment
}

func sanitizePrefix(prefix string) string {
	if prefix == "" {
		prefix = "misc"
	}
	parts := prefixSplitPattern.Split(prefix, -1)
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		// sanitizeKeySegment already maps "."/".." to "file", so a dotted
		// segment can never escape the prefix (matches v1's trailing replace).
		if seg := sanitizeKeySegment(part); seg != "" {
			out = append(out, seg)
		}
	}
	if len(out) == 0 {
		return "misc"
	}
	return strings.Join(out, "/")
}

// buildObjectKey is v1's random key: <prefix>/<yyyy>/<mm>/<dd>/<hex>-<name>.
// A random-source failure is returned as an error, never a panic.
func buildObjectKey(r io.Reader, now time.Time, prefix, fileName string) (string, error) {
	safePrefix := sanitizePrefix(prefix)
	safeName := sanitizeKeySegment(fileName)
	datePath := now.UTC().Format("2006/01/02")
	buf := make([]byte, 12)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", fmt.Errorf("random source failed: %w", err)
	}
	key := safePrefix + "/" + datePath + "/" + hex.EncodeToString(buf) + "-" + safeName
	if len(key) > maxKeyLength {
		key = key[:maxKeyLength]
	}
	return key, nil
}

// sanitizeTransportErr replaces a *url.Error (which embeds the signed request
// URL and thus the credential) with its underlying cause, preserving the chain
// for errors.Is/As without leaking the URL.
func sanitizeTransportErr(err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		return uerr.Err
	}
	return err
}

func fileNameForMime(mime string) string {
	return "upload." + extensionForMime(mime)
}

func extensionForMime(mime string) string {
	switch strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0])) {
	case "image/jpeg", "image/jpg":
		return "jpg"
	case "image/png":
		return "png"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	default:
		return "bin"
	}
}

func contentType(mime string) string {
	if m := strings.TrimSpace(mime); m != "" {
		return m
	}
	return "application/octet-stream"
}
