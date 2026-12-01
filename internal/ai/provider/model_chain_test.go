package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/config"
)

func operatorModelEnv(base string) config.Env {
	return config.Env{APIBaseURL: base, Model: "ai-chat-combo", FastModel: "fast-combo",
		FallbackModel: "chat-fallback-combo", ImageEditModel: "ag/gemini-3.1-flash-image"}
}

func TestChatModelChainWire(t *testing.T) {
	for _, tc := range []struct {
		name string
		tier ai.ModelTier
		want []string
	}{
		{"main", ai.TierMain, []string{"ai-chat-combo", "ai-chat-combo", "ai-chat-combo", "fast-combo", "fast-combo", "fast-combo", "chat-fallback-combo"}},
		{"short", ai.TierFast, []string{"fast-combo", "fast-combo", "fast-combo", "ai-chat-combo", "ai-chat-combo", "ai-chat-combo", "chat-fallback-combo"}},
		{"image without separate vision model", ai.TierVision, []string{"ai-chat-combo", "ai-chat-combo", "ai-chat-combo", "fast-combo", "fast-combo", "fast-combo", "chat-fallback-combo"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body wireRequest
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				got = append(got, body.Model)
				if r.URL.Path != "/chat/completions" || !strings.Contains(string(body.Messages[0].Content), "data:image/png;base64,") {
					t.Errorf("chat endpoint/image changed: path=%s messages=%+v", r.URL.Path, body.Messages)
				}
				if body.Model != "chat-fallback-combo" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write([]byte(completionBody(body.Model, "answer")))
			}))
			defer srv.Close()
			resp, err := New(operatorModelEnv(srv.URL)).Complete(context.Background(), ai.ChatRequest{
				Tier: tc.tier, Messages: []ai.Message{{Role: ai.RoleUser, Text: "describe",
					ImageInputs: []ai.MediaPart{{MimeType: "image/png", Data: []byte("synthetic")}}}},
			})
			if err != nil || resp.Model != "chat-fallback-combo" || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("models=%v response=%+v err=%v, want %v", got, resp, err, tc.want)
			}
		})
	}
}

func TestChatModelChainDeduplicatesAndHonorsOptionalVision(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body wireRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body.Model)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	env := operatorModelEnv(srv.URL)
	env.VisionModel = "explicit-vision-chat"
	env.FastModel = env.Model
	_, err := New(env).Complete(context.Background(), ai.ChatRequest{Tier: ai.TierVision})
	want := []string{"explicit-vision-chat", "ai-chat-combo", "chat-fallback-combo"}
	if err == nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("models=%v err=%v, want %v", got, err, want)
	}
}

func TestChatModelChainCancellationAndPermanentErrors(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				if status == http.StatusServiceUnavailable {
					cancel()
				}
				w.WriteHeader(status)
			}))
			defer srv.Close()
			_, err := New(operatorModelEnv(srv.URL)).Complete(ctx, ai.ChatRequest{Tier: ai.TierVision})
			if err == nil || calls != 1 {
				t.Fatalf("calls=%d err=%v, want one failed request", calls, err)
			}
			if status == http.StatusServiceUnavailable && !errors.Is(err, context.Canceled) {
				t.Fatalf("lost cancellation cause: %v", err)
			}
		})
	}
}

func TestChatModelChainAttemptTimeoutCanFallBack(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body wireRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Model == "ai-chat-combo" {
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(completionBody(body.Model, "answer")))
	}))
	defer srv.Close()
	client := New(operatorModelEnv(srv.URL))
	base := client.http.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client.http.Transport = modelChainTransport(func(r *http.Request) (*http.Response, error) {
		var body wireRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body.Model)
		r.Body, _ = r.GetBody()
		return base.RoundTrip(r)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := client.Complete(ctx, ai.ChatRequest{Tier: ai.TierMain, Timeout: 100 * time.Millisecond})
	if err != nil || resp.Model != "fast-combo" || !reflect.DeepEqual(got, []string{"ai-chat-combo", "ai-chat-combo", "fast-combo"}) {
		t.Fatalf("models=%v response=%+v err=%v", got, resp, err)
	}
}

type modelChainTransport func(*http.Request) (*http.Response, error)

func (f modelChainTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestChatModelRetriesSameAliasBeforeDowngrade(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body wireRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body.Model)
		if len(got) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(completionBody(body.Model, "answer")))
	}))
	defer srv.Close()
	resp, err := New(operatorModelEnv(srv.URL)).Complete(context.Background(), ai.ChatRequest{Tier: ai.TierMain})
	if err != nil || resp.Model != "ai-chat-combo" || !reflect.DeepEqual(got, []string{"ai-chat-combo", "ai-chat-combo"}) {
		t.Fatalf("models=%v response=%+v err=%v, want retry main before downgrade", got, resp, err)
	}
}

func TestChatModelExplicitFallbackPolicy(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tiers []ai.ModelTier
		want  []string
	}{
		{"default explicit", nil, []string{"selected-turn-model", "chat-fallback-combo"}},
		{"pinned synthesis", []ai.ModelTier{}, []string{"selected-turn-model"}},
		{"post tool", []ai.ModelTier{ai.TierFallback}, []string{"selected-turn-model", "chat-fallback-combo"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body wireRequest
				_ = json.NewDecoder(r.Body).Decode(&body)
				got = append(got, body.Model)
				w.WriteHeader(http.StatusNotFound)
			}))
			defer srv.Close()
			_, err := New(operatorModelEnv(srv.URL)).Complete(context.Background(), ai.ChatRequest{
				Model: "selected-turn-model", Tier: ai.TierMain, FallbackTiers: tc.tiers,
			})
			if err == nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("models=%v err=%v, want %v", got, err, tc.want)
			}
		})
	}
}
