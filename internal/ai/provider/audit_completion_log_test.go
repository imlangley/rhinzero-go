package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/config"
)

func logTestEnv(base string) config.Env {
	return config.Env{
		APIBaseURL:    base,
		Model:         "synthetic-main",
		FastModel:     "synthetic-fast",
		FallbackModel: "synthetic-fallback",
	}
}

// attemptEvent mirrors the safe completion_attempt fields; anything else in
// the log line is ignored, so no request/response content can hide there.
type attemptEvent struct {
	Msg        string `json:"msg"`
	Tier       int    `json:"tier"`
	Model      string `json:"model"`
	Attempt    int    `json:"attempt"`
	DurationMS int64  `json:"duration_ms"`
	Status     string `json:"status"`
}

func loggingClient(base string) (*Client, *bytes.Buffer) {
	var logs bytes.Buffer
	c := New(logTestEnv(base))
	c.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	return c, &logs
}

func attemptEvents(t *testing.T, logs string) []attemptEvent {
	t.Helper()
	var out []attemptEvent
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if line == "" {
			continue
		}
		var e attemptEvent
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		if e.Msg == "completion_attempt" {
			out = append(out, e)
		}
	}
	return out
}

func TestAuditCompletionAttemptLogSuccess(t *testing.T) {
	const (
		secretText = "SYNTHETIC_PRIVATE_BODY_MARKER"
		secretKey  = "SYNTHETIC_PRIVATE_KEY_MARKER"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body wireRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(completionBody(body.Model, "ok")))
	}))
	defer srv.Close()

	c, logs := loggingClient(srv.URL)
	c.apiKey = secretKey
	if _, err := c.Complete(context.Background(), ai.ChatRequest{
		Tier:        ai.TierMain,
		MaxAttempts: 1,
		Messages:    []ai.Message{{Role: ai.RoleUser, Text: secretText}},
	}); err != nil {
		t.Fatalf("complete: %v", err)
	}

	events := attemptEvents(t, logs.String())
	if len(events) != 1 {
		t.Fatalf("events=%d want 1: %s", len(events), logs.String())
	}
	e := events[0]
	if e.Model != "synthetic-main" || e.Attempt != 1 || e.Status != "ok" || e.Tier != int(ai.TierMain) {
		t.Fatalf("event=%+v", e)
	}
	if e.DurationMS < 0 {
		t.Fatalf("duration_ms=%d", e.DurationMS)
	}
	if strings.Contains(logs.String(), secretText) || strings.Contains(logs.String(), secretKey) {
		t.Fatalf("sensitive content logged: %s", logs.String())
	}
}

func TestAuditCompletionAttemptLog404Failover(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body wireRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Model != "synthetic-fallback" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(completionBody(body.Model, "ok")))
	}))
	defer srv.Close()

	c, logs := loggingClient(srv.URL)
	resp, err := c.Complete(context.Background(), ai.ChatRequest{Tier: ai.TierMain, MaxAttempts: 1})
	if err != nil || resp.Model != "synthetic-fallback" {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}

	events := attemptEvents(t, logs.String())
	wantModels := []string{"synthetic-main", "synthetic-fast", "synthetic-fallback"}
	wantStatus := []string{"404", "404", "ok"}
	if len(events) != len(wantModels) {
		t.Fatalf("events=%d want %d: %s", len(events), len(wantModels), logs.String())
	}
	for i, e := range events {
		if e.Model != wantModels[i] || e.Status != wantStatus[i] || e.Attempt != 1 || e.Tier != int(ai.TierMain) {
			t.Fatalf("event[%d]=%+v want model=%s status=%s attempt=1", i, e, wantModels[i], wantStatus[i])
		}
	}
}

func TestAuditCompletionAttemptLogCancellation(t *testing.T) {
	t.Run("canceled before first HTTP logs nothing", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(completionBody("synthetic-main", "unreachable")))
		}))
		defer srv.Close()

		c, logs := loggingClient(srv.URL)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := c.Complete(ctx, ai.ChatRequest{Tier: ai.TierMain}); err == nil {
			t.Fatal("want context cancellation error")
		}
		if got := attemptEvents(t, logs.String()); len(got) != 0 {
			t.Fatalf("events=%d want 0: %s", len(got), logs.String())
		}
	})

	t.Run("canceled during HTTP logs canceled", func(t *testing.T) {
		started := make(chan struct{})
		c, logs := loggingClient("http://synthetic.invalid")
		c.http.Transport = modelChainTransport(func(r *http.Request) (*http.Response, error) {
			close(started)
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		const secretText = "SYNTHETIC_PRIVATE_BODY_MARKER"
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-started
			cancel()
		}()
		_, err := c.Complete(ctx, ai.ChatRequest{
			Tier:        ai.TierMain,
			MaxAttempts: 1,
			Messages:    []ai.Message{{Role: ai.RoleUser, Text: secretText}},
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v want context.Canceled", err)
		}
		events := attemptEvents(t, logs.String())
		if len(events) != 1 || events[0].Status != "canceled" {
			t.Fatalf("events=%+v logs=%s", events, logs.String())
		}
		if strings.Contains(logs.String(), secretText) {
			t.Fatalf("sensitive content logged: %s", logs.String())
		}
	})
}
