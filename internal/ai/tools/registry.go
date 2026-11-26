package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// ErrDuplicateToolCall is returned when an exact-duplicate successful call
// is attempted within the same turn (name + canonical args, v1 dedupe).
var ErrDuplicateToolCall = errors.New("tools: duplicate tool call within turn")

// ErrUnknownTool is returned when the model calls a tool not in the catalog.
var ErrUnknownTool = errors.New("tools: unknown tool")

// ErrToolNotAllowed is returned when a tool fails the permission check.
var ErrToolNotAllowed = errors.New("tools: tool not allowed for this context")

// DefaultResultBudget is the per-tool output cap (v1 AI_TOOL_RESULT_CHAR_BUDGET).
const DefaultResultBudget = 12000

// CatalogOptions configures the catalog.
type CatalogOptions struct {
	DB            *store.DB     // for get_user_stats and owner-scoped checklists
	HTTPClient    *http.Client  // for web tools; nil → http.DefaultClient
	SearchBackend SearchBackend // nil → default Rhin gateway /search
	ResultBudget  int           // chars per result; 0 = DefaultResultBudget
	// APIBaseURL + APIKey are the Rhin gateway credentials the default
	// web_search/web_fetch use (v1 webTools.js /search, /web/fetch, Bearer key).
	// Empty APIBaseURL means not configured: the tools report it, no network.
	APIBaseURL string
	APIKey     string
}

// Catalog holds the full tool inventory and implements ai.Registry.
// Thread-safe for concurrent PEL loop turns when each turn has its own
// TurnState (state is never shared across turns).
type Catalog struct {
	tools map[string]ai.Tool
	opts  CatalogOptions
	// lookupIP is a package-private DNS seam for offline SSRF tests. Runtime
	// config cannot set it; provider endpoints are fixed constants below.
	lookupIP func(context.Context, string) ([]net.IP, error)
}

// SearchBackend fetches web search results given a plain-text query.
// The result is plain readable text (title + url + snippet lines,
// like v1 webSearch()).
type SearchBackend func(ctx context.Context, query string) (string, error)

// NewCatalog builds a Catalog with the given tools. Built-in tools are
// appended automatically (web_search, web_fetch, get_time_wib,
// get_user_stats, anime_search). The catalog owns all tool instances and
// they all share the same CatalogOptions (shared HTTP client, etc.).
func NewCatalog(extra []ai.Tool, opts CatalogOptions) *Catalog {
	c := &Catalog{opts: opts, tools: make(map[string]ai.Tool)}
	for _, t := range extra {
		c.tools[t.Spec().Name] = t
	}
	c.injectBuiltins()
	return c
}

// Get implements ai.Registry.
func (c *Catalog) Get(name string) (ai.Tool, bool) {
	t, ok := c.tools[name]
	return t, ok
}

// List implements ai.Registry (all tools, no filtering).
func (c *Catalog) List() []ai.Tool {
	out := make([]ai.Tool, 0, len(c.tools))
	for _, t := range c.tools {
		out = append(out, t)
	}
	return out
}

// AvailableTools returns only tools that pass the ToolContext gates:
// SafeBroadly (always), OwnerOnly (owner only), AdminOnly (admin only),
// RequiresMedia (only when HasMedia), and name-exclusion for built-ins
// that are not visible in some contexts (e.g. owner-only stats tools).
func (c *Catalog) AvailableTools(tc ai.ToolContext) []ai.ToolSpec {
	var out []ai.ToolSpec
	for _, t := range c.tools {
		s := t.Spec()
		if s.OwnerOnly && !tc.IsOwner {
			continue
		}
		if s.AdminOnly && !tc.IsAdmin {
			continue
		}
		if s.RequiresMedia && !tc.HasMedia {
			continue
		}
		out = append(out, s)
	}
	return out
}

// TurnState records per-turn state for dedupe and MaxSuccessPerTurn
// enforcement. A new state must be created for every chat turn.
type TurnState struct {
	seen   map[string]bool // "name:canonicalArgs" → true
	counts map[string]int  // toolName → successful call count
}

// Successes returns the number of successful calls for a tool name.
func (s *TurnState) Successes(name string) int { return s.counts[name] }

// NewTurnState creates a fresh state for one turn.
func NewTurnState() *TurnState {
	return &TurnState{
		seen:   make(map[string]bool),
		counts: make(map[string]int),
	}
}

