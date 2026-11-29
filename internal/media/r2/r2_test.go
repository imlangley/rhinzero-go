package r2

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
)

// Golden values were produced by running the sibling v1
// toolkit/storage/r2.js (read-only) with fake credentials and a fixed clock at
// 2026-11-13T00:00:00Z. They are the contract this port must reproduce byte for
// byte; see plans/PROGRESS.md for the generator.
const (
	goldenAccount  = "0123456789abcdef0123456789abcdef"
	goldenAccess   = "AKIDEXAMPLE"
	goldenSecret   = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
	goldenKey      = "delivery/2026/11/13/00112233445566778899aabb-source.png"
	goldenBody     = "hello-r2-vector"
	goldenPutSig   = "d555684205500073e97b8b96c1279525634e4493c071416ec135c8fa927e126b"
	goldenGetSig   = "860af3d6b76b9232bf674331f3409586de669475a23c67cf00b8b58ede95669e"
	goldenHost     = goldenAccount + ".r2.cloudflarestorage.com"
	goldenEndpoint = "https://" + goldenHost
)

func fixedNow() time.Time { return time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC) }

// goldenRand is the 12-byte source that yields the golden object-key suffix
// "00112233445566778899aabb". Each test gets its own reader over the same bytes.
func goldenRand() io.Reader {
	return bytes.NewReader([]byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb})
}

func goldenEnv() config.Env {
	return config.Env{
		R2Enabled:         true,
		R2AccountID:       goldenAccount,
		R2AccessKeyID:     goldenAccess,
		R2SecretAccessKey: goldenSecret,
		R2Bucket:          "rhinzero",
		R2PublicBaseURL:   "https://storage.langley.page",
		R2SignedURLTTL:    3600,
		R2MaxUploadMB:     512,
	}
}

func newTestClient(env config.Env, rt http.RoundTripper, r io.Reader) *Client {
	return newClient(env, &http.Client{Transport: rt}, fixedNow, r)
}

// TestSigV4PutMatchesNodeSource pins the exact Authorization header and signed
// headers the v1 R2 client produces.
func TestSigV4PutMatchesNodeSource(t *testing.T) {
	var got http.Header
	var gotURL string
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		got = req.Header.Clone()
		gotURL = req.URL.String()
		return resp(200, nil), nil
	})
	// Use an explicit key so the signature is deterministic (no random key).
	c := newTestClient(goldenEnv(), rt, goldenRand())
	sum := sha256.Sum256([]byte(goldenBody))
	headers := c.sign(methodPut, goldenKey, nil, hex.EncodeToString(sum[:]), fixedNow(), map[string]string{"content-type": "image/png"})

	if headers["Authorization"] != "AWS4-HMAC-SHA256 Credential="+goldenAccess+
		"/20261113/auto/s3/aws4_request, SignedHeaders=content-type;host;x-amz-content-sha256;x-amz-date, Signature="+goldenPutSig {
		t.Fatalf("Authorization mismatch:\n got %q", headers["Authorization"])
	}
	if headers["x-amz-date"] != "20261113T000000Z" {
		t.Fatalf("x-amz-date = %q", headers["x-amz-date"])
	}
	if headers["x-amz-content-sha256"] != hex.EncodeToString(sum[:]) {
		t.Fatalf("content sha = %q", headers["x-amz-content-sha256"])
	}
	// The signed request actually carries those headers over the wire.
	if _, err := c.Upload(context.Background(), []byte(goldenBody), "image/png"); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if got.Get("Authorization") == "" || !strings.Contains(gotURL, goldenEndpoint) {
		t.Fatalf("request not sent as expected: url=%s auth=%q", gotURL, got.Get("Authorization"))
	}
}

