package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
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

// resultTruncMarker makes a budget cut explicit instead of silently dropping the
// tail, so the model never treats a clipped tool result as complete.
const resultTruncMarker = "\n\n[result truncated]"

// CatalogOptions configures the catalog.
type CatalogOptions struct {
	DB            *store.DB     // for get_user_stats and owner-scoped checklists
	HTTPClient    *http.Client  // for web tools; nil → http.DefaultClient
	SearchBackend SearchBackend // nil → default Rhin gateway /search
	// RhinAPI is the shared RhinAPI gateway client used only as the last-resort
	// web_search fallback after the default primary search fails. Nil disables it.
	RhinAPI      *rhinapi.Client
	ResultBudget int // chars per result; 0 = DefaultResultBudget
	// WebFetchContextBudget is the per-page web_fetch context cap (V1
	// WEB_FETCH_CONTEXT_CHAR_BUDGET). Multi-page results may use twice this.
	WebFetchContextBudget int
	// APIBaseURL + APIKey are the Rhin gateway credentials the default
	// web_search/web_fetch use (v1 webTools.js /search, /web/fetch, Bearer key).
	// Empty APIBaseURL means not configured: the tools report it, no network.
	APIBaseURL string
	APIKey     string
	// WebFetchModel is the gateway extractor model for /web/fetch
	// (v1 WEB_FETCH_MODEL, default "tavily"). Independent of the chat models.
	WebFetchModel string
	// FetchURLsMax bounds one web_fetch batch (v1 WEB_FETCH_URLS_MAX 1..8,
	// default 5). Zero keeps the default.
	FetchURLsMax int
	// SearchModel is the gateway model for /search (v1 SEARCH_MODEL, default
	// "tavily"). Independent of the chat models.
	SearchModel string
	// SearchFallbackModel is the v1 SEARCH_FALLBACK_MODEL alternate used when
	// the primary returns no results (default "searxng").
	SearchFallbackModel string
	// PersonSearchModel is the v1 PERSON_SEARCH_MODEL for OSINT-style queries
	// (default: SearchModel).
	PersonSearchModel string
	// Now is the test seam for the time tools; nil means time.Now.
	Now func() time.Time
	// LyricsBackend performs the v1 lyrics lookup (services/lyrics.js) against
	// the operator-configured lyrics service. Nil keeps search_lyrics out of
	// the catalog instead of faking NOT FOUND.
	LyricsBackend func(ctx context.Context, query string) (string, error)
	// GroupInfoBackend supplies verified, chat-scoped group metadata from the
	// parent's trusted GroupLister. Group tools never read WA metadata directly.
	GroupInfoBackend func(ctx context.Context, groupJID, viewerJID string) (ToolGroupInfo, error)
	// GroupMembersBackend supplies the current group's verified roster (names
	// optional) for get_group_members. groupJID is authoritative and never
	// model-controlled.
	GroupMembersBackend func(ctx context.Context, groupJID string) ([]ToolGroupMember, error)
	// UserInfoBackend resolves a chat-scoped member to a verified profile view.
	// chatJID is authoritative and never model-controlled; the backend must
	// return Allowed=false for unverified digit/PN/LID guesses or outsiders.
	UserInfoBackend func(ctx context.Context, chatJID, viewerJID, targetJID string, isGroup bool) (ToolUserInfo, error)
	// SelfStatsBackend loads the CURRENT private speaker's profile plus live
	// credit status. senderJID/isOwner are authoritative; the model never picks
	// a target. Group turns must not call it (group output carries no money).
	SelfStatsBackend func(ctx context.Context, senderJID string, isOwner bool) (ToolSelfStats, error)
	// ProfilePhotoBackend returns a user's avatar bytes through the same bounded
	// native transport as .getpp. ok=false with a nil error means "no photo"
	// (not set or hidden); the tool reports that honestly instead of failing.
	// Bytes are transient provider input only and are never stored.
	ProfilePhotoBackend func(ctx context.Context, jid string) (data []byte, mime string, ok bool, err error)
	// Logger, when set, receives one bounded diagnostic record per tool
	// invocation (name/status/duration/truncated). It never logs arguments,
	// result content, URLs or JIDs. Nil disables diagnostics.
	Logger *slog.Logger
}

