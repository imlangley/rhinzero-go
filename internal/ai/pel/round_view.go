package pel

import (
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// prunedRoundView clears older complete tool exchanges only in the request
// view. Canonical messages and the latest exchange retain their full evidence.
func prunedRoundView(messages []ai.Message) []ai.Message {
	latest := -1
	for i := range messages {
		if toolExchangeEnd(messages, i) > i {
			latest = i
		}
	}
	if latest < 0 {
		return messages
	}
	view := append([]ai.Message(nil), messages...)
	for i := 0; i < latest; i++ {
		end := toolExchangeEnd(messages, i)
		if end <= i {
			continue
		}
		names := make([]string, 0, len(messages[i].ToolCalls))
		for _, call := range messages[i].ToolCalls {
			names = append(names, call.Name)
		}
		view[i] = ai.Message{Role: ai.RoleAssistant, Text: "[PRIOR TOOL CALL] " + strings.Join(names, ", ")}
		for j := i + 1; j <= end; j++ {
			view[j] = ai.Message{Role: ai.RoleUser, Text: "[PRIOR TOOL RESULT] " + messages[j].Name + " — already consumed; evidence retained for final synthesis."}
		}
		i = end
	}
	return view
}

func toolExchangeEnd(messages []ai.Message, start int) int {
	if messages[start].Role != ai.RoleAssistant || len(messages[start].ToolCalls) == 0 {
		return start
	}
	pending := make(map[string]bool, len(messages[start].ToolCalls))
	for _, call := range messages[start].ToolCalls {
		if call.ID == "" || pending[call.ID] {
			return start
		}
		pending[call.ID] = true
	}
	end := start
	for i := start + 1; i < len(messages) && messages[i].Role == ai.RoleTool; i++ {
		if !pending[messages[i].ToolCallID] {
			return start
		}
		delete(pending, messages[i].ToolCallID)
		end = i
	}
	if len(pending) != 0 {
		return start
	}
	// A tool image carrier rides directly after its tool result; keep it inside
	// the exchange so an older round's bytes are pruned with the result.
	for end+1 < len(messages) && isToolImageCarry(messages[end+1]) {
		end++
	}
	return end
}