// ExecuteCall runs one tool call, re-checking permissions and enforcing
// dedupe + MaxSuccessPerTurn. Returns the result to feed back to the
// model; ErrDuplicateToolCall and ErrToolNotAllowed are surfaced directly
// so the PEL engine can report them.
func (c *Catalog) ExecuteCall(ctx context.Context, tc ai.ToolContext, state *TurnState, call ai.ToolCall) (ai.ToolResult, error) {
	t, ok := c.tools[call.Name]
	if !ok {
		return ai.ToolResult{Content: fmt.Sprintf("unknown tool: %s", call.Name), IsError: true}, ErrUnknownTool
	}
	spec := t.Spec()

	// Permission re-check (never trust LLM — runtime guard mirrors the
	// spec-filter in AvailableTools).
	if spec.OwnerOnly && !tc.IsOwner {
		return ai.ToolResult{Content: "this tool is owner-only", IsError: true}, ErrToolNotAllowed
	}
	if spec.AdminOnly && !tc.IsAdmin {
		return ai.ToolResult{Content: "this tool is admin-only", IsError: true}, ErrToolNotAllowed
	}
	if spec.RequiresMedia && !tc.HasMedia {
		return ai.ToolResult{Content: "this tool requires an attached image", IsError: true}, ErrToolNotAllowed
	}

	// Validate JSON args (v1 toolCallDedupe: must be valid JSON object).
	if len(call.Arguments) > 0 && !json.Valid(call.Arguments) {
		return ai.ToolResult{Content: "invalid JSON arguments", IsError: true}, fmt.Errorf("tools: invalid JSON args")
	}

	// Dedup: canonical key = tool name + normalized args.
	key := canonicalKey(call.Name, call.Arguments)
	if state.seen[key] {
		return ai.ToolResult{Content: "duplicate call skipped", IsError: true}, ErrDuplicateToolCall
	}

	// MaxSuccessPerTurn cap.
	if spec.MaxSuccessPerTurn > 0 && state.counts[call.Name] >= spec.MaxSuccessPerTurn {
		msg := fmt.Sprintf("%s capped at %d successes per turn", call.Name, spec.MaxSuccessPerTurn)
		return ai.ToolResult{Content: msg, IsError: true}, nil
	}

	result, err := t.Execute(ctx, tc, call.Arguments)
	budget := c.opts.ResultBudget
	if budget <= 0 {
		budget = DefaultResultBudget
	}
	result.Content = truncateRunes(result.Content, budget)

	// Record success for dedupe and per-tool count only on non-error result.
	if !result.IsError && err == nil {
		state.seen[key] = true
		state.counts[call.Name]++
	}
	return result, err
}

// canonicalKey produces a stable, whitespace-collapsed key for dedup.
// Ported from v1 normalizeToolCallArgs + stableStringify.
func canonicalKey(name string, args json.RawMessage) string {
	var v any
	if len(args) == 0 {
		v = map[string]any{}
	} else {
		_ = json.Unmarshal(args, &v)
	}
	norm := normalize(v)
	b, _ := json.Marshal(norm) // sorted keys, trimmed strings
	return name + ":" + string(b)
}

func normalize(v any) any {
	switch v := v.(type) {
	case string:
		return strings.TrimSpace(v)
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = normalize(v[i])
		}
		return out
	case map[string]any:
		// Sort keys for stability.
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		// Collapse whitespace inside "query" values (v1 behaviour).
		sortStrings(keys)
		m := make(map[string]any, len(v))
		for _, k := range keys {
			mv := normalize(v[k])
			if k == "query" {
				if s, ok := mv.(string); ok {
					mv = strings.Join(strings.Fields(s), " ")
				}
			}
			// Lowercase scheme/host in URL-ish keys.
			if strings.HasSuffix(strings.ToLower(k), "url") && mv != nil {
				if s, ok := mv.(string); ok {
					if u, err := url.Parse(s); err == nil {
						mv = u.String()
					}
				}
			}
			m[k] = mv
		}
		return m
	default:
		return v
	}
}

func sortStrings(s []string) {
	for i := 0; i < len(s)-1; i++ {
		for j := i + 1; j < len(s); j++ {
			if s[i] > s[j] {
				s[i], s[j] = s[j], s[i]
			}
		}
	}
}

func truncateRunes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	// Rune-safe cut.
	cut := max
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}

// Compile the short-reply pattern once at package init. Mirrors v1
// config.cfg.ai_config.short_reply_pattern (toolkit/set/config.json).
var shortReplyPattern = regexp.MustCompile(`^(w+e+|we|woy?|woe+|oe+|oi+|p+|hm+|hmm+|hah+|lah+|apa|apadah|apa\s+dah|gatau|ya|y|ok|oke|sip|anj|anjir|njir|anying|asu|wkwk+|wk+)$`)

// IsShortReply returns true for casual micro-messages that bypass tools.
// Matches v1 SHORT_REPLY_PATTERN semantics ONLY (strict particle list from
// cfg.ai_config.short_reply_pattern): the ≤4-char fast path is NOT used here
// because real command words like "menu"/"afk" are also ≤4 chars.
func IsShortReply(text string) bool {
	if text = strings.TrimSpace(text); len(text) == 0 {
		return false
	}
	return shortReplyPattern.MatchString(strings.ToLower(text))
}
