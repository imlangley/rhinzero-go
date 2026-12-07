package provider

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func decodeProviderImage(body []byte, maxBytes int64) ([]byte, string, bool) {
	data, url, err := decodeImageResult(body, maxBytes)
	if err != nil || url != "" {
		return nil, "", false
	}
	mime, err := validateResultImage(data, maxBytes)
	if err != nil {
		return nil, "", false
	}
	return data, mime, true
}

func TestImagePayloadRejectsInvalidOrDisguisedBytes(t *testing.T) {
	const maxBytes = 8 << 20
	bad := base64.StdEncoding.EncodeToString([]byte("not an image"))
	sig := base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	for _, payload := range []string{
		fmt.Sprintf(`{"data":[{"b64_json":%q}]}`, bad),
		fmt.Sprintf(`{"data":[{"b64_json":%q}]}`, "data:image/jpeg;base64,"+bad),
		fmt.Sprintf(`{"data":[{"b64_json":%q,"mime_type":"image/jpeg"}]}`, bad),
		"data:image/png,plain-text",
		fmt.Sprintf(`{"data":[{"b64_json":%q}]}`, sig),
	} {
		if _, _, ok := decodeProviderImage([]byte(payload), maxBytes); ok {
			t.Fatalf("invalid provider payload accepted: %q", payload)
		}
	}
}

func TestImagePayloadUsesActualMimeAndRejectsLargeDimensions(t *testing.T) {
	const maxBytes = 8 << 20
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	enc := base64.StdEncoding.EncodeToString(buf.Bytes())
	data, mime, ok := decodeProviderImage([]byte(fmt.Sprintf(`{"data":[{"b64_json":%q,"mime_type":"image/jpeg"}]}`, enc)), maxBytes)
	if !ok || mime != "image/png" || !bytes.Equal(data, buf.Bytes()) {
		t.Fatalf("valid PNG not preserved: mime=%q ok=%v", mime, ok)
	}
	buf.Reset()
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 4097, 1))); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := decodeProviderImage([]byte(fmt.Sprintf(`{"data":[{"b64_json":%q}]}`, base64.StdEncoding.EncodeToString(buf.Bytes()))), maxBytes); ok {
		t.Fatal("oversized dimensions accepted")
	}
}

func TestCompletionRejectsOversizedBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat(" ", maxResponseBytes+1)))
	}))
	defer srv.Close()
	_, err := New(testEnv(srv.URL)).Complete(context.Background(), ai.ChatRequest{Tier: ai.TierVision})
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized response error=%v", err)
	}
}

func TestProviderFailureDoesNotExposeBody(t *testing.T) {
	const secret = "private-key-and-user-text"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(secret))
	}))
	defer srv.Close()
	_, err := New(testEnv(srv.URL)).Complete(context.Background(), ai.ChatRequest{Tier: ai.TierVision})
	if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("unsafe or missing error: %v", err)
	}
}
