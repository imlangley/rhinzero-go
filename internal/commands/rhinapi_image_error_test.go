package commands

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/provider"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

// TestRhinAPIImageFallbackFailureNotConfigUsageError proves an actual RhinAPI
// fallback failure (primary unset, service 503) stays a real failure through
// aiConfigError instead of becoming a no-work UsageError config hint.
func TestRhinAPIImageFallbackFailureNotConfigUsageError(t *testing.T) {
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":"upstream_unavailable","retryable":true,"outcome_unknown":false}}`))
	}))
	defer svc.Close()
	rc, err := rhinapi.New(svc.URL, "rhinapi-key", nil)
	if err != nil {
		t.Fatalf("rhinapi.New: %v", err)
	}
	env := config.LoadEnv(func(string) (string, bool) { return "", false })
	env.APIBaseURL = "" // primary unset
	p := provider.New(env)
	p.RhinAPI = rc
	_, err = p.EditImage(context.Background(), ai.ImageEditRequest{Prompt: "cat"})
	if err == nil {
		t.Fatal("expected fallback failure")
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable ||
		apiErr.Code != "upstream_unavailable" {
		t.Fatalf("typed fallback error not preserved: %v", err)
	}
	mapped := aiConfigError(err)
	var usage *dispatch.UsageError
	if errors.As(mapped, &usage) {
		t.Fatalf("actual fallback failure classified as UsageError: %v", mapped)
	}
	if mapped != err {
		t.Fatalf("aiConfigError rewrote actual fallback error: %v", mapped)
	}
}

// TestRhinAPIImagePrimaryUnsetNilFallbackStaysConfigUsageError proves the
// no-work hint is preserved when both primary and fallback are unconfigured.
func TestRhinAPIImagePrimaryUnsetNilFallbackStaysConfigUsageError(t *testing.T) {
	env := config.LoadEnv(func(string) (string, bool) { return "", false })
	env.APIBaseURL = ""
	p := provider.New(env)
	_, err := p.EditImage(context.Background(), ai.ImageEditRequest{Prompt: "cat"})
	if !errors.Is(err, provider.ErrAPINotConfigured) {
		t.Fatalf("err = %v, want ErrAPINotConfigured", err)
	}
	mapped := aiConfigError(err)
	var usage *dispatch.UsageError
	if !errors.As(mapped, &usage) {
		t.Fatalf("nil fallback must stay config UsageError hint, got %T: %v", mapped, mapped)
	}
}
