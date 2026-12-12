package provider

// Wire proof for the profile-photo tool's image: the exact avatar bytes become a
// real image_url data URI in the user-role content parts, and an image turn with
// no separate vision model still resolves to the operator's vision chain
// (ai-chat-combo), not the image-edit model. This is serialization evidence, not
// a model-semantics claim.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func TestChatVisionWireCarriesRealImageURL(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatalf("png: %v", err)
	}
	pic := buf.Bytes()

	var model string
	var body wireRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		model = body.Model
		_, _ = w.Write([]byte(completionBody(body.Model, "ok")))
	}))
	defer srv.Close()

	if _, err := New(operatorModelEnv(srv.URL)).Complete(context.Background(), ai.ChatRequest{
		Tier: ai.TierVision,
		Messages: []ai.Message{{
			Role: ai.RoleUser, Text: "lihat pp ini",
			ImageInputs: []ai.MediaPart{{MimeType: "image/png", Data: pic}},
		}},
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if model != "ai-chat-combo" {
		t.Fatalf("vision model = %q, want the main chat model when no VisionModel is set", model)
	}
	raw, err := json.Marshal(body.Messages)
	if err != nil {
		t.Fatal(err)
	}
	want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pic)
	if !strings.Contains(string(raw), want) || !strings.Contains(string(raw), `"type":"image_url"`) {
		t.Fatalf("wire messages missing the exact image_url part: %s", raw)
	}
}
