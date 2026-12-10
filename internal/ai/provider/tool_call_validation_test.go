package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func toolCallResponseBody(finish string, calls ...map[string]any) string {
	body := map[string]any{
		"choices": []any{map[string]any{
			"message":       map[string]any{"content": nil, "tool_calls": calls},
			"finish_reason": finish,
		}},
		"model": "main-model",
	}
	b, _ := json.Marshal(body)
	return string(b)
}

func toolCall(id, name, args string) map[string]any {
	return map[string]any{
		"id":   id,
		"type": "function",
		"function": map[string]any{
			"name":      name,
			"arguments": args,
		},
	}
}

func toolCallServer(t *testing.T, body string) (*httptest.Server, *int32) {
	t.Helper()
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &requests
}

func toolCallRequest() ai.ChatRequest {
	return ai.ChatRequest{
		Tier: ai.TierMain,
		Tools: []ai.ToolSpec{{
			Name:        "web_search",
			Description: "search the web",
			Parameters:  json.RawMessage(`{"type":"object"}`),
		}},
	}
}

// One malformed call in a batch must fail the whole completion before any
// caller can execute the valid calls beside it.
func TestCompletionRejectsInvalidToolCallBatches(t *testing.T) {
	const secret = "sk-private-args-and-content"
	cases := []struct {
		name   string
		finish string
		calls  []map[string]any
		want   string
	}{
		{
			name:   "blank id",
			finish: "tool_calls",
			calls:  []map[string]any{toolCall("", "web_search", `{"query":"go"}`)},
			want:   "id",
		},
		{
			name:   "valid call beside blank id",
			finish: "tool_calls",
			calls: []map[string]any{
				toolCall("call_ok", "web_search", `{"query":"go"}`),
				toolCall("", "web_fetch", `{"url":"https://example.com/`+secret+`"}`),
			},
			want: "id",
		},
		{
			name:   "whitespace id",
			finish: "tool_calls",
			calls:  []map[string]any{toolCall("   ", "web_search", `{"query":"go"}`)},
			want:   "id",
		},
		{
			name:   "duplicate id in same batch",
			finish: "tool_calls",
			calls: []map[string]any{
				toolCall("call_1", "web_search", `{"query":"first"}`),
				toolCall("call_1", "web_fetch", `{"url":"https://example.com/`+secret+`"}`),
			},
			want: "duplicate",
		},
		{
			name:   "empty name",
			finish: "tool_calls",
			calls:  []map[string]any{toolCall("call_1", "", `{}`)},
			want:   "name",
		},
		{
			name:   "whitespace name",
			finish: "tool_calls",
			calls:  []map[string]any{toolCall("call_1", "  ", `{}`)},
			want:   "name",
		},
		{
			name:   "invalid json arguments",
			finish: "tool_calls",
			calls:  []map[string]any{toolCall("call_1", "web_search", `{"query":"`+secret)},
			want:   "argument",
		},
		{
			name:   "non-object arguments",
			finish: "tool_calls",
			calls:  []map[string]any{toolCall("call_1", "web_search", `["`+secret+`"]`)},
			want:   "argument",
		},
		{
			name:   "length finish with valid-looking call",
			finish: "length",
			calls:  []map[string]any{toolCall("call_1", "web_search", `{"query":"`+secret+`"}`)},
			want:   "length",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, requests := toolCallServer(t, toolCallResponseBody(tc.finish, tc.calls...))
			resp, err := New(testEnv(srv.URL)).Complete(context.Background(), toolCallRequest())
			if err == nil {
				t.Fatal("malformed tool call batch accepted")
			}
			if len(resp.ToolCalls) != 0 {
				t.Fatalf("partial tool calls returned: %+v", resp.ToolCalls)
			}
			if !strings.Contains(strings.ToLower(err.Error()), tc.want) {
				t.Fatalf("error %q does not name %q", err, tc.want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaks raw arguments: %v", err)
			}
			if len(err.Error()) > 200 {
				t.Fatalf("error is unbounded (%d bytes): %v", len(err.Error()), err)
			}
			// A malformed structured response is permanent: no same-model retry
			// and no fallback-model cascade.
			if got := atomic.LoadInt32(requests); got != 1 {
				t.Fatalf("provider requests = %d, want 1 (no retry/failover)", got)
			}
		})
	}
}

func TestCompletionPreservesValidToolCalls(t *testing.T) {
	want := []struct {
		id, name, args string
	}{
		{"call_a", "web_search", `{"query":"first"}`},
		{"call_b", "web_fetch", `{"url":"https://example.com/x"}`},
		{"call_c", "no_args_tool", ""},
	}
	calls := make([]map[string]any, 0, len(want))
	for _, w := range want {
		calls = append(calls, toolCall(w.id, w.name, w.args))
	}
	srv, requests := toolCallServer(t, toolCallResponseBody("tool_calls", calls...))

	resp, err := New(testEnv(srv.URL)).Complete(context.Background(), toolCallRequest())
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if got := atomic.LoadInt32(requests); got != 1 {
		t.Fatalf("provider requests = %d, want 1", got)
	}
	if resp.FinishReason != "tool_calls" {
		t.Fatalf("finish reason = %q", resp.FinishReason)
	}
	if len(resp.ToolCalls) != len(want) {
		t.Fatalf("tool calls = %d, want %d", len(resp.ToolCalls), len(want))
	}
	for i, w := range want {
		got := resp.ToolCalls[i]
		if got.ID != w.id || got.Name != w.name {
			t.Fatalf("call %d = %+v, want id=%q name=%q", i, got, w.id, w.name)
		}
		if string(got.Arguments) != w.args {
			t.Fatalf("call %d arguments = %q, want %q (unchanged)", i, got.Arguments, w.args)
		}
	}
}
