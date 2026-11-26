package provider

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/config"
)

// failingTransport is a deterministic http.RoundTripper for fault injection.
type failingTransport struct {
	fn func(*http.Request) (*http.Response, error)
}

func (f failingTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f.fn(r) }

// failingReader yields the stored error on the first Read.
type failingReader struct{ err error }

func (f *failingReader) Read([]byte) (int, error) { return 0, f.err }

// paddedPNG returns a real PNG padded with trailing zero bytes to exactly size.
// The PNG decoder stops at IEND, so the padding is inert but counts toward the
// decoded byte cap.
func paddedPNG(t *testing.T, size int) []byte {
	t.Helper()
	base := pngFixture(t)
	if len(base) > size {
		t.Fatalf("png fixture %d exceeds target %d", len(base), size)
	}
	out := make([]byte, size)
	copy(out, base)
	return out
}

// TestDecodeBase64BoundedPaddedAtCap proves the DecodedLen upper bound no
// longer rejects a padded payload whose ACTUAL decoded bytes are exactly the
// cap (len%3 == 0,1,2). Before the fix, DecodedLen = ceil(n/3)*3 > n for
// n%3 != 0, so an at-cap image was refused.
func TestDecodeBase64BoundedPaddedAtCap(t *testing.T) {
	for _, n := range []int{3, 1023, 1024, 1025} {
		enc := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xAB}, n))
		got, err := decodeBase64Bounded(enc, int64(n))
		if err != nil || len(got) != n {
			t.Fatalf("n=%d (mod3=%d): at-cap payload rejected: len=%d err=%v", n, n%3, len(got), err)
		}
	}
}

// TestDecodeBase64BoundedRejectsOverCap proves the true decoded cap is enforced
// AFTER decode, including the n+1 case that shares an encoded length with n.
func TestDecodeBase64BoundedRejectsOverCap(t *testing.T) {
	for _, n := range []int{3, 1023, 1024, 1025} {
		enc := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xAB}, n+1))
		if _, err := decodeBase64Bounded(enc, int64(n)); err == nil {
			t.Fatalf("n=%d: %d decoded bytes accepted under a %d cap", n, n+1, n)
		}
	}
}

// TestEditImageAtCapJSONAccepted is the raw-wire-cap regression: a VALID image
// whose decoded size is exactly the cap must survive the JSON envelope, even
// though base64 makes the wire body ~4/3 larger than the decoded cap.
func TestEditImageAtCapJSONAccepted(t *testing.T) {
	const capBytes = 1 << 20 // IMAGE_EDIT_MAX_OUTPUT_MB=1
	img := paddedPNG(t, capBytes)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + base64Encode(img) + `"}]}`))
	}))
	defer srv.Close()

	env := testEnv(srv.URL)
	env.ImageEditMaxOutputMB = 1
	out, err := New(env).EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p"})
	if err != nil {
		t.Fatalf("at-cap image rejected: %v", err)
	}
	if len(out.Data) != capBytes || out.MimeType != "image/png" {
		t.Fatalf("len=%d mime=%q, want %d/png", len(out.Data), out.MimeType, capBytes)
	}
}

// TestEditImageDecodedOverCapRejected proves one byte past the decoded cap is
// still refused, so the separate wire cap cannot be used to smuggle oversize.
func TestEditImageDecodedOverCapRejected(t *testing.T) {
	const capBytes = 1 << 20
	img := paddedPNG(t, capBytes+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + base64Encode(img) + `"}]}`))
	}))
	defer srv.Close()

	env := testEnv(srv.URL)
	env.ImageEditMaxOutputMB = 1
	if _, err := New(env).EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p"}); err == nil {
		t.Fatal("image one byte over the decoded cap was accepted")
	}
}