// TestPresignGetMatchesNodeSource pins the presigned GET query and signature.
func TestPresignGetMatchesNodeSource(t *testing.T) {
	c := newTestClient(goldenEnv(), roundTripFunc(func(*http.Request) (*http.Response, error) {
		return resp(200, nil), nil
	}), goldenRand())
	url := c.presignGET(goldenKey, 3600, fixedNow())
	want := goldenEndpoint + "/rhinzero/" + goldenKey +
		"?X-Amz-Algorithm=AWS4-HMAC-SHA256" +
		"&X-Amz-Credential=" + goldenAccess + "%2F20261113%2Fauto%2Fs3%2Faws4_request" +
		"&X-Amz-Date=20261113T000000Z&X-Amz-Expires=3600" +
		"&X-Amz-Signature=" + goldenGetSig +
		"&X-Amz-SignedHeaders=host"
	if url != want {
		t.Fatalf("presigned URL mismatch:\n got  %s\n want %s", url, want)
	}
}

// TestObjectKeyMatchesSource pins the deterministic key layout.
func TestObjectKeyMatchesSource(t *testing.T) {
	key, err := buildObjectKey(goldenRand(), fixedNow(), "delivery", "My Pic (1).PNG")
	if err != nil {
		t.Fatalf("buildObjectKey: %v", err)
	}
	want := "delivery/2026/11/13/00112233445566778899aabb-My-Pic-1-.PNG"
	if key != want {
		t.Fatalf("object key = %q, want %q", key, want)
	}
}

// TestSanitizeMatchesSource pins the path-safety rules (no escape via "../").
func TestSanitizeMatchesSource(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"My Pic (1).PNG", "My-Pic-1-.PNG"},
		{"a/../../etc/passwd", "passwd"},
		{"..", "file"},
		{"", "file"},
	} {
		if got := sanitizeKeySegment(tc.in); got != tc.want {
			t.Errorf("sanitizeKeySegment(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, tc := range []struct{ in, want string }{
		{"image-edit", "image-edit"},
		{"a//b/../c", "a/b/file/c"}, // v1 splits on /+ then sanitizes each segment
		{"", "misc"},
	} {
		if got := sanitizePrefix(tc.in); got != tc.want {
			t.Errorf("sanitizePrefix(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestEncodeMatchesEncodeURIComponent checks the percent-encoding contract with
// a value whose canonical form was verified against encodeObjectKey in v1.
func TestEncodeMatchesEncodeURIComponent(t *testing.T) {
	if got := encodeObjectKey("a b/c+d~e.png"); got != "a%20b/c%2Bd~e.png" {
		t.Fatalf("encodeObjectKey = %q", got)
	}
	if got := storagePath("rhinzero", "a b/c+d.png"); got != "/rhinzero/a%20b/c%2Bd.png" {
		t.Fatalf("storagePath = %q", got)
	}
}

// TestDisabledGuards proves nothing uploads until R2_ENABLED + all credentials
// are present, and that a non-Cloudflare account id shape is refused.
func TestDisabledGuards(t *testing.T) {
	cases := map[string]config.Env{
		"flag off":          {R2Enabled: false, R2AccountID: goldenAccount, R2AccessKeyID: goldenAccess, R2SecretAccessKey: goldenSecret, R2Bucket: "b"},
		"missing secret":    {R2Enabled: true, R2AccountID: goldenAccount, R2AccessKeyID: goldenAccess, R2Bucket: "b"},
		"bad account shape": {R2Enabled: true, R2AccountID: "not-a-hex-id", R2AccessKeyID: goldenAccess, R2SecretAccessKey: goldenSecret, R2Bucket: "b"},
		"missing bucket":    {R2Enabled: true, R2AccountID: goldenAccount, R2AccessKeyID: goldenAccess, R2SecretAccessKey: goldenSecret},
	}
	for name, env := range cases {
		var called bool
		c := newTestClient(env, roundTripFunc(func(*http.Request) (*http.Response, error) {
			called = true
			return resp(200, nil), nil
		}), goldenRand())
		if c.Configured() {
			t.Errorf("%s: client unexpectedly configured", name)
		}
		if _, err := c.Upload(context.Background(), []byte("x"), "image/png"); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: upload error = %v, want ErrUnavailable", name, err)
		}
		if called {
			t.Errorf("%s: disabled client issued a request", name)
		}
	}
}

// TestUploadEnforcesMaxBytes: oversize input must be refused before any request.
func TestUploadEnforcesMaxBytes(t *testing.T) {
	env := goldenEnv()
	env.R2MaxUploadMB = 1
	var called bool
	c := newTestClient(env, roundTripFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return resp(200, nil), nil
	}), goldenRand())
	if _, err := c.Upload(context.Background(), make([]byte, (1<<20)+1), "image/png"); err == nil {
		t.Fatal("oversize upload should fail")
	}
	if called {
		t.Fatal("oversize upload reached the network")
	}
}

// TestUploadReturnsPublicOrSignedURL: a public base URL yields the public link;
// without one, the (private) result is a presigned GET URL.
func TestUploadReturnsPublicOrSignedURL(t *testing.T) {
	c := newTestClient(goldenEnv(), roundTripFunc(func(*http.Request) (*http.Response, error) {
		return resp(200, nil), nil
	}), goldenRand())
	url, err := c.Upload(context.Background(), []byte(goldenBody), "image/png")
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	// v1 getPublicUrl() is <base>/<key> with NO bucket segment.
	if !strings.HasPrefix(url, "https://storage.langley.page/delivery/") {
		t.Fatalf("public url = %q", url)
	}

	env := goldenEnv()
	env.R2PublicBaseURL = ""
	c2 := newTestClient(env, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return resp(200, nil), nil
	}), goldenRand())
	url2, err := c2.Upload(context.Background(), []byte(goldenBody), "image/png")
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if !strings.Contains(url2, "X-Amz-Signature=") {
		t.Fatalf("private url not presigned: %q", url2)
	}
}

