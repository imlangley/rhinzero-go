// Package upload implements a zero-dependency Cloudflare R2 (S3-compatible)
// uploader using AWS Signature Version 4, computed with stdlib crypto/hmac +
// crypto/sha256. Configuration maps 1:1 onto v1's R2_* environment contract.
package upload

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	r2Region  = "auto"
	r2Service = "s3"
)

// Config holds the R2 credentials/behaviour (v1 env: R2_*).
type Config struct {
	Enabled         bool
	AccountID       string
	AccessKeyID     string
	SecretAccessKey string
	Bucket          string
	PublicBaseURL   string // optional; when empty only PresignGetURL works
	SignedURLTTL    time.Duration
	MaxUploadBytes  int64 // derived from R2_MAX_UPLOAD_MB

	// Client overrides the http.Client used for Upload (tests inject httptest).
	Client *http.Client
	// Endpoint overrides https://<account_id>.r2.cloudflarestorage.com (tests).
	Endpoint string
	// Now overrides time.Now for signing (tests).
	Now func() time.Time
}

func (c Config) endpoint() string {
	if c.Endpoint != "" {
		return strings.TrimRight(c.Endpoint, "/")
	}
	return "https://" + c.AccountID + ".r2.cloudflarestorage.com"
}

func (c Config) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c Config) client() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	return http.DefaultClient
}

// validate reports whether the config carries enough credential material.
func (c Config) validate() error {
	if !c.Enabled {
		return errors.New("media upload: R2 is not enabled")
	}
	for name, val := range map[string]string{
		"R2_ACCOUNT_ID":        c.AccountID,
		"R2_ACCESS_KEY_ID":     c.AccessKeyID,
		"R2_SECRET_ACCESS_KEY": c.SecretAccessKey,
		"R2_BUCKET":            c.Bucket,
	} {
		if strings.TrimSpace(val) == "" {
			return fmt.Errorf("media upload: missing %s", name)
		}
	}
	return nil
}

// R2Uploader signs and issues PUT requests against Cloudflare R2.
type R2Uploader struct {
	cfg Config
}

// NewR2Uploader returns an uploader; it does not connect until Upload.
func NewR2Uploader(cfg Config) *R2Uploader {
	if cfg.SignedURLTTL <= 0 {
		cfg.SignedURLTTL = time.Hour
	}
	if cfg.MaxUploadBytes <= 0 {
		cfg.MaxUploadBytes = 512 << 20
	}
	return &R2Uploader{cfg: cfg}
}

// Config exposes the (normalized) configuration.
func (u *R2Uploader) Config() Config { return u.cfg }

// Result reports where an uploaded object can be reached.
type Result struct {
	Key       string
	PublicURL string // empty when PublicBaseURL is unset
	SignedURL string // presigned GET honoring SignedURLTTL
	URL       string // PublicURL if set, else SignedURL
}

// Upload PUTs body to <bucket>/<key> with SigV4 headers and enforces
// MaxUploadBytes before any network traffic.
func (u *R2Uploader) Upload(ctx context.Context, key, contentType string, body []byte) (Result, error) {
	if err := u.cfg.validate(); err != nil {
		return Result{}, err
	}
	if int64(len(body)) > u.cfg.MaxUploadBytes {
		return Result{}, fmt.Errorf("media upload: %d bytes exceeds R2_MAX_UPLOAD_MB limit (%d)", len(body), u.cfg.MaxUploadBytes)
	}
	sum := sha256.Sum256(body)
	payloadHash := hex.EncodeToString(sum[:])

	endpoint := u.cfg.endpoint()
	storagePath := storagePath(u.cfg.Bucket, key)
	req, err := http.NewRequest(http.MethodPut, endpoint+storagePath, bytes.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	req = req.WithContext(ctx)
	req.Header.Set("Content-Type", contentType)
	signRequest(req, u.cfg, payloadHash, u.cfg.now())

	resp, err := u.cfg.client().Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("media upload: R2 request failed: %w", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Result{}, fmt.Errorf("media upload: R2 upload failed with status %d", resp.StatusCode)
	}

	res := Result{Key: key}
	if u.cfg.PublicBaseURL != "" {
		res.PublicURL = strings.TrimRight(u.cfg.PublicBaseURL, "/") + "/" + encodeObjectKey(key)
	}
	if signed, err := u.PresignGetURL(key, u.cfg.now(), u.cfg.SignedURLTTL); err == nil {
		res.SignedURL = signed
	}
	if res.PublicURL != "" {
		res.URL = res.PublicURL
	} else {
		res.URL = res.SignedURL
	}
	return res, nil
}

// PresignGetURL builds a query-string SigV4 presigned GET URL valid for ttl.
func (u *R2Uploader) PresignGetURL(key string, now time.Time, ttl time.Duration) (string, error) {
	if err := u.cfg.validate(); err != nil {
		return "", err
	}
	if ttl <= 0 {
		return "", errors.New("media upload: presign TTL must be positive")
	}
	return presignGetURL(u.cfg, key, now, ttl), nil
}

// ---- SigV4 internals -------------------------------------------------------

func hmacSHA256(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	return m.Sum(nil)
}

func amzDate(t time.Time) (string, string) { // (amzDate, dateStamp)
	return t.UTC().Format("20060102T150405Z"), t.UTC().Format("20060102")
}

// encodePathSegment is AWS's strict URI-encoding (RFC 3986, unreserved chars).
func encodePathSegment(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '.', c == '_', c == '~':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func encodeObjectKey(key string) string {
	parts := strings.Split(key, "/")
	for i, p := range parts {
		parts[i] = encodePathSegment(p)
	}
	return strings.Join(parts, "/")
}

func storagePath(bucket, key string) string {
	return "/" + encodePathSegment(bucket) + "/" + encodeObjectKey(key)
}

// sortedLowerHeaders returns header pairs sorted by lowercase name.
func sortedLowerHeaders(h http.Header) [][2]string {
	pairs := make([][2]string, 0, len(h))
	for name, vals := range h {
		lower := strings.ToLower(name)
		for _, v := range vals {
			pairs = append(pairs, [2]string{lower, strings.Join(strings.Fields(v), " ")})
		}
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i][0] < pairs[j][0] })
	return pairs
}