// ToolGroupInfo is the privacy whitelist the parent may pass to group tools.
// No credits, plans, invite links, raw metadata or private profile fields.
// MemberNames/MemberAlts only pair a member's own JID with its display name
// and its verified other PN/LID form; they carry no phone book or About data.
type ToolGroupInfo struct {
	JID          string
	Subject      string
	Topic        string
	Owner        string
	Description  string
	Created      string
	MemberCount  int
	AdminCount   int
	Admins       []string          // verified member JIDs/names only
	Members      []string          // verified member JIDs, used for local stats only
	MemberNames  map[string]string // primary member JID -> display name (non-empty only)
	MemberAlts   map[string]string // primary member JID -> verified alternate PN/LID form
	Announce     bool
	Locked       bool
	EphemeralH   int
	JoinApproval bool
	BotFeatures  map[string]bool
}

// ToolGroupMember is one roster entry for get_group_members: a canonical JID,
// its verified alternate PN/LID form when known, an optional display name and a
// chat-local admin flag. No About, phone or private profile fields.
type ToolGroupMember struct {
	JID    string
	AltJID string
	Name   string
	Admin  bool
}

// ToolSelfStats is the current private speaker's own profile plus live credit
// status. HasProfile=false means no row exists (the tool reports no-data, not
// invented zeros). Credit pointers are nil when a number is not meaningful
// (owner unlimited, the unlimited PeriodUsed anomaly, or a stale profile
// window) so the model cannot present a fabricated value. WindowCurrent says
// whether the profile snapshot belongs to WindowKey.
type ToolSelfStats struct {
	HasProfile     bool
	JID            string
	Plan           string
	Affinity       string // effective/computed tier
	StoredAffinity string // explicit valid override, reported separately
	XP             int64
	AIUsageCount   int64
	CommandCount   int64
	// Private-chat activity counters (DM only). Group activity lives in
	// group_member_stats and never mixes into these.
	PCMessages         int64
	PCCommands         int64
	PCStickers         int64
	PCMedia            int64
	PCLastSeenAt       int64  // Unix ms of the last counted DM frame, 0 = never
	MemberSince        string // RFC3339Nano, empty when unknown
	ProfileUpdatedAt   string // RFC3339Nano; approximate activity, not exact last-seen
	TopupCreditBalance int64
	PeriodCreditUsed   *int64
	PlanRemaining      *int64
	TotalRemaining     *int64
	Unlimited          bool
	WindowKey          string // current WIB window the profile must match
	WindowCurrent      bool   // profile snapshot belongs to WindowKey
}

// ToolUserInfo is the allow/deny view for get_user_info. About is the
// user's own WhatsApp status text only; role is chat-local.
type ToolUserInfo struct {
	Allowed bool
	Reason  string
	JID     string
	Name    string
	About   string
	Role    string
}

// Catalog holds the full tool inventory and implements ai.Registry.
// Thread-safe for concurrent PEL loop turns when each turn has its own
// TurnState (state is never shared across turns).
type Catalog struct {
	tools   map[string]ai.Tool
	ordered []ai.Tool // name-sorted init snapshot; keeps prompt order stable without a per-turn sort
	opts    CatalogOptions
	// diag keeps the bounded recent-call sample for the owner diagnostic. It is
	// recorded whether or not Logger is set.
	diag diagRing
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
	c.ordered = make([]ai.Tool, 0, len(c.tools))
	for _, t := range c.tools {
		c.ordered = append(c.ordered, t)
	}
	sort.Slice(c.ordered, func(i, j int) bool {
		return c.ordered[i].Spec().Name < c.ordered[j].Spec().Name
	})
	return c
}

// Get implements ai.Registry.
func (c *Catalog) Get(name string) (ai.Tool, bool) {
	t, ok := c.tools[name]
	return t, ok
}

// List implements ai.Registry (all tools, no filtering). Sorted by name so
// map iteration order never leaks into prompt text or caller assumptions.
func (c *Catalog) List() []ai.Tool {
	out := make([]ai.Tool, len(c.ordered))
	copy(out, c.ordered)
	return out
}

// Diagnostics returns a newest-first copy of the bounded recent tool-call
// sample. Unknown model-supplied names are stored as "unknown"; no arguments,
// results, errors, URLs or JIDs are retained.
func (c *Catalog) Diagnostics() []ToolDiagnostic {
	return c.diag.snapshot()
}

// eligibilityChecker is the optional per-tool gate the F7a action wrapper
// implements. It is rechecked in AvailableTools and ExecuteCall so a role,
// media-kind or URL fact cannot be spoofed by the model.
type eligibilityChecker interface {
	Eligible(ai.ToolContext) bool
}

