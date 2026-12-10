package actions

// Internal staging — a composition producer can be asked to prepare its result
// for a later tool instead of delivering it. The field is advertised only on
// producers; every other action keeps its exact schema and rejects it.

import (
	"encoding/json"
	"testing"
)

func TestInternalStageSchemaOnlyOnProducers(t *testing.T) {
	producers := 0
	for _, d := range All() {
		var schema struct {
			Properties map[string]struct {
				Type string `json:"type"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(d.Parameters, &schema); err != nil {
			t.Fatalf("%s schema: %v", d.Source, err)
		}
		prop, ok := schema.Properties["stage_only"]
		if len(d.Produces) > 0 {
			producers++
			if !ok || prop.Type != "boolean" {
				t.Errorf("%s is a producer but stage_only = %+v", d.Source, prop)
			}
			continue
		}
		if ok {
			t.Errorf("%s is not a producer but advertises stage_only", d.Source)
		}
	}
	if producers == 0 {
		t.Fatal("no composition producer in the catalog")
	}
}

func TestInternalStageBuildAcceptedAndDefaultFalse(t *testing.T) {
	if req := mustBuild(t, "tt", `{"url":"https://example.com/v","stage_only":true}`); !req.StageOnly {
		t.Fatalf("stage_only = false, want true: %+v", req)
	}
	if req := mustBuild(t, "tt", `{"url":"https://example.com/v"}`); req.StageOnly {
		t.Fatalf("omitted stage_only = true, want false: %+v", req)
	}
	if req := mustBuild(t, "tt", `{"url":"https://example.com/v","stage_only":false}`); req.StageOnly {
		t.Fatalf("explicit stage_only=false = true: %+v", req)
	}
}

func TestInternalStageRejectsWrongType(t *testing.T) {
	for _, raw := range []string{
		`{"url":"https://example.com/v","stage_only":"true"}`,
		`{"url":"https://example.com/v","stage_only":1}`,
		`{"url":"https://example.com/v","stage_only":null}`,
	} {
		if _, err := descriptor(t, "tt").Build(json.RawMessage(raw)); err == nil {
			t.Errorf("tt accepted stage_only %s", raw)
		}
	}
}

func TestInternalStageRejectedOnNonProducer(t *testing.T) {
	for _, raw := range []string{`{"stage_only":true}`, `{"msg":"hai","stage_only":true}`} {
		if _, err := descriptor(t, "menu").Build(json.RawMessage(raw)); err == nil {
			t.Errorf("menu accepted stage_only: %s", raw)
		}
	}
	if _, err := descriptor(t, "kick").Build(json.RawMessage(`{"target":"x","stage_only":true}`)); err == nil {
		t.Error("kick accepted stage_only")
	}
}

func TestInternalStageResolvePayloadPreservesStageOnly(t *testing.T) {
	req := mustBuild(t, "tt", `{"ref":"prev","stage_only":true}`)
	if !req.StageOnly {
		t.Fatalf("ref-only build lost stage_only: %+v", req)
	}
	resolved, err := ResolvePayload(req, "https://example.com/v")
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.StageOnly || resolved.URL != "https://example.com/v" {
		t.Fatalf("resolved = %+v, want stage_only preserved with the resolved URL", resolved)
	}
}