// TestStickerVisibilityFollowsOptIn proves a sticker is public only when
// R2_PUBLIC_STICKERS is set; otherwise it stays a private presigned URL.
func TestStickerVisibilityFollowsOptIn(t *testing.T) {
	ok := roundTripFunc(func(*http.Request) (*http.Response, error) { return resp(200, nil), nil })

	private, _ := newTestClient(goldenEnv(), ok, goldenRand()).UploadSticker(context.Background(), config.Env{}, []byte(goldenBody), "image/webp")
	if !strings.Contains(private, "X-Amz-Signature=") {
		t.Fatalf("sticker without opt-in should be private/presigned: %q", private)
	}

	public, _ := newTestClient(goldenEnv(), ok, goldenRand()).UploadSticker(context.Background(), config.Env{R2PublicStickers: true}, []byte(goldenBody), "image/webp")
	if strings.Contains(public, "X-Amz-Signature=") || !strings.HasPrefix(public, "https://storage.langley.page/stickers/") {
		t.Fatalf("opted-in sticker should be public: %q", public)
	}
}

// TestUploadRefusesRedirect proves a signed request is never replayed to a
// redirect target (credentials could otherwise be forwarded off-host).
func TestUploadRefusesRedirect(t *testing.T) {
	var hops int
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		hops++
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": []string{"https://evil.example/steal"}},
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    req,
		}, nil
	})
	// The private seam installs the redirect guard; a 3xx is not 2xx, so it maps
	// to an error and no second hop is attempted.
	_, err := newTestClient(goldenEnv(), rt, goldenRand()).Upload(context.Background(), []byte(goldenBody), "image/png")
	if err == nil {
		t.Fatal("redirect should not be treated as success")
	}
	if hops != 1 {
		t.Fatalf("followed %d hops, want exactly 1 (no credential replay)", hops)
	}
}

// TestUploadErrorsDoNotLeakSecret: a 403 body carrying the key must not appear
// in the returned error string.
func TestUploadErrorsDoNotLeakSecret(t *testing.T) {
	const secret = "R2-secret-key-and-object-path-leak"
	rt := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return resp(403, []byte(secret)), nil
	})
	_, err := newTestClient(goldenEnv(), rt, goldenRand()).Upload(context.Background(), []byte(goldenBody), "image/png")
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("unsafe error: %v", err)
	}
	if !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("error should report status: %v", err)
	}
}