// planningEligibilityChecker is the optional PLANNING gate: a tool may stay
// offered so the model can plan a chain that first produces its input, while
// ExecuteCall still requires the strict eligibilityChecker. Implementations
// must widen only on declared input contracts, never on the turn's prose.
type planningEligibilityChecker interface {
	PlanningEligible(ai.ToolContext) bool
}

// AvailableTools returns only tools that pass the ToolContext gates:
// SafeBroadly (always), OwnerOnly (owner only), AdminOnly (admin only),
// RequiresMedia (only when HasMedia), name-exclusion for built-ins
// that are not visible in some contexts (e.g. owner-only stats tools), and
// the optional per-tool eligibility hook. A tool with the planning hook may
// additionally stay visible so the model can plan a chain that produces its
// input; ExecuteCall never uses that widening.
func (c *Catalog) AvailableTools(tc ai.ToolContext) []ai.ToolSpec {
	out := make([]ai.ToolSpec, 0, len(c.ordered))
	for _, t := range c.ordered {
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
		// memory_save is offered only on turns with trusted explicit consent.
		if s.Name == "memory_save" && (!tc.MemoryConsent || tc.IsGroup || tc.ChatJID == "" || tc.ChatJID != tc.SenderJID) {
			continue
		}
		// get_time_wib stays registered for compatibility, but when the canonical
		// time tool exists only one time schema is offered.
		if s.Name == "get_time_wib" {
			if _, ok := c.tools["time_current_time"]; ok {
				continue
			}
		}
		if e, ok := t.(planningEligibilityChecker); ok {
			if !e.PlanningEligible(tc) {
				continue
			}
		} else if e, ok := t.(eligibilityChecker); ok && !e.Eligible(tc) {
			continue
		}
		out = append(out, s)
	}
	// c.ordered is already sorted by the same tool name.
	return out
}

