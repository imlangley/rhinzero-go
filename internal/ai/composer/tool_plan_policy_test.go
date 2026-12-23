package composer

// Contract for the tool-planning policy block: it rides the planning path only
// (the handoff round reuses that prompt), it is guidance for action selection
// rather than a tool list, so it must not name actions and must stay small.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/actions"
)

// Synthetic planning cases (guidance only; no provider call and no measured
// saving). Each line names the action choice the policy must steer toward:
//   new scene + final attributes   -> one generation carrying size/style/count/caption
//   new scene, then "edit it"      -> one generation unless intermediate variants were asked
//   attached/quoted image + edit   -> edit that image, keep its identity
//   original + edited requested    -> deliver both, never replace the original
//   plain pinsticker request       -> one built-in search+send, no chained consumer
//   search then separate consumer  -> search once, consumer per returned handle
//   how-to/capability question     -> text answer, no tool call
//   unfinished task / done result  -> continue only while unfinished, stop when complete
// V1 comparison (read-only sibling e368ae3): aiRuntimeCommands.js:3 passes the
// final generation attributes in the one text2img cfg.gen; :51 and
// Events/search.js:451 make pinsticker one search+send; Events/ai.js:350 edits
// the attached image. This policy is guidance, not a measured saving; the
// per-action credit lease is unchanged.

const toolPlanPolicyMarker = "[TOOL PLAN POLICY]"

// toolPlanPolicyBlock isolates the policy section of an assembled planning
// prompt. Turn blocks are joined with blank lines and the policy block uses
// single newlines, so the section ends at the next blank line.
func toolPlanPolicyBlock(t *testing.T, sys string) string {
	t.Helper()
	i := strings.Index(sys, toolPlanPolicyMarker)
	if i < 0 {
		t.Fatalf("planning prompt missing %q:\n%s", toolPlanPolicyMarker, sys)
	}
	block := sys[i:]
	if j := strings.Index(block, "\n\n"); j >= 0 {
		block = block[:j]
	}
	return block
}

// The policy governs tool planning only. Tool-free synthesis and direct chat
// must not be told how to pick actions they cannot call.
func TestToolPlanPolicyOnlyOnPlanningPath(t *testing.T) {
	tools := specsOf("action_text2img", "action_imageedit", "action_sticker")
	for _, path := range []ai.PromptPath{ai.PathDirectDefault, ai.PathDirectOffline, ai.PathFinalSynthesis} {
		msgs := mustCompose(t, ComposeInput{Path: path, Tools: tools})
		if sys := systemText(t, msgs); strings.Contains(sys, toolPlanPolicyMarker) {
			t.Errorf("path %v carries tool plan policy but cannot call tools", path)
		}
	}

	msgs := mustCompose(t, ComposeInput{Path: ai.PathToolPlanning, Tools: tools})
	if got := strings.Count(systemText(t, msgs), toolPlanPolicyMarker); got != 1 {
		t.Errorf("planning prompt policy count = %d, want exactly 1", got)
	}
}

// The handoff round after a delivered media producer reuses the same planning
// system prompt. Composing the same planning input again must yield the same
// policy text (the block itself is time-free), and it must appear once.
func TestToolPlanPolicyReusedOnHandoffRound(t *testing.T) {
	in := ComposeInput{Path: ai.PathToolPlanning, Tools: specsOf("action_text2img", "action_imageedit", "action_sticker")}
	first := toolPlanPolicyBlock(t, systemText(t, mustCompose(t, in)))
	second := toolPlanPolicyBlock(t, systemText(t, mustCompose(t, in)))
	if first != second {
		t.Errorf("planning policy not stable across planning/handoff composition:\nfirst:\n%s\nsecond:\n%s", first, second)
	}
}

// The policy must cover the action-selection rules the operator asked for:
// minimal actions, one generation absorbing future edit attributes, attached
// image identity, requested original+edited, stop/continue, how-to, media
// consent, handle reuse, dependency order and no pre-outcome success claims.
func TestToolPlanPolicyContent(t *testing.T) {
	sys := systemText(t, mustCompose(t, ComposeInput{
		Path:  ai.PathToolPlanning,
		Tools: specsOf("action_text2img", "action_imageedit", "action_sticker", "action_smeme"),
	}))
	block := toolPlanPolicyBlock(t, sys)

	for _, want := range []string{
		"Infer the goal from the whole message",
		"typos, slang and aliases",
		"never require exact command words",
		"Tools describe what you can plan",
		"use a listed producer first",
		"Do not ask the user to run commands manually",
		"fewest actions",
		"including output, amount and caption",
		"new image generation absorbs every final requested attribute",
		"Do not generate a new scene then edit it again",
		"explicitly asked for intermediate variants",
		"Editing an attached or quoted image preserves that image's identity",
		"never recreate it as a fresh generation",
		"asks for the original and an edited version, deliver both",
		"do not replace the original",
		"stage_only:true",
		"ONLY another action's input is an intermediate",
		"ONE short natural waiting line",
		"in your persona, not a template",
		"Never say it succeeded or finished",
		"confirmation-required action already ran",
		"no second waiting line",
		"Continue only when the user's task is unfinished",
		"stop after completion",
		"Dependency order is serial",
		"independent reads may batch",
		"side effects run one at a time",
		"How-to and capability questions are answered in text",
		"do not call tools just to show or describe them",
		"Never send media the user did not ask for",
		"Reuse the exact artifact handle",
		"never invent an ID",
		"re-analyze",
		"claim hidden vision",
		"Never claim success before the actual tool result",
		"apply to every action",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("policy missing rule %q:\n%s", want, block)
		}
	}
}