// TestFailClosedNoPublicCDNFallthrough is the hazard the parent named: v1's
// r2.js:8 has DEFAULT_PUBLIC_BASE_URL = "https://storage.langley.page", so a
// half-configured install must NEVER quietly produce public storage.langley.page
// links. With R2_ENABLED on but credentials missing, both Configured(env) and
// the client must be false and Upload must return ErrUnavailable — never a URL.
func TestFailClosedNoPublicCDNFallthrough(t *testing.T) {
	// R2_ENABLED true, a public base configured, but no credentials at all.
	env := config.Env{
		R2Enabled:       true,
		R2PublicBaseURL: "https://storage.langley.page",
		R2Bucket:        "rhinzero",
	}
	if Configured(env) {
		t.Fatal("Configured() must be false without credentials")
	}
	var called bool
	c := newTestClient(env, roundTripFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return resp(200, nil), nil
	}), goldenRand())
	if c.Configured() {
		t.Fatal("client must be unconfigured without credentials")
	}
	url, err := c.Upload(context.Background(), []byte(goldenBody), "image/png")
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	if url != "" {
		t.Fatalf("fail-closed upload returned a URL: %q", url)
	}
	if strings.Contains(url, "storage.langley.page") {
		t.Fatal("fallthrough to the v1 public CDN")
	}
	if called {
		t.Fatal("unconfigured upload reached the network")
	}
	// The sticker path must fail closed the same way.
	if _, err := c.UploadSticker(context.Background(), config.Env{R2PublicStickers: true}, []byte(goldenBody), "image/webp"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("sticker err = %v, want ErrUnavailable", err)
	}
}

// TestConfiguredPredicateMatchesClient proves Configured(env) and New(env)
// agree for every combination, so a parent pre-work guard cannot drift from the
// client it guards.
func TestConfiguredPredicateMatchesClient(t *testing.T) {
	full := goldenEnv()
	cases := []struct {
		name string
		env  config.Env
	}{
		{"complete", full},
		{"flag off", func() config.Env { e := full; e.R2Enabled = false; return e }()},
		{"no account", func() config.Env { e := full; e.R2AccountID = ""; return e }()},
		{"bad account", func() config.Env { e := full; e.R2AccountID = "xyz"; return e }()},
		{"uppercase account", func() config.Env { e := full; e.R2AccountID = strings.ToUpper(goldenAccount); return e }()},
		{"no key", func() config.Env { e := full; e.R2AccessKeyID = ""; return e }()},
		{"blank secret", func() config.Env { e := full; e.R2SecretAccessKey = "   "; return e }()},
		{"no bucket", func() config.Env { e := full; e.R2Bucket = ""; return e }()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := New(tc.env).Configured(), Configured(tc.env); got != want {
				t.Fatalf("New().Configured()=%v but Configured(env)=%v", got, want)
			}
		})
	}
	// The uppercase account id is accepted (lowercased), matching R2's hex ids.
	upper := full
	upper.R2AccountID = strings.ToUpper(goldenAccount)
	if !Configured(upper) {
		t.Fatal("uppercase account id should be accepted")
	}
}

// errReader always fails, standing in for a broken OS random source.
type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// TestBuildObjectKeyRandFailureReturnsError proves a random-source failure is
// returned as an error, never a panic.
func TestBuildObjectKeyRandFailureReturnsError(t *testing.T) {
	if _, err := buildObjectKey(errReader{}, fixedNow(), "delivery", "f.png"); err == nil {
		t.Fatal("expected error from broken random source")
	}
	// And through the upload path it must also return, not panic.
	c := newTestClient(goldenEnv(), roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("upload with broken RNG must not reach the network")
		return nil, nil
	}), errReader{})
	if _, err := c.Upload(context.Background(), []byte("x"), "image/png"); err == nil {
		t.Fatal("upload should fail on broken RNG")
	}
}

