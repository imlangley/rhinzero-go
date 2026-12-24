package tools

import (
	"context"
	"encoding/json"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
)

// invalidActionHint is the only text a malformed model action may surface.
// Raw field values and decoder errors stay out of the user path. The result is
// a recoverable, non-terminal schema error so PEL can offer ONE corrected call;
// a second malformed result becomes a single safe no-work hint.
const invalidActionHint = "format aksi AI-nya ga valid. coba sekali lagi dengan format yang bener, atau jawab pertanyaannya langsung; belum ada aksi yang dijalankan."

// NewCommandTools builds the F7a action tools over the finite actions
// manifest. backend is the trusted parent seam (typically dispatch
// ExecuteNested). A nil backend offers no tools, so an unwired runtime fails
// closed instead of exposing descriptors without an executor.
//
// Output descriptors are included so the parent output callback can own
// delivery. The existing native memory_save tool is not duplicated.
func NewCommandTools(backend func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error)) []ai.Tool {
	if backend == nil {
		return nil
	}
	var out []ai.Tool
	for _, d := range actions.All() {
		if d.Native {
			continue
		}
		if d.Command == "" && !d.Output && !d.Routed() {
			continue
		}
		out = append(out, &commandTool{desc: d, spec: d.ToolSpec(), backend: backend})
	}
	return out
}

// RunsCommand reports whether a tool runs a bot command rather than a lookup.
func (c *Catalog) RunsCommand(name string) bool {
	_, ok := c.tools[name].(*commandTool)
	return ok
}

type commandTool struct {
	desc    actions.Descriptor
	spec    ai.ToolSpec // frozen at init; ToolSpec() is pure but rebuilt on every Spec() call
	backend func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error)
}

func (t *commandTool) Spec() ai.ToolSpec { return t.spec }

// Eligible is the extra per-turn gate the Catalog rechecks before offering and
// before executing this tool. Media/role/URL facts come only from the trusted
// ToolContext.
func (t *commandTool) Eligible(tc ai.ToolContext) bool {
	return t.desc.Eligible == nil || t.desc.Eligible(tc)
}

// PlanningEligible widens only the OFFERED catalog: a consumer whose declared
// input contract (desc.Consumes) could be produced by another tool stays
// visible so the model can plan that chain instead of guessing. Each probe
// reuses the descriptor's own eligibility on a copy with one candidate kind, so
// every non-media fact (role, group, URL, voice limit, consent) still decides.
// Execution never consults this; ExecuteCall keeps the strict Eligible gate.
func (t *commandTool) PlanningEligible(tc ai.ToolContext) bool {
	if t.Eligible(tc) {
		return true
	}
	for _, kind := range t.desc.Consumes {
		probe := tc
		probe.ArtifactKinds = []string{kind}
		if t.Eligible(probe) {
			return true
		}
	}
	return false
}

func (t *commandTool) Execute(ctx context.Context, tc ai.ToolContext, raw json.RawMessage) (ai.ToolResult, error) {
	req, err := t.desc.Build(raw)
	if err != nil {
		// Bad model arguments are a recoverable schema error, not a dispatched
		// action. Return a non-terminal IsError with a nil error so PEL can
		// offer one corrected call; the engine turns a second malformed result
		// into a single safe no-work hint. Nothing was dispatched, so no effect
		// is recorded. NoWork marks the malformed-args case; the parent reads it
		// only on Terminal results, so a non-terminal NoWork never refunds.
		return ai.ToolResult{Content: invalidActionHint, IsError: true, NoWork: true}, nil
	}
	result, err := t.backend(ctx, tc, req)
	// One action per turn: delivery/feedback belongs to the action, so the PEL
	// loop must stop even when the backend reports a failure. A successful
	// stage_only preparation is the exception: nothing was delivered, so the
	// turn stays open for the later tool that consumes it. NoWork is preserved
	// from the backend for the parent's AI-lease refund decision.
	if result.Staged && !result.IsError && !result.NoWork && err == nil {
		result.Terminal = false
		return result, err
	}
	result.Terminal = true
	return result, err
}
