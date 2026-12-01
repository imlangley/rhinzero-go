package tools

import (
	"context"
	"encoding/json"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
)

// invalidActionHint is the only text a malformed model action may surface.
// Raw field values and decoder errors stay out of the user path; the parent
// maps Terminal+NoWork Content to a UsageError message.
const invalidActionHint = "perintah AI-nya ga valid, coba ulang dengan format yang bener."

// NewCommandTools builds the F7a action tools over the finite actions
// manifest. backend is the trusted parent seam (typically dispatch
// ExecuteNested). A nil backend offers no tools, so an unwired runtime fails
// closed instead of exposing descriptors without an executor.
//
// Output descriptors are included so the parent output callback can own
// delivery. The existing native memory_save tool is not duplicated, and
// inventory-only source declarations are not offered.
func NewCommandTools(backend func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error)) []ai.Tool {
	if backend == nil {
		return nil
	}
	var out []ai.Tool
	for _, d := range actions.All() {
		if d.Native || d.NotOffered {
			continue
		}
		if d.Command == "" && !d.Output && !d.Routed() {
			continue
		}
		out = append(out, &commandTool{desc: d, backend: backend})
	}
	return out
}

type commandTool struct {
	desc    actions.Descriptor
	backend func(context.Context, ai.ToolContext, actions.Request) (ai.ToolResult, error)
}

func (t *commandTool) Spec() ai.ToolSpec { return t.desc.ToolSpec() }

// Eligible is the extra per-turn gate the Catalog rechecks before offering and
// before executing this tool. Media/role/URL facts come only from the trusted
// ToolContext.
func (t *commandTool) Eligible(tc ai.ToolContext) bool {
	return t.desc.Eligible == nil || t.desc.Eligible(tc)
}

func (t *commandTool) Execute(ctx context.Context, tc ai.ToolContext, raw json.RawMessage) (ai.ToolResult, error) {
	req, err := t.desc.Build(raw)
	if err != nil {
		// Bad model arguments are a no-work outcome: nothing was dispatched.
		// Deliberately return nil error so PEL does not classify this as a
		// genuine financial/provider failure; the parent turns Terminal+NoWork
		// Content into the single usage hint.
		return ai.ToolResult{
			Content:  invalidActionHint,
			IsError:  true,
			Terminal: true,
			NoWork:   true,
		}, nil
	}
	result, err := t.backend(ctx, tc, req)
	// One action per turn: delivery/feedback belongs to the action, so the PEL
	// loop must stop even when the backend reports a failure. NoWork is
	// preserved from the backend for the parent's AI-lease refund decision.
	result.Terminal = true
	return result, err
}