// TestUploadRejectsEmptyAndZeroBudget covers the two fail-closed size guards:
// empty uploads, and a directly-built Env with R2_MAX_UPLOAD_MB at 0.
func TestUploadRejectsEmptyAndZeroBudget(t *testing.T) {
	ok := roundTripFunc(func(*http.Request) (*http.Response, error) { return resp(200, nil), nil })
	if _, err := newTestClient(goldenEnv(), ok, goldenRand()).Upload(context.Background(), nil, "image/png"); err == nil {
		t.Fatal("empty upload should be refused")
	}
	zero := goldenEnv()
	zero.R2MaxUploadMB = 0
	var called bool
	c := newTestClient(zero, roundTripFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return resp(200, nil), nil
	}), goldenRand())
	if _, err := c.Upload(context.Background(), []byte("data"), "image/png"); err == nil {
		t.Fatal("zero-budget upload should be refused")
	}
	if called {
		t.Fatal("zero-budget upload reached the network")
	}
}

// TestUploadContextPreCancelFailsBeforeEffect proves a cancelled context is
// detected before any key is generated or connection opened.
func TestUploadContextPreCancelFailsBeforeEffect(t *testing.T) {
	var called bool
	c := newTestClient(goldenEnv(), roundTripFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return resp(200, nil), nil
	}), goldenRand())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Upload(ctx, []byte("data"), "image/png"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if called {
		t.Fatal("cancelled upload reached the network")
	}
}

// TestUploadTimeoutFromBackgroundContext proves a root/background context still
// gets a bounded upload (the client owns a short timeout) and reports a timeout
// rather than hanging. The fake transport blocks until the context expires.
func TestUploadTimeoutFromBackgroundContext(t *testing.T) {
	env := goldenEnv()
	blocking := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	c := newTestClient(env, blocking, goldenRand())
	// Shrink the owned budget deterministically via the same seam tests use.
	c.uploadTimeout = 50 * time.Millisecond
	done := make(chan error, 1)
	go func() { _, err := c.Upload(context.Background(), []byte("data"), "image/png"); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected timeout error")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want DeadlineExceeded", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("upload with background context hung (no owned timeout)")
	}
}

// TestUploadTransportErrorPreservesCauseNoURL proves a transport failure keeps
// its cause (errors.Is) while never echoing the signed URL/credential.
func TestUploadTransportErrorPreservesCauseNoURL(t *testing.T) {
	sentinel := errors.New("dial refused")
	rt := roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, sentinel })
	_, err := newTestClient(goldenEnv(), rt, goldenRand()).Upload(context.Background(), []byte("data"), "image/png")
	if !errors.Is(err, sentinel) {
		t.Fatalf("cause not preserved: %v", err)
	}
	if strings.Contains(err.Error(), goldenEndpoint) || strings.Contains(err.Error(), goldenAccess) {
		t.Fatalf("error leaked endpoint/credential: %v", err)
	}
}

// TestPublicBaseURLValidation: a malformed/credential-bearing/fragmented public
// base URL disables the client rather than producing a bad link.
func TestPublicBaseURLValidation(t *testing.T) {
	for _, bad := range []string{
		"http://storage.example",         // not https
		"https://user:pass@host.example", // embedded credentials
		"https://host.example?x=1",       // query
		"https://host.example#frag",      // fragment
		"not a url",                      // unparseable
		"https://",                       // no host
	} {
		env := goldenEnv()
		env.R2PublicBaseURL = bad
		if Configured(env) {
			t.Errorf("public base %q should fail closed", bad)
		}
	}
	// A well-formed https base is accepted.
	good := goldenEnv()
	good.R2PublicBaseURL = "https://storage.example"
	if !Configured(good) {
		t.Fatal("valid https public base rejected")
	}
}

// TestNewFromRealEnvUsesGuardedTransport checks the public constructor wires an
// SSRF-guarded HTTP client and stays disabled by default.
func TestNewFromRealEnvUsesGuardedTransport(t *testing.T) {
	if New(config.Env{}).Configured() {
		t.Fatal("zero env must be disabled")
	}
	c := New(goldenEnv())
	if !c.Configured() {
		t.Fatal("full env should enable")
	}
	if c.http == nil || c.http.CheckRedirect == nil {
		t.Fatal("public client must install a redirect guard")
	}
	if c.http.Transport == nil {
		t.Fatal("public client must install an SSRF-guarded transport")
	}
}