// The waiting line is written by the model once per tool turn, before the
// calls, and never asserts an outcome: the engine sends only the first one as
// progress, so a rule that asked for a new line every round would be dropped
// text. Exactly one policy line may carry it.
func TestToolPlanPolicyWaitingLineRule(t *testing.T) {
	block := toolPlanPolicyBlock(t, systemText(t, mustCompose(t, ComposeInput{
		Path:  ai.PathToolPlanning,
		Tools: specsOf("action_menu", "action_text2img", "action_imageedit"),
	})))
	var lines []string
	for _, line := range strings.Split(block, "\n") {
		if strings.Contains(line, "waiting line") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("waiting-line rules = %d, want exactly 1:\n%s", len(lines), block)
	}
	for _, want := range []string{"ONE short natural", "Never say it succeeded or finished", "no second waiting line"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("waiting-line rule missing %q:\n%s", want, lines[0])
		}
	}
}

// The policy generalizes actions; it must not become a second tool catalog.
// It is emitted for synthetic-only catalogs too, proving it is not gated on a
// fixed list of real action names.
func TestToolPlanPolicyGeneralizesActions(t *testing.T) {
	msgs := mustCompose(t, ComposeInput{
		Path:  ai.PathToolPlanning,
		Tools: specsOf("synth_alpha_probe", "synth_beta_probe"),
	})
	sys := systemText(t, msgs)
	block := toolPlanPolicyBlock(t, sys)

	for _, name := range []string{
		"synth_alpha_probe", "synth_beta_probe",
		"action_text2img", "action_imageedit", "action_sticker", "action_pinterest",
		"action_pinsticker", "web_search", "web_fetch",
	} {
		if strings.Contains(block, name) {
			t.Errorf("policy names tool %q; the rule must generalize actions:\n%s", name, block)
		}
	}
	if strings.Contains(block, "action_") {
		t.Errorf("policy contains a fixed action list:\n%s", block)
	}
	// No additional catalog: exactly one heading line. The baseline web
	// instruction also references the section name inline, so count standalone
	// heading lines instead of every mention.
	headings := 0
	for _, line := range strings.Split(sys, "\n") {
		if strings.TrimSpace(line) == "[AVAILABLE TOOL CAPABILITIES]" {
			headings++
		}
	}
	if headings != 1 {
		t.Errorf("planning prompt has %d tool catalog headings, want 1", headings)
	}
}

// The policy budget stays modest so it does not duplicate ten fluffy rules or
// crowd the existing planning prompt.
func TestToolPlanPolicyBudget(t *testing.T) {
	sys := systemText(t, mustCompose(t, ComposeInput{
		Path:  ai.PathToolPlanning,
		Tools: specsOf("action_text2img", "action_imageedit"),
	}))
	block := toolPlanPolicyBlock(t, sys)
	// 1900/480 includes the operator-required waiting-line rule; the block stays
	// a short policy, not a second tool catalog.
	if len(block) > 1900 {
		t.Errorf("policy block %d chars, budget 1900:\n%s", len(block), block)
	}
	if got := Estimate(block); got > 480 {
		t.Errorf("policy block ~%d tokens, budget 480", got)
	}
}

// A plain Pinterest sticker is one built-in call, not a gallery-then-consumer
// chain and not a custom meme caption. The multi-stage rule stays for requests
// that really end in a separate consumer.
func TestImageQueryPlannerPinstickerIsOneCall(t *testing.T) {
	block := buildImageQueryPlannerBlock(specsOf(
		"action_pinterest", "action_pinsticker", "action_sticker", "action_smeme",
	))
	for _, want := range []string{
		"one call searches and sends one plain sticker",
		"already complete",
		"not a custom meme caption",
		"never chain it",
		"explicitly asked for a further edit",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("planner missing pinsticker rule %q:\n%s", want, block)
		}
	}
	// The separate-consumer rule must survive for non-pinsticker chains.
	if !strings.Contains(block, "buatin stiker meme X") || !strings.Contains(block, "once per returned") {
		t.Errorf("planner dropped the separate-consumer rule:\n%s", block)
	}
}

// A tool field without its own description must be explained once in the shared
// block, else the model sees a bare name.
func TestSharedToolFieldsAreExplained(t *testing.T) {
	for _, d := range actions.All() {
		var schema struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(d.Parameters, &schema); err != nil {
			t.Fatalf("%s schema: %v", d.Source, err)
		}
		for name, field := range schema.Properties {
			if field.Description == "" && !strings.Contains(toolPlanPolicy, "\n- "+name+": ") {
				t.Errorf("%s.%s has no description anywhere", d.Source, name)
			}
		}
	}
}
