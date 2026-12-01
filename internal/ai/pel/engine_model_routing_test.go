package pel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/provider"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
)

// Exercise the engine through the real provider, not just its internal tier.
func TestModelRoutingEngineWire(t *testing.T) {
	for _, tc := range []struct {
		name                string
		image, offline, pel bool
		failMain            bool
		text                string
		want                []string
	}{
		{name: "normal text starts main", text: "jelaskan topik ini dengan rinci", want: []string{"ai-chat-combo"}},
		{name: "short text fast", text: "oi", want: []string{"fast-combo"}},
		{name: "offline text fast", offline: true, text: "pesan saat owner offline", want: []string{"fast-combo"}},
		{name: "image uses same main", image: true, text: "apa isi gambar ini", want: []string{"ai-chat-combo"}},
		{name: "offline image uses same main", image: true, offline: true, text: "apa isi gambar ini", want: []string{"ai-chat-combo"}},
		{name: "text tool phases", pel: true, text: "teliti topik ini dengan rinci", want: []string{"ai-chat-combo", "fast-combo", "ai-chat-combo"}},
		{name: "image tool phases", pel: true, image: true, text: "teliti gambar ini dengan rinci", want: []string{"ai-chat-combo", "ai-chat-combo", "ai-chat-combo"}},
		{name: "image initial failover retained", pel: true, image: true, failMain: true, text: "teliti gambar ini dengan rinci", want: []string{"ai-chat-combo", "ai-chat-combo", "ai-chat-combo", "fast-combo", "fast-combo", "fast-combo"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var models []string
			successes, toolEffects := 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Model    string `json:"model"`
					Messages []struct {
						Content json.RawMessage `json:"content"`
					} `json:"messages"`
					Tools []json.RawMessage `json:"tools"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				models = append(models, body.Model)
				if r.URL.Path != "/chat/completions" || body.Model == "ag/gemini-3.1-flash-image" {
					t.Errorf("chat sent to image-edit endpoint/model: %s %s", r.URL.Path, body.Model)
				}
				sawImage := false
				for _, m := range body.Messages {
					sawImage = sawImage || strings.Contains(string(m.Content), "data:image/png;base64,c3ludGhldGlj")
				}
				if sawImage != tc.image {
					t.Errorf("image payload present=%v want=%v", sawImage, tc.image)
				}
				if tc.failMain && body.Model == "ai-chat-combo" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				successes++
				message := map[string]any{"content": "jawaban final"}
				if tc.pel && successes == 1 {
					message = map[string]any{"tool_calls": []any{map[string]any{
						"id": "search-1", "type": "function", "function": map[string]any{"name": "web_search", "arguments": `{"query":"synthetic"}`},
					}}}
				}
				if !tc.pel && len(body.Tools) != 0 {
					t.Error("direct/offline turn offered tools")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"model":   "underlying-model-not-a-gateway-alias",
					"choices": []any{map[string]any{"message": message, "finish_reason": "stop"}},
				})
			}))
			defer srv.Close()
			env := config.Env{APIBaseURL: srv.URL, Model: "ai-chat-combo", FastModel: "fast-combo",
				FallbackModel: "chat-fallback-combo", ImageEditModel: "ag/gemini-3.1-flash-image", PELEnabled: tc.pel}
			e := &Engine{Provider: provider.New(env), DB: testDB(t), Config: env,
				Tools: tools.NewCatalog(nil, tools.CatalogOptions{SearchBackend: func(context.Context, string) (string, error) {
					toolEffects++
					return "synthetic evidence", nil
				}})}
			req := TurnRequest{ChatJID: "model-wire@lid", SenderJID: "model-wire@lid", Text: tc.text, Offline: tc.offline}
			if tc.image {
				req.Images = []ai.MediaPart{{MimeType: "image/png", Data: []byte("synthetic")}}
			}
			if _, err := e.RunTurn(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(models, tc.want) {
				t.Fatalf("wire models=%v want=%v", models, tc.want)
			}
			wantEffects := 0
			if tc.pel {
				wantEffects = 1
			}
			if toolEffects != wantEffects {
				t.Fatalf("tool effects=%d want=%d", toolEffects, wantEffects)
			}
			rows, err := e.DB.ListAIMessages(context.Background(), req.ChatJID, 0)
			if err != nil || len(rows) != 2 {
				t.Fatalf("history rows=%d err=%v, want one user+assistant", len(rows), err)
			}
		})
	}
}

func TestModelRoutingRecoveryPinsTurnModel(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body.Model)
		message := map[string]any{"content": "jawaban akhir"}
		switch len(got) {
		case 1:
			message = map[string]any{"tool_calls": []any{map[string]any{
				"id": "one", "type": "function", "function": map[string]any{"name": "web_search", "arguments": `{"query":"synthetic"}`},
			}}}
		case 2, 3:
			message["content"] = `{"tool_calls":[{"name":"web_search","arguments":{"query":"x"}}]}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": message}}})
	}))
	defer srv.Close()
	env := config.Env{APIBaseURL: srv.URL, Model: "ai-chat-combo", FastModel: "fast-combo", FallbackModel: "chat-fallback-combo", PELEnabled: true}
	e := &Engine{Provider: provider.New(env), DB: testDB(t), Config: env,
		Tools: tools.NewCatalog(nil, tools.CatalogOptions{SearchBackend: func(context.Context, string) (string, error) { return "synthetic result", nil }})}
	if _, err := e.RunTurn(context.Background(), TurnRequest{ChatJID: "recovery@lid", SenderJID: "recovery@lid", Text: "teliti topik ini secara rinci"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"ai-chat-combo", "fast-combo", "chat-fallback-combo", "ai-chat-combo", "ai-chat-combo"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("models=%v want=%v", got, want)
	}
}