// TestEnvNamesReachR2Client proves the exact R2_* variable names are consumed
// end to end: config.LoadEnv -> r2.New -> account-derived endpoint. This is the
// consumer-coverage guard for the newly supported storage names.
func TestEnvNamesReachR2Client(t *testing.T) {
	env := config.LoadEnv(func(k string) (string, bool) {
		switch k {
		case "R2_ENABLED":
			return "true", true
		case "R2_ACCOUNT_ID":
			return goldenAccount, true
		case "R2_ACCESS_KEY_ID":
			return goldenAccess, true
		case "R2_SECRET_ACCESS_KEY":
			return goldenSecret, true
		case "R2_BUCKET":
			return "rhinzero", true
		case "R2_PUBLIC_BASE_URL":
			return "https://storage.langley.page/", true
		}
		return "", false
	})
	c := New(env)
	if !c.Configured() {
		t.Fatal("R2_* env names did not enable the client")
	}
	if c.endpoint != goldenEndpoint {
		t.Fatalf("endpoint = %q, want account-derived %q", c.endpoint, goldenEndpoint)
	}
	if c.publicBaseURL != "https://storage.langley.page" {
		t.Fatalf("public base url = %q (trailing slash should be trimmed)", c.publicBaseURL)
	}
}

// ── helpers ─────────────────────────────────────────────────────────────────

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func resp(status int, body []byte) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
}

// ── read API (ListObjectsV2 + bounded GET) ─────────────────────────────────