// TestEditImageOversizedEnvelopeRejected proves a JSON body far larger than a
// valid image plus a small envelope is refused by the JSON wire cap.
func TestEditImageOversizedEnvelopeRejected(t *testing.T) {
	const capBytes = 1 << 20
	img := paddedPNG(t, capBytes)
	// A valid at-cap image followed by >1 MiB of unrelated JSON padding.
	pad := strings.Repeat("x", capBytes)
	body := `{"data":[{"b64_json":"` + base64Encode(img) + `"}],"pad":"` + pad + `"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	env := testEnv(srv.URL)
	env.ImageEditMaxOutputMB = 1
	if _, err := New(env).EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p"}); err == nil {
		t.Fatal("oversized JSON envelope was accepted")
	}
}

// TestEditImageRawBodyAtCap proves the raw (non-JSON) path still accepts an
// image exactly at the cap and refuses cap+1.
func TestEditImageRawBodyAtCap(t *testing.T) {
	img := pngFixture(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(img)
	}))
	defer srv.Close()

	c := New(testEnv(srv.URL))
	c.imageOpts.maxOutput = int64(len(img))
	if out, err := c.EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p"}); err != nil ||
		len(out.Data) != len(img) {
		t.Fatalf("raw at-cap image rejected: len=%d err=%v", len(out.Data), err)
	}

	over := New(testEnv(srv.URL))
	over.imageOpts.maxOutput = int64(len(img) - 1)
	if _, err := over.EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p"}); err == nil {
		t.Fatal("raw image over the cap was accepted")
	}
}

// TestErrCauseScrubbedPreservesCause proves the wrapper's Error() never prints
// the cause (a *url.Error embeds URL/query/key/body) while errors.Is/As still
// reach the original cause.
func TestErrCauseScrubbedPreservesCause(t *testing.T) {
	const secret = "https://user:pass@api.example.test/images?api_key=SEKRITKEY&prompt=PRIVATEBODY"
	uerr := &url.Error{Op: "Get", URL: secret, Err: io.ErrUnexpectedEOF}
	err := errCause("provider: image result fetch failed", uerr)
	for _, leak := range []string{"SEKRITKEY", "PRIVATEBODY", "example.test", "user:pass"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("error leaked %q: %v", leak, err)
		}
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("cause not preserved: %v", err)
	}
	var gotURL *url.Error
	if !errors.As(err, &gotURL) || gotURL != uerr {
		t.Fatalf("errors.As did not reach the original *url.Error: %v", err)
	}

	sentinel := errors.New("dial failed for " + secret)
	err2 := errCause("provider: image request failed", sentinel)
	if strings.Contains(err2.Error(), "SEKRITKEY") {
		t.Fatalf("sentinel message leaked through Error(): %v", err2)
	}
	if !errors.Is(err2, sentinel) {
		t.Fatalf("sentinel cause not preserved: %v", err2)
	}
}

// TestEditImageTransportErrorScrubbed proves a real *url.Error from the POST is
// scrubbed at the call site while remaining detectable.
func TestEditImageTransportErrorScrubbed(t *testing.T) {
	const secret = "https://user:pass@api.example.test/images?api_key=SEKRITKEY"
	sentinel := io.ErrUnexpectedEOF
	c := New(testEnv("http://provider.invalid"))
	c.http = &http.Client{Transport: failingTransport{func(*http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Post", URL: secret, Err: sentinel}
	}}}
	_, err := c.EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p"})
	if err == nil {
		t.Fatal("expected transport error")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("transport cause not preserved: %v", err)
	}
	if strings.Contains(err.Error(), "SEKRITKEY") || strings.Contains(err.Error(), "example.test") {
		t.Fatalf("transport error leaked the request URL: %v", err)
	}
}

// TestEditImageReadErrorRetainsCause proves a failing response body keeps its
// cause for errors.Is while Error() stays generic.
func TestEditImageReadErrorRetainsCause(t *testing.T) {
	sentinel := errors.New("body-read-boom-secret")
	c := New(testEnv("http://provider.invalid"))
	c.http = &http.Client{Transport: failingTransport{func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(&failingReader{err: sentinel}),
		}, nil
	}}}
	_, err := c.EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p"})
	if err == nil {
		t.Fatal("expected read error")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("read cause not preserved: %v", err)
	}
	if strings.Contains(err.Error(), "body-read-boom-secret") {
		t.Fatalf("read error printed the raw cause: %v", err)
	}
}

// TestEditImageCanceledContextNoEffect proves a pre-cancelled context fails
// before any request is issued.
func TestEditImageCanceledContextNoEffect(t *testing.T) {
	var calls atomic.Int32
	c := New(testEnv("http://provider.invalid"))
	c.http = &http.Client{Transport: failingTransport{func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("must not run")
	}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.EditImage(ctx, ai.ImageEditRequest{Prompt: "p"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if calls.Load() != 0 {
		t.Fatal("pre-cancelled context still issued a request")
	}
}

// TestEditImageOwnedTimeoutFromBackgroundContext proves the provider owns a
// timeout, so a root context cannot hang the request.
func TestEditImageOwnedTimeoutFromBackgroundContext(t *testing.T) {
	c := New(testEnv("http://provider.invalid"))
	c.imageTimeout = 25 * time.Millisecond
	c.http = &http.Client{Transport: failingTransport{func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}}}
	done := make(chan error, 1)
	go func() {
		_, err := c.EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p"})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want DeadlineExceeded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("image request with a background context hung")
	}
}

// TestImageModelDefaultsToSourceNotChat is the model-authority regression:
// with nonempty AI_MODEL/FALLBACK_MODEL and no IMAGE_EDIT_MODEL, the wire model
// must be the source image default, not an inherited chat model.
func TestImageModelDefaultsToSourceNotChat(t *testing.T) {
	img := pngFixture(t)
	capture := func(t *testing.T) (*httptest.Server, *atomic.Value) {
		var gotModel atomic.Value
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotModel.Store(body.Model)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + base64Encode(img) + `"}]}`))
		}))
		return srv, &gotModel
	}

	t.Run("default image model", func(t *testing.T) {
		srv, gotModel := capture(t)
		defer srv.Close()
		env := config.LoadEnv(func(name string) (string, bool) {
			switch name {
			case "AI_MODEL":
				return "chat-main", true
			case "FALLBACK_MODEL":
				return "chat-fallback", true
			case "RHIN_API_BASE_URL":
				return srv.URL, true
			case "RHIN_API_KEY":
				return "test-key", true
			}
			return "", false
		})
		if _, err := New(env).EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p"}); err != nil {
			t.Fatalf("edit: %v", err)
		}
		if got := gotModel.Load().(string); got != defaultImageEditModel {
			t.Fatalf("wire image model = %q, want %q (must not inherit chat model)", got, defaultImageEditModel)
		}
	})

	t.Run("explicit image model authoritative", func(t *testing.T) {
		srv, gotModel := capture(t)
		defer srv.Close()
		env := config.LoadEnv(func(name string) (string, bool) {
			switch name {
			case "AI_MODEL":
				return "chat-main", true
			case "FALLBACK_MODEL":
				return "chat-fallback", true
			case "IMAGE_EDIT_MODEL":
				return "explicit-edit", true
			case "RHIN_API_BASE_URL":
				return srv.URL, true
			}
			return "", false
		})
		if _, err := New(env).EditImage(context.Background(), ai.ImageEditRequest{Prompt: "p"}); err != nil {
			t.Fatalf("edit: %v", err)
		}
		if got := gotModel.Load().(string); got != "explicit-edit" {
			t.Fatalf("wire image model = %q, want explicit-edit", got)
		}
	})
}
