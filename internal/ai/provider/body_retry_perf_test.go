package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// bodyRetryTransport answers exactly two calls: a reasoning_effort rejection
// then a success, capturing the raw wire body of each.
type bodyRetryTransport struct{ bodies [][]byte }

func (rt *bodyRetryTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	rt.bodies = append(rt.bodies, body)
	status := http.StatusOK
	payload := completionBody("gpt-5-mini", "retried")
	if len(rt.bodies) == 1 {
		status = http.StatusBadRequest
		payload = `{"error":"model does not support reasoning_effort"}`
	}
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(payload)),
	}, nil
}

// The retry must reuse the serialized messages (including vision parts) and
// change only reasoning_effort; no tool, prompt or quote text may drift.
func TestReasoningRetryReusesIdenticalBody(t *testing.T) {
	env := reasoningEnv("https://gateway.test", "high")
	env.Model = "gpt-5-mini"
	c := New(env)
	fake := &bodyRetryTransport{}
	c.http = &http.Client{Transport: fake}
	msgs := []ai.Message{
		{Role: ai.RoleSystem, Text: "persona sintetis"},
		{Role: ai.RoleUser, Text: "apa ini?", ImageInputs: []ai.MediaPart{{
			MimeType: "image/png", Data: []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'},
		}}},
	}
	resp, err := c.Complete(context.Background(), ai.ChatRequest{
		Tier: ai.TierMain, MaxAttempts: 1, Messages: msgs,
		Tools: []ai.ToolSpec{{
			Name: "web_search", Description: "search", Parameters: json.RawMessage(`{"type":"object"}`),
		}},
	})
	if err != nil || resp.Text != "retried" {
		t.Fatalf("complete = %q, %v; want retried", resp.Text, err)
	}
	if len(fake.bodies) != 2 {
		t.Fatalf("calls = %d, want 2 (reject + retry)", len(fake.bodies))
	}
	var first, second map[string]json.RawMessage
	if err := json.Unmarshal(fake.bodies[0], &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(fake.bodies[1], &second); err != nil {
		t.Fatal(err)
	}
	if string(first["reasoning_effort"]) != `"high"` {
		t.Fatalf("first effort = %s", first["reasoning_effort"])
	}
	if _, ok := second["reasoning_effort"]; ok {
		t.Fatal("retry still carried reasoning_effort")
	}
	delete(first, "reasoning_effort")
	if len(first) != len(second) {
		t.Fatalf("wire fields changed: %d vs %d", len(first), len(second))
	}
	for k, v := range first {
		if !bytes.Equal(v, second[k]) {
			t.Errorf("field %q changed: %s vs %s", k, v, second[k])
		}
	}
}