// signRequest mutates req in place: adds x-amz-date, x-amz-content-sha256 and
// the Authorization header.
func signRequest(req *http.Request, cfg Config, payloadHash string, now time.Time) {
	amz, stamp := amzDate(now)
	host := req.URL.Host
	req.Header.Set("x-amz-date", amz)
	req.Header.Set("x-amz-content-sha256", payloadHash)
	req.Header.Set("Host", host)

	pairs := sortedLowerHeaders(req.Header)
	var canonicalHeaders strings.Builder
	signedNames := make([]string, 0, len(pairs))
	for _, p := range pairs {
		canonicalHeaders.WriteString(p[0] + ":" + p[1] + "\n")
		signedNames = append(signedNames, p[0])
	}
	signedHeaders := strings.Join(signedNames, ";")

	// Canonical query string: request URL, already percent-encoded; sort params.
	q := req.URL.Query()
	qKeys := make([]string, 0, len(q))
	for k := range q {
		qKeys = append(qKeys, k)
	}
	sort.Strings(qKeys)
	var qs strings.Builder
	for i, k := range qKeys {
		for _, v := range q[k] {
			if i > 0 || qs.Len() > 0 {
				qs.WriteByte('&')
			}
			qs.WriteString(encodePathSegment(k) + "=" + encodePathSegment(v))
		}
	}

	canonicalRequest := strings.Join([]string{
		req.Method,
		req.URL.EscapedPath(),
		qs.String(),
		canonicalHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	credentialScope := stamp + "/" + r2Region + "/" + r2Service + "/aws4_request"
	crSum := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amz,
		credentialScope,
		hex.EncodeToString(crSum[:]),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+cfg.SecretAccessKey), []byte(stamp))
	kRegion := hmacSHA256(kDate, []byte(r2Region))
	kService := hmacSHA256(kRegion, []byte(r2Service))
	kSigning := hmacSHA256(kService, []byte("aws4_request"))
	sig := hex.EncodeToString(hmacSHA256(kSigning, []byte(stringToSign)))

	req.Header.Set("Authorization",
		"AWS4-HMAC-SHA256 Credential="+cfg.AccessKeyID+"/"+credentialScope+
			", SignedHeaders="+signedHeaders+", Signature="+sig)
}

// presignGetURL builds a query-string SigV4 presigned GET URL.
func presignGetURL(cfg Config, key string, now time.Time, ttl time.Duration) string {
	amz, stamp := amzDate(now)
	credentialScope := stamp + "/" + r2Region + "/" + r2Service + "/aws4_request"
	expires := int64(ttl / time.Second)
	if expires < 1 {
		expires = 1
	}

	host := cfg.endpoint()
	u, err := url.Parse(host + storagePath(cfg.Bucket, key))
	if err != nil {
		return ""
	}

	credential := cfg.AccessKeyID + "/" + credentialScope
	params := url.Values{
		"X-Amz-Algorithm":     {"AWS4-HMAC-SHA256"},
		"X-Amz-Credential":    {credential},
		"X-Amz-Date":          {amz},
		"X-Amz-Expires":       {fmt.Sprintf("%d", expires)},
		"X-Amz-SignedHeaders": {"host"},
	}
	// Canonical query string with AWS strict encoding and sorted keys.
	qKeys := make([]string, 0, len(params)+1)
	for k := range params {
		qKeys = append(qKeys, k)
	}
	sort.Strings(qKeys)
	var qs strings.Builder
	for i, k := range qKeys {
		for _, v := range params[k] {
			if i > 0 || qs.Len() > 0 {
				qs.WriteByte('&')
			}
			qs.WriteString(encodePathSegment(k) + "=" + encodePathSegment(v))
		}
	}

	canonicalRequest := strings.Join([]string{
		http.MethodGet,
		u.EscapedPath(),
		qs.String(),
		"host:" + u.Host + "\n",
		"host",
		"UNSIGNED-PAYLOAD",
	}, "\n")

	crSum := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amz,
		credentialScope,
		hex.EncodeToString(crSum[:]),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+cfg.SecretAccessKey), []byte(stamp))
	kRegion := hmacSHA256(kDate, []byte(r2Region))
	kService := hmacSHA256(kRegion, []byte(r2Service))
	kSigning := hmacSHA256(kService, []byte("aws4_request"))
	sig := hex.EncodeToString(hmacSHA256(kSigning, []byte(stringToSign)))

	q := u.Query()
	for k, vs := range params {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	q.Set("X-Amz-Signature", sig)
	u.RawQuery = q.Encode()
	return u.String()
}