func listXML(keys []string, truncated bool, token string) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListBucketResult>`)
	b.WriteString("<IsTruncated>")
	if truncated {
		b.WriteString("true")
	} else {
		b.WriteString("false")
	}
	b.WriteString("</IsTruncated>")
	for _, k := range keys {
		b.WriteString("<Contents><Key>" + k + "</Key></Contents>")
	}
	if token != "" {
		b.WriteString("<NextContinuationToken>" + token + "</NextContinuationToken>")
	}
	b.WriteString("</ListBucketResult>")
	return []byte(b.String())
}

// TestListPrefixSignsBucketURIAndPaginates pins the bucket-level canonical URI
// (`/<bucket>`, no trailing slash), the exact sorted list query, and that a
// continuation token reaches the second page.
func TestListPrefixSignsBucketURIAndPaginates(t *testing.T) {
	var reqs []*http.Request
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		reqs = append(reqs, req)
		switch len(reqs) {
		case 1:
			return resp(200, listXML([]string{"stickers/aa.webp"}, true, "tok+/=")), nil
		case 2:
			return resp(200, listXML([]string{"stickers/bb.audio.ogg"}, false, "")), nil
		}
		t.Fatal("unexpected extra list request")
		return nil, nil
	})
	c := newTestClient(goldenEnv(), rt, goldenRand())
	keys, err := c.ListPrefix(context.Background(), "stickers/", 2, 2)
	if err != nil {
		t.Fatalf("ListPrefix: %v", err)
	}
	if len(keys) != 2 || keys[0] != "stickers/aa.webp" || keys[1] != "stickers/bb.audio.ogg" {
		t.Fatalf("keys = %v", keys)
	}
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	first := reqs[0]
	if first.URL.Path != "/rhinzero" {
		t.Fatalf("list path = %q, want /rhinzero", first.URL.Path)
	}
	if got := first.URL.Query().Get("list-type"); got != "2" {
		t.Fatalf("list-type = %q", got)
	}
	if got := first.URL.Query().Get("prefix"); got != "stickers/" {
		t.Fatalf("prefix = %q", got)
	}
	if got := first.URL.Query().Get("max-keys"); got != "2" {
		t.Fatalf("max-keys = %q", got)
	}
	if got := reqs[1].URL.Query().Get("continuation-token"); got != "tok+/=" {
		t.Fatalf("continuation-token = %q", got)
	}

	// Rebuild page one's canonical request independently and compare the
	// signature: proves the signer used /<bucket>, not /<bucket>/<key>.
	headers := map[string]string{
		"host":                 goldenHost,
		"x-amz-content-sha256": unsignedPayload,
		"x-amz-date":           "20261113T000000Z",
	}
	query := []kv{{"list-type", "2"}, {"max-keys", "2"}, {"prefix", "stickers/"}}
	canonical, signed := canonicalRequest("GET", "/rhinzero", query, headers, unsignedPayload)
	scope := "20261113/auto/s3/aws4_request"
	sts := "AWS4-HMAC-SHA256\n20261113T000000Z\n" + scope + "\n" + sha256Hex([]byte(canonical))
	wantSig := hex.EncodeToString(hmacSum(signingKey(goldenSecret, "20261113"), []byte(sts)))
	wantAuth := "AWS4-HMAC-SHA256 Credential=" + goldenAccess + "/" + scope +
		", SignedHeaders=" + signed + ", Signature=" + wantSig
	if got := first.Header.Get("Authorization"); got != wantAuth {
		t.Fatalf("list Authorization mismatch:\n got %q\n want %q", got, wantAuth)
	}
}

func TestListPrefixPageCapFailsClosed(t *testing.T) {
	rt := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return resp(200, listXML([]string{"stickers/aa.webp"}, true, "next")), nil
	})
	c := newTestClient(goldenEnv(), rt, goldenRand())
	if _, err := c.ListPrefix(context.Background(), "stickers/", 1, 1); err == nil {
		t.Fatal("truncated list at page cap accepted")
	}
}

func TestListPrefixTruncatedWithoutTokenFails(t *testing.T) {
	rt := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return resp(200, listXML([]string{"stickers/aa.webp"}, true, "")), nil
	})
	c := newTestClient(goldenEnv(), rt, goldenRand())
	if _, err := c.ListPrefix(context.Background(), "stickers/", 1, 2); err == nil {
		t.Fatal("truncated list without a continuation token accepted")
	}
}

func getResp(status int, body []byte) *http.Response {
	r := resp(status, body)
	r.ContentLength = int64(len(body))
	return r
}

func TestGetObjectReadsBounded(t *testing.T) {
	body := []byte("RIFFxxxxWEBP-object")
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/rhinzero/stickers/"+goldenKey {
			t.Fatalf("get path = %q", req.URL.Path)
		}
		if req.Header.Get("Authorization") == "" {
			t.Fatal("get request not signed")
		}
		return getResp(200, body), nil
	})
	c := newTestClient(goldenEnv(), rt, goldenRand())
	got, err := c.GetObject(context.Background(), "stickers/"+goldenKey, 1024)
	if err != nil {
		t.Fatalf("GetObject: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("body mismatch")
	}
}

func TestGetObjectRejectsUnsafeOrBrokenReads(t *testing.T) {
	oversize := bytes.Repeat([]byte("x"), 17)
	cases := []struct {
		name    string
		key     string
		max     int64
		status  int
		body    []byte
		content int64
	}{
		{name: "file scheme key", key: "delivery/x.webp", max: 10},
		{name: "traversal", key: "stickers/../secret", max: 10},
		{name: "empty segment", key: "stickers//x.webp", max: 10},
		{name: "empty object", key: "stickers/a.webp", max: 10, status: 200, body: nil, content: 0},
		{name: "content-length oversize", key: "stickers/a.webp", max: 16, status: 200, body: oversize, content: 17},
		{name: "streamed oversize", key: "stickers/a.webp", max: 16, status: 200, body: oversize, content: -1},
		{name: "truncated", key: "stickers/a.webp", max: 100, status: 200, body: []byte("short"), content: 10},
		{name: "redirect", key: "stickers/a.webp", max: 100, status: 302, body: nil, content: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt := roundTripFunc(func(*http.Request) (*http.Response, error) {
				r := getResp(tc.status, tc.body)
				r.ContentLength = tc.content
				if tc.status == 302 {
					r.Header.Set("Location", goldenEndpoint+"/rhinzero/leak?X-Amz-Signature=secret")
				}
				return r, nil
			})
			c := newTestClient(goldenEnv(), rt, goldenRand())
			_, err := c.GetObject(context.Background(), tc.key, tc.max)
			if err == nil {
				t.Fatal("unsafe/broken get accepted")
			}
			for _, leak := range []string{"X-Amz-Signature", "https://", "Authorization"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("error leaked %q: %v", leak, err)
				}
			}
		})
	}
}
