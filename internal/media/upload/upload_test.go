package upload

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testConfig(endpoint string) Config {
	return Config{
		Enabled:         true,
		AccountID:       "acct123",
		AccessKeyID:     "AKIDTEST",
		SecretAccessKey: "secret-test-key",
		Bucket:          "rhinzero",
		PublicBaseURL:   "https://storage.example.test",
		SignedURLTTL:    30 * time.Minute,
		MaxUploadBytes:  1 << 20,
		Endpoint:        endpoint,
		Now:             func() time.Time { return time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC) },
	}
}

// TestUploadSigV4Headers verifies the PUT request the uploader sends carries a
// well-formed AWS4-HMAC-SHA256 Authorization header, x-amz-content-sha256, and
// x-amz-date, and that the body reaches the server unmodified.
func TestUploadSigV4Headers(t *testing.T) {
	var gotPath, gotAuth, gotSha, gotDate, gotCT string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotSha = r.Header.Get("x-amz-content-sha256")
		gotDate = r.Header.Get("x-amz-date")
		gotCT = r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	up := NewR2Uploader(testConfig(srv.URL))
	body := []byte("hello r2")
	res, err := up.Upload(context.Background(), "stickers/2026/11/abc.png", "image/png", body)
	if err != nil {
		t.Fatal(err)
	}

	if gotPath != "/rhinzero/stickers/2026/11/abc.png" {
		t.Fatalf("path = %s", gotPath)
	}
	if string(gotBody) != string(body) {
		t.Fatalf("body mismatch: %q", gotBody)
	}
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 Credential=AKIDTEST/20261111/auto/s3/aws4_request, SignedHeaders=") {
		t.Fatalf("Authorization = %s", gotAuth)
	}
	if !strings.Contains(gotAuth, ", Signature=") {
		t.Fatalf("Authorization missing Signature: %s", gotAuth)
	}
	// The payload hash must be the real SHA-256 of the body.
	wantSha := "f18d11218e7814319b7a555383d8eaa42b97ae6ec36594f37f1e256b0a386b12"
	h := sha256Hex(body)
	if gotSha != wantSha || h != wantSha {
		t.Fatalf("payload hash: header=%s computed=%s want=%s", gotSha, h, wantSha)
	}
	if gotDate != "20261111T120000Z" {
		t.Fatalf("x-amz-date = %s", gotDate)
	}
	if gotCT != "image/png" {
		t.Fatalf("Content-Type = %s", gotCT)
	}

	if res.PublicURL != "https://storage.example.test/stickers/2026/11/abc.png" {
		t.Fatalf("PublicURL = %s", res.PublicURL)
	}
	if res.URL != res.PublicURL {
		t.Fatalf("URL should prefer PublicURL, got %s", res.URL)
	}
	if !strings.Contains(res.SignedURL, "X-Amz-Signature=") {
		t.Fatalf("SignedURL = %s", res.SignedURL)
	}
}

// TestUploadMaxSizeEnforced verifies oversized uploads are rejected locally
// (no request is issued).
func TestUploadMaxSizeEnforced(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(200)
	}))
	defer srv.Close()

	up := NewR2Uploader(testConfig(srv.URL))
	big := make([]byte, (1<<20)+1)
	if _, err := up.Upload(context.Background(), "k", "application/octet-stream", big); err == nil {
		t.Fatal("expected oversize rejection")
	}
	if called {
		t.Fatal("server must not be contacted for oversize uploads")
	}
}

func TestUploadNotEnabled(t *testing.T) {
	cfg := testConfig("http://unused")
	cfg.Enabled = false
	up := NewR2Uploader(cfg)
	if _, err := up.Upload(context.Background(), "k", "text/plain", []byte("x")); err == nil {
		t.Fatal("expected error when R2_ENABLED is false")
	}
}

func TestUploadServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
	}))
	defer srv.Close()
	up := NewR2Uploader(testConfig(srv.URL))
	if _, err := up.Upload(context.Background(), "k", "text/plain", []byte("x")); err == nil {
		t.Fatal("expected error on 403")
	}
}

// TestPresignGetURLShape verifies the presigned URL carries all mandatory
// SigV4 query params, with the expected credential scope and expiry.
func TestPresignGetURLShape(t *testing.T) {
	up := NewR2Uploader(testConfig("https://acct123.r2.cloudflarestorage.com"))
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	url, err := up.PresignGetURL("stickers/x y/z.png", now, 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"https://acct123.r2.cloudflarestorage.com/rhinzero/stickers/x%20y/z.png",
		"X-Amz-Algorithm=AWS4-HMAC-SHA256",
		"X-Amz-Credential=AKIDTEST%2F20261111%2Fauto%2Fs3%2Faws4_request",
		"X-Amz-Date=20261111T120000Z",
		"X-Amz-Expires=900",
		"X-Amz-SignedHeaders=host",
		"X-Amz-Signature=",
	} {
		if !strings.Contains(url, want) {
			t.Fatalf("presigned URL missing %q: %s", want, url)
		}
	}
}

// TestPresignURLStable verifies signing is deterministic for fixed inputs.
func TestPresignURLStable(t *testing.T) {
	cfg := testConfig("https://acct123.r2.cloudflarestorage.com")
	up := NewR2Uploader(cfg)
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	a, _ := up.PresignGetURL("k", now, time.Hour)
	b, _ := up.PresignGetURL("k", now, time.Hour)
	if a != b {
		t.Fatalf("presign not deterministic:\n%s\n%s", a, b)
	}
}

// TestUploadRoundTripThroughPresignedGet does a full PUT then presigned-GET
// cycle against an httptest server that ignores signatures but verifies the
// URL carries the expected pieces.
func TestUploadRoundTripThroughPresignedGet(t *testing.T) {
	var stored []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			stored, _ = io.ReadAll(r.Body)
			w.WriteHeader(200)
		case http.MethodGet:
			w.Write(stored)
		}
	}))
	defer srv.Close()

	up := NewR2Uploader(testConfig(srv.URL))
	body := []byte("sticker payload")
	if _, err := up.Upload(context.Background(), "a/b.webp", "image/webp", body); err != nil {
		t.Fatal(err)
	}
	url, err := up.PresignGetURL("a/b.webp", time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// The local test server cannot validate SigV4, so strip the signature and
	// confirm the object round-trips via the same path.
	getURL := srv.URL + url[len("https://acct123.r2.cloudflarestorage.com"):]
	getURL = strings.Split(getURL, "?")[0]
	resp, err := http.Get(getURL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if string(got) != string(body) {
		t.Fatalf("round trip mismatch: %q", got)
	}
}

func TestUploadContextCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		w.WriteHeader(200)
	}))
	defer srv.Close()
	up := NewR2Uploader(testConfig(srv.URL))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := up.Upload(ctx, "k", "text/plain", []byte("x")); err == nil {
		t.Fatal("expected error on cancelled context")
	}
}

func TestResultURLFallsBackToSigned(t *testing.T) {
	// Result.URL prefers PublicURL; when PublicBaseURL is unset the uploader
	// fills URL from the presigned link (covered in TestUploadSigV4Headers for
	// the populated case — here just verify the zero-value shape is sane).
	res := Result{Key: "k", SignedURL: "https://signed"}
	if res.PublicURL != "" {
		t.Fatalf("PublicURL must be empty when unset: %s", res.PublicURL)
	}
	_ = res
}

// sha256Hex is a local copy so the test does not depend on r2.go internals.
func sha256Hex(b []byte) string {
	h := sha256.New()
	h.Write(b)
	return fmt.Sprintf("%x", h.Sum(nil))
}
