package tools

// Guards the PLANNING visibility / EXECUTION eligibility split: a consumer with
// a declared input contract (actions.Descriptor.Consumes) stays offered so the
// model can plan the producing step, while ExecuteCall still demands the real
// input. The offer must never depend on the user's prose and must never loosen
// a role/URL/voice/consent fact.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
)

func planningTestCatalog(t *testing.T, calls *int) *Catalog {
	t.Helper()
	return newActionCatalog(t, func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error) {
		*calls++
		return ai.ToolResult{Content: "ok"}, nil
	})
}

// A URL-only sound-sticker request used to hide action_soundsticker entirely,
// so the model could neither plan nor answer honestly. The offer now comes from
// the declared video contract alone: spelling and wording of the request must
// not change the offered set.
func TestPlanningEligibilityURLOnlyOffersMediaConsumers(t *testing.T) {
	calls := 0
	c := planningTestCatalog(t, &calls)
	base := ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net", HasURL: true}
	want := []string{"action_soundsticker", "action_sticker", "action_imageedit", "action_convert_media"}

	var reference map[string]bool
	for _, text := range []string{
		"ini buatin sriker audio jg https://example.com/video",
		"bikin soundsticker dari link ini",
		"buatin sound sticker dari video di link itu",
		"soundstiker dong dari url ini",
		"jadikan stiker suara dari video link tadi",
		"sound stiker",
	} {
		tc := base
		tc.UserText = text
		names := availableNames(c, tc)
		for _, name := range want {
			if !names[name] {
				t.Fatalf("%q: %s missing from the planning offer", text, name)
			}
		}
		if reference == nil {
			reference = names
			continue
		}
		if len(names) != len(reference) {
			t.Fatalf("%q: %d tools offered, want the same %d as the plain request", text, len(names), len(reference))
		}
		for name := range reference {
			if !names[name] {
				t.Fatalf("%q: offer differs from the plain request: %s missing", text, name)
			}
		}
	}
	if calls != 0 {
		t.Fatalf("planning offer executed the backend %d times", calls)
	}
}

// Planning visibility is not execution permission: without a real video the
// call is still denied and never reaches the backend.
func TestPlanningEligibilityExecutionStaysStrict(t *testing.T) {
	calls := 0
	c := planningTestCatalog(t, &calls)
	urlOnly := ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net", HasURL: true}
	if !availableNames(c, urlOnly)["action_soundsticker"] {
		t.Fatal("soundsticker must stay visible for planning")
	}
	if _, err := c.ExecuteCall(context.Background(), urlOnly, NewTurnState(), ai.ToolCall{
		Name: "action_soundsticker", Arguments: json.RawMessage(`{}`),
	}); !errors.Is(err, ErrToolNotAllowed) {
		t.Fatalf("url-only execute err = %v, want ErrToolNotAllowed", err)
	}
	if calls != 0 {
		t.Fatalf("backend called %d times without a real video", calls)
	}

	// Only a runtime-issued video artifact enables execution.
	withVideo := urlOnly
	withVideo.ArtifactKinds = []string{"video"}
	if _, err := c.ExecuteCall(context.Background(), withVideo, NewTurnState(), ai.ToolCall{
		Name: "action_soundsticker", Arguments: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatalf("artifact-video execute err = %v", err)
	}
	if calls != 1 {
		t.Fatalf("backend calls = %d, want 1", calls)
	}
}

// A declared input contract must not widen a role, URL or voice fact.
func TestPlanningEligibilityKeepsNonMediaFacts(t *testing.T) {
	calls := 0
	c := planningTestCatalog(t, &calls)
	dm := ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net"}
	names := availableNames(c, dm)
	// setdesc consumes text but is group-manager only.
	if names["action_setdesc"] {
		t.Fatal("setdesc offered outside group admin despite its text contract")
	}
	// ytdlp consumes url but needs a trusted URL.
	if names["action_ytdlp"] {
		t.Fatal("ytdlp offered without a trusted URL")
	}

	admin := dm
	admin.IsGroup, admin.IsBotAdmin, admin.IsAdmin = true, true, true
	if !availableNames(c, admin)["action_setdesc"] {
		t.Fatal("setdesc missing for group admin")
	}
	withURL := dm
	withURL.HasURL = true
	if !availableNames(c, withURL)["action_ytdlp"] {
		t.Fatal("ytdlp missing with a trusted URL")
	}

	// voice consumes text; its offer still follows the trusted provider limit.
	limited := dm
	limited.VoiceLimitHit = true
	names = availableNames(c, limited)
	if names["action_voice"] || !names["action_voice_limit"] {
		t.Fatal("voice offer must follow the trusted limit, not its text contract")
	}
}

// Spec-level gates (RequiresMedia, owner) are unchanged: only the descriptor's
// own eligibility is probed, and only with candidate artifact kinds.
func TestPlanningEligibilityKeepsSpecGates(t *testing.T) {
	mediaTool := fakeTool{
		spec: ai.ToolSpec{Name: "media_tool", RequiresMedia: true},
		exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			return ai.ToolResult{Content: "done"}, nil
		},
	}
	ownerTool := fakeTool{
		spec: ai.ToolSpec{Name: "owner_tool", OwnerOnly: true},
		exec: func(context.Context, ai.ToolContext, json.RawMessage) (ai.ToolResult, error) {
			return ai.ToolResult{Content: "done"}, nil
		},
	}
	c := NewCatalog([]ai.Tool{mediaTool, ownerTool}, CatalogOptions{})
	names := availableNames(c, ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net"})
	if names["media_tool"] || names["owner_tool"] {
		t.Fatal("planning must not widen RequiresMedia/OwnerOnly gates")
	}
}

// The probe must not write into the caller's artifact slice.
func TestPlanningEligibilityDoesNotMutateToolContext(t *testing.T) {
	calls := 0
	c := planningTestCatalog(t, &calls)
	kinds := make([]string, 1, 4)
	kinds[0] = "image"
	tc := ai.ToolContext{ChatJID: "6281@s.whatsapp.net", SenderJID: "6281@s.whatsapp.net", ArtifactKinds: kinds}
	_ = c.AvailableTools(tc)
	if kinds[0] != "image" || len(kinds) != 1 {
		t.Fatalf("planning offer mutated the caller's artifacts: %v", kinds)
	}
	if spare := kinds[:cap(kinds)]; spare[1] != "" {
		t.Fatalf("planning probe wrote into the caller's artifact backing array: %v", spare)
	}
}
