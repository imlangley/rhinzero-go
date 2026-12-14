// diagnostics_test.go — the bounded in-RAM tool diagnostic ring behind the
// owner WA diagnostic: latest 16 only, newest first, safe name/status only.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func TestWebFetchDiagnosticHTTP(t *testing.T) {
	c, _ := newFetchCatalog(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "SECRET_BODY", http.StatusTooManyRequests)
	})
	var buf bytes.Buffer
	c.opts.Logger = slog.New(slog.NewJSONHandler(&buf, nil))
	res, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://private.example/SECRET_ARG"}`),
	})
	if err != nil || !res.IsError || res.Content != "Tool failed: fetch failed (429)" {
		t.Fatalf("model result changed: %+v, %v", res, err)
	}
	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil || rec["status"] != "error" || rec["fetch_class"] != "gateway_http" || rec["http_status"] != float64(429) {
		t.Fatalf("missing safe fetch metadata: %v, %v", rec, err)
	}
	ring := c.Diagnostics()
	if len(ring) != 1 || ring[0].Status != "error" || ring[0].FetchClass != "gateway_http" || ring[0].HTTPStatus != 429 {
		t.Fatalf("ring = %+v, want error/gateway_http/429", ring)
	}
	ringJSON, err := json.Marshal(ring)
	if err != nil {
		t.Fatalf("marshal ring: %v", err)
	}
	for _, marker := range []string{"SECRET", "gate-key", "private.example"} {
		if strings.Contains(buf.String(), marker) || bytes.Contains(ringJSON, []byte(marker)) {
			t.Errorf("fetch diagnostics leaked %q", marker)
		}
	}
}

// TestToolDiagnosticsRingBoundedNewestFirst proves the ring keeps only the
// latest 16 invocations, newest first, with safe fields and no arg/result text.
func TestToolDiagnosticsRingBoundedNewestFirst(t *testing.T) {
	const total = 20
	var extra []ai.Tool
	for i := 0; i < total; i++ {
		extra = append(extra, fakeTool{
			spec: ai.ToolSpec{Name: fmt.Sprintf("diag_%02d", i)},
			exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
				return ai.ToolResult{Content: "SECRET_RESULT"}, nil
			},
		})
	}
	c := newTestCatalog(t, extra, CatalogOptions{})
	state := NewTurnState()
	for i := 0; i < total; i++ {
		call := ai.ToolCall{
			Name:      fmt.Sprintf("diag_%02d", i),
			Arguments: json.RawMessage(fmt.Sprintf(`{"q":"SECRET_ARG_%d"}`, i)),
		}
		if _, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, state, call); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}

	got := c.Diagnostics()
	if len(got) != 16 {
		t.Fatalf("ring length = %d, want 16", len(got))
	}
	for i, d := range got {
		want := fmt.Sprintf("diag_%02d", total-1-i)
		if d.Name != want {
			t.Fatalf("entry %d name = %q, want %q (newest first)", i, d.Name, want)
		}
		if d.Status != "ok" || d.Truncated || d.At.IsZero() || d.DurationMS < 0 {
			t.Fatalf("entry %d = %+v", i, d)
		}
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal diagnostics: %v", err)
	}
	for _, marker := range []string{"SECRET_ARG", "SECRET_RESULT"} {
		if strings.Contains(string(raw), marker) {
			t.Fatalf("diagnostics leaked %q: %s", marker, raw)
		}
	}

	// Callers get a copy: mutating it must not touch the ring.
	got[0].Name = "mutated"
	got[0].Status = "error"
	again := c.Diagnostics()
	if again[0].Name != fmt.Sprintf("diag_%02d", total-1) || again[0].Status != "ok" {
		t.Fatalf("ring mutated through snapshot: %+v", again[0])
	}
}

// TestToolDiagnosticsUnknownNameSafe proves a hostile model-supplied tool name
// is stored as the fixed "unknown" label, never verbatim.
func TestToolDiagnosticsUnknownNameSafe(t *testing.T) {
	c := newTestCatalog(t, nil, CatalogOptions{})
	hostile := "http://evil.example/p?token=SECRET|628123@s.whatsapp.net"
	_, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      hostile,
		Arguments: json.RawMessage(`{"q":"SECRET_ARG"}`),
	})
	if !errors.Is(err, ErrUnknownTool) {
		t.Fatalf("unknown call err = %v", err)
	}

	got := c.Diagnostics()
	if len(got) != 1 {
		t.Fatalf("ring length = %d, want 1", len(got))
	}
	if got[0].Name != "unknown" || got[0].Status != "unknown" {
		t.Fatalf("entry = %+v, want name/status unknown", got[0])
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal diagnostics: %v", err)
	}
	for _, marker := range []string{"evil.example", "SECRET", "628123", "@s.whatsapp.net"} {
		if strings.Contains(string(raw), marker) {
			t.Fatalf("diagnostics leaked %q: %s", marker, raw)
		}
	}
}

// TestToolDiagnosticsUnknownNameLogIsSafe proves the wired production logger
// uses the same sanitized name as the ring: a hostile model-supplied tool name
// must never reach the log line either.
func TestToolDiagnosticsUnknownNameLogIsSafe(t *testing.T) {
	var buf bytes.Buffer
	c := newTestCatalog(t, nil, CatalogOptions{Logger: slog.New(slog.NewJSONHandler(&buf, nil))})
	hostile := "http://evil.example/p?token=SECRET|628123@s.whatsapp.net"
	_, err := c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{
		Name:      hostile,
		Arguments: json.RawMessage(`{"q":"SECRET_ARG"}`),
	})
	if !errors.Is(err, ErrUnknownTool) {
		t.Fatalf("unknown call err = %v", err)
	}
	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec); err != nil {
		t.Fatalf("log line invalid: %v: %s", err, buf.String())
	}
	if rec["tool"] != "unknown" || rec["status"] != "unknown" {
		t.Fatalf("log record = %v, want tool/status unknown", rec)
	}
	for _, marker := range []string{"evil.example", "SECRET", "628123", "@s.whatsapp.net"} {
		if strings.Contains(buf.String(), marker) {
			t.Fatalf("log leaked %q: %s", marker, buf.String())
		}
	}
}