// TurnState records per-turn state for dedupe and MaxSuccessPerTurn
// enforcement. A new state must be created for every chat turn.
type TurnState struct {
	seen   map[string]bool // "name:canonicalArgs" → true
	counts map[string]int  // toolName → successful call count
	// fetchCache holds readable page bodies fetched earlier in this same turn,
	// keyed by fetchURLKey. fetchRead is the bounded per-URL read receipt: a
	// page whose body was not retained (large/aggregate cap) is still evidence
	// that the URL was read and must not be force-fetched again.
	fetchCache      map[string]fetchPage
	fetchCacheBytes int
	fetchRead       map[[32]byte]bool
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
func (c *Catalog) ExecuteCall(ctx context.Context, tc ai.ToolContext, state *TurnState, call ai.ToolCall) (result ai.ToolResult, err error) {
	start := time.Now()
	status := ""
	var truncated bool
	defer func() {
		// Recover only to record the failure, then re-panic the same value: a
		// panicking tool must not look like a healthy "ok" call, and the caller
		// (scheduler recovery) keeps its original behavior.
		r := recover()
		s := status
		switch {
		case r != nil:
			s = "error"
		case s == "":
			s = classifyToolResult(result, err)
		}
		// Only a known catalog name is stored/logged: a model-invented name is
		// arbitrary text and must never reach the ring or the log.
		name := "unknown"
		if _, ok := c.tools[call.Name]; ok {
			name = call.Name
		}
		duration := time.Since(start)
		d := ToolDiagnostic{
			Name:       name,
			Status:     s,
			DurationMS: duration.Milliseconds(),
			Truncated:  truncated,
			At:         time.Now(),
		}
		// Fetch metadata exists only on a real web_fetch failure; a success
		// (including a recovered direct fallback) never carries it, and no
		// other tool may inject it. The sink re-bounds both values.
		if s == "error" && name == "web_fetch" {
			d.FetchClass, d.HTTPStatus = SafeFetchMetadata(result.FetchClass, result.HTTPStatus)
		}
		c.diag.record(d)
		if c.opts.Logger != nil {
			attrs := []any{"tool", name, "status", s,
				"duration_ms", duration.Milliseconds(), "truncated", truncated}
			if d.FetchClass != "" {
				attrs = append(attrs, "fetch_class", d.FetchClass)
			}
			if d.HTTPStatus != 0 {
				attrs = append(attrs, "http_status", d.HTTPStatus)
			}
			c.opts.Logger.InfoContext(ctx, "ai_tool_call", attrs...)
		}
		if r != nil {
			panic(r)
		}
	}()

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
	if spec.Name == "memory_save" && (!tc.MemoryConsent || tc.IsGroup || tc.ChatJID != tc.SenderJID) {
		return ai.ToolResult{Content: "memory_save requires explicit private self consent", IsError: true}, ErrToolNotAllowed
	}
	if e, ok := t.(eligibilityChecker); ok && !e.Eligible(tc) {
		return ai.ToolResult{Content: "this action is not eligible for this turn", IsError: true}, ErrToolNotAllowed
	}

	// Validate JSON args (v1 toolCallDedupe: must be valid JSON object).
	if len(call.Arguments) > 0 && !json.Valid(call.Arguments) {
		status = "invalid_args"
		return ai.ToolResult{Content: "invalid JSON arguments", IsError: true}, fmt.Errorf("tools: invalid JSON args")
	}

	// Dedup: canonical key = tool name + normalized args.
	key := canonicalKey(call.Name, call.Arguments)
	if state.seen[key] {
		return ai.ToolResult{Content: "duplicate call skipped", IsError: true}, ErrDuplicateToolCall
	}

	// MaxSuccessPerTurn cap.
	if spec.MaxSuccessPerTurn > 0 && state.counts[call.Name] >= spec.MaxSuccessPerTurn {
		status = "capped"
		msg := fmt.Sprintf("%s capped at %d successes per turn", call.Name, spec.MaxSuccessPerTurn)
		return ai.ToolResult{Content: msg, IsError: true}, nil
	}

	result, err = t.Execute(withTurnState(ctx, state), tc, call.Arguments)
	budget := c.opts.ResultBudget
	if budget <= 0 {
		budget = DefaultResultBudget
	}
	if call.Name == "web_fetch" {
		budget = c.webFetchResultBudget(true)
	}
	if trimmed, cut := truncateResult(result.Content, budget); cut {
		result.Content = trimmed
		truncated = true
	}
	if !result.Terminal && !result.NoWork && !result.IsError && !result.Staged && err == nil && result.Content != "" && !truncated && spec.Name != "time_current_time" && spec.Name != "get_time_wib" && spec.Name != "memory_save" {
		if reg, ok := ai.ArtifactRegistryFrom(ctx); ok {
			if id, ok := reg.Issue(ai.ArtifactText, result.Content, "tool result: "+spec.Name, time.Now()); ok {
				result.Artifacts = append(result.Artifacts, ai.ArtifactRef{ID: id})
			}
		}
	}

	// Record success for dedupe and per-tool count only on non-error result.
	if !result.IsError && err == nil {
		state.seen[key] = true
		state.counts[call.Name]++
	}
	return result, err
}

// classifyToolResult maps an invocation outcome to one bounded diagnostic
// status. It never inspects argument or content text.
func classifyToolResult(res ai.ToolResult, err error) string {
	switch {
	case errors.Is(err, ErrUnknownTool):
		return "unknown"
	case errors.Is(err, ErrToolNotAllowed):
		return "denied"
	case errors.Is(err, ErrDuplicateToolCall):
		return "duplicate"
	case err != nil:
		return "error"
	case res.IsError:
		return "error"
	default:
		return "ok"
	}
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
		// json.Marshal sorts map keys, so no explicit key sort is needed here.
		m := make(map[string]any, len(v))
		for k, raw := range v {
			mv := normalize(raw)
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

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return s
	}
	if utf16Len(s) <= max {
		return s
	}
	// v1 parity: JavaScript character budgets are UTF-16 code units. Cut at a
	// rune boundary without splitting a surrogate pair.
	out := make([]rune, 0, len(s))
	used := 0
	for _, r := range s {
		n := utf16.RuneLen(r)
		if used+n > max {
			break
		}
		out = append(out, r)
		used += n
	}
	return string(out)
}

// truncateResult bounds a tool result to max UTF-16 units and reports whether a
// cut happened. A cut always leaves an explicit marker that fits the budget, so
// a clipped result is never mistaken for a complete one. Callers that emit
// structured JSON should already fit their output at the source.
func truncateResult(s string, max int) (string, bool) {
	if max <= 0 || utf16Len(s) <= max {
		return s, false
	}
	marker := utf16Len(resultTruncMarker)
	if max <= marker {
		// Budget too small to hold the marker; the cut itself is the only signal.
		return truncateRunes(s, max), true
	}
	return truncateRunes(s, max-marker) + resultTruncMarker, true
}

// utf16Len mirrors JavaScript String.length for budget/reserve arithmetic.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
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