// TestToolDiagnosticsPanicIsErrorNotOK proves a panicking tool is recorded as a
// failure, not a false "ok", while the panic still propagates unchanged to the
// caller (the scheduler's recovery stays the only backstop). The panic text is
// never stored or logged.
func TestToolDiagnosticsPanicIsErrorNotOK(t *testing.T) {
	const marker = "SECRET_PANIC|http://evil.example/token|628123@s.whatsapp.net"
	var buf bytes.Buffer
	c := newTestCatalog(t, []ai.Tool{fakeTool{
		spec: ai.ToolSpec{Name: "panic_tool"},
		exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			panic(marker)
		},
	}}, CatalogOptions{Logger: slog.New(slog.NewJSONHandler(&buf, nil))})

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_, _ = c.ExecuteCall(context.Background(), ai.ToolContext{}, NewTurnState(), ai.ToolCall{Name: "panic_tool"})
	}()
	if recovered != marker {
		t.Fatalf("panic did not propagate unchanged: %v", recovered)
	}

	got := c.Diagnostics()
	if len(got) != 1 {
		t.Errorf("ring length = %d, want 1: %+v", len(got), got)
	}
	if len(got) == 1 && (got[0].Name != "panic_tool" || got[0].Status != "error") {
		t.Errorf("entry = %+v, want panic_tool/error", got[0])
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal diagnostics: %v", err)
	}
	for _, m := range []string{"SECRET_PANIC", "evil.example", "628123", "@s.whatsapp.net"} {
		if strings.Contains(string(raw), m) {
			t.Fatalf("diagnostics leaked panic text %q: %s", m, raw)
		}
	}

	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec); err != nil {
		t.Fatalf("log line invalid: %v: %s", err, buf.String())
	}
	if rec["tool"] != "panic_tool" || rec["status"] != "error" {
		t.Fatalf("log record = %v, want panic_tool/error", rec)
	}
	for _, m := range []string{"SECRET_PANIC", "evil.example", "628123", "@s.whatsapp.net"} {
		if strings.Contains(buf.String(), m) {
			t.Fatalf("log leaked panic text %q: %s", m, buf.String())
		}
	}
}

// TestToolDiagnosticsStatuses pins every classification the ring may store:
// ok, error, denied, duplicate, capped and invalid_args. The raw error/result
// text must never be stored.
func TestToolDiagnosticsStatuses(t *testing.T) {
	c := newTestCatalog(t, []ai.Tool{
		fakeTool{spec: ai.ToolSpec{Name: "ok_tool"}, exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			return ai.ToolResult{Content: "SECRET_OK"}, nil
		}},
		fakeTool{spec: ai.ToolSpec{Name: "err_tool"}, exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			return ai.ToolResult{Content: "SECRET_ERR"}, errors.New("SECRET_RAW_ERROR")
		}},
		fakeTool{spec: ai.ToolSpec{Name: "owner_tool", OwnerOnly: true}, exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			return ai.ToolResult{Content: "owner"}, nil
		}},
		fakeTool{spec: ai.ToolSpec{Name: "dup_tool"}, exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			return ai.ToolResult{Content: "dup"}, nil
		}},
		fakeTool{spec: ai.ToolSpec{Name: "cap_tool", MaxSuccessPerTurn: 1}, exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			return ai.ToolResult{Content: "cap"}, nil
		}},
	}, CatalogOptions{})

	ctx := context.Background()
	state := NewTurnState()
	call := func(name, args string) {
		_, _ = c.ExecuteCall(ctx, ai.ToolContext{}, state, ai.ToolCall{Name: name, Arguments: json.RawMessage(args)})
	}
	call("ok_tool", `{}`)
	call("err_tool", `{}`)
	call("owner_tool", `{}`) // non-owner: denied
	call("dup_tool", `{}`)
	call("dup_tool", `{}`) // duplicate
	call("cap_tool", `{"i":1}`)
	call("cap_tool", `{"i":2}`)  // capped
	call("ok_tool", `{not json`) // invalid_args

	got := c.Diagnostics()
	wantNames := []string{"ok_tool", "cap_tool", "cap_tool", "dup_tool", "dup_tool", "owner_tool", "err_tool", "ok_tool"}
	wantStatus := []string{"invalid_args", "capped", "ok", "duplicate", "ok", "denied", "error", "ok"}
	if len(got) != len(wantNames) {
		t.Fatalf("ring length = %d, want %d: %+v", len(got), len(wantNames), got)
	}
	for i := range wantNames {
		if got[i].Name != wantNames[i] || got[i].Status != wantStatus[i] {
			t.Fatalf("entry %d = %+v, want %s/%s", i, got[i], wantNames[i], wantStatus[i])
		}
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal diagnostics: %v", err)
	}
	for _, marker := range []string{"SECRET", "not json", `{"i":`} {
		if strings.Contains(string(raw), marker) {
			t.Fatalf("diagnostics leaked %q: %s", marker, raw)
		}
	}
}
