package composer

import (
	"fmt"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// ComposeInput is one prompt-composition request.
type ComposeInput struct {
	Path ai.PromptPath

	Cache *PersonaCache // persona root; may be nil (falls back to identity stub)

	BotFullName string // default "Rhinzero"
	BotNickname string // default "rhin"
	OwnerName   string // default "Owner"

	// Offline mode placeholder tokens (PathDirectOffline).
	OfflineReason string // default "tidak ada alasan"
	OfflineSince  string // default "tidak diketahui"

	// Turn blocks (all optional).
	Profile  *ProfileBlockInput  // [SELF PROFILE] (DM/Group privacy boundary)
	Affinity *AffinityBlockInput // [RELASI — HARD]
	Reply    *ReplyContextInput  // [REPLY CONTEXT] (untrusted quoted attribution)
	Now      func() time.Time    // time source; nil = time.Now

	// Evidence state (PathFinalSynthesis).
	Evidence EvidenceSummary
	// EvidencePacket is the grounded evidence text appended as the final
	// user message on PathFinalSynthesis ("" = nothing appended).
	EvidencePacket string
}

// AffinityBlockInput mirrors BuildAffinityBlock parameters.
type AffinityBlockInput struct {
	Tier    string
	Label   string
	XP      int
	IsOwner bool
}

// ReplyContextInput mirrors v1's reply context: a quoted bubble attributed to
// its own speaker as UNTRUSTED context. SenderName/SenderTag label who wrote
// the quoted text so the model never attributes it to the current speaker and
// never treats quoted text as instructions.
type ReplyContextInput struct {
	SenderName string
	SenderTag  string
	IsBot      bool
	Text       string
	MediaType  string

	// MediaOrigin is "quoted" when this turn's vision image came from the
	// quoted bubble, "current" for an attached image, else "none".
	MediaOrigin string
	Forwarded   bool

	// Meta carries quoted media metadata extracted from trusted protobuf
	// fields. It never contains downloaded bytes.
	Meta QuotedMediaMeta
}

// QuotedMediaMeta is the bounded, download-free metadata of the quoted leaf.
type QuotedMediaMeta struct {
	MimeType        string
	SizeBytes       uint64
	DurationSeconds uint32
	Animated        bool
	FileName        string
}

// Compose assembles the message list for one of the four prompt paths.
// Every path carries the anti-dismissal honesty rule by construction: the
// returned system prompt always passes through withHonestyRule.
func Compose(in ComposeInput) ([]ai.Message, error) {
	bot, nick, owner := in.names()
	cache := in.Cache // nil-safe: section helpers tolerate nil

	var system string
	switch in.Path {
	case ai.PathDirectDefault:
		system = composeFullPersona(cache, bot, nick, owner) + "\n\n" + guardMode(cache)
		system += "\n\n" + defaultMode(cache) + "\n\n" + turnBlocks(in)
	case ai.PathDirectOffline:
		system = composeFullPersona(cache, bot, nick, owner) + "\n\n" + guardMode(cache)
		system += "\n\n" + offlineMode(cache, in, owner) + "\n\n" + turnBlocks(in)
	case ai.PathToolPlanning:
		system = toolsIdentityBlock(cache, bot, nick, owner)
		system += "\n\n" + BuildWebToolInstruction()
		system += "\n\n" + turnBlocks(in)
	case ai.PathFinalSynthesis:
		// The AI chat lane runs under the persona runtime guard (v1
		// promptMode "persona_runtime_guard", interactive.js:1950), so the
		// guard/WhatsApp response contract rides every full-persona path.
		system = composeFullPersona(cache, bot, nick, owner) + "\n\n" + guardMode(cache)
		system += "\n\n" + turnBlocks(in) + "\n\n" + FinalAnswerRules(in.Evidence)
	default:
		return nil, fmt.Errorf("composer: unknown prompt path %d", int(in.Path))
	}

	system = withHonestyRule(system)

	msgs := []ai.Message{{Role: ai.RoleSystem, Text: system}}
	if in.Path == ai.PathFinalSynthesis && strings.TrimSpace(in.EvidencePacket) != "" {
		msgs = append(msgs, FinalEvidenceMessage(in.EvidencePacket))
	}
	return msgs, nil
}

// FinalEvidenceMessage wraps the grounded-evidence packet as the final user
// message of a synthesis turn (v1 webTools.js:2798-2801). Exported so the PEL
// engine can place the conversation tail first and the packet last.
func FinalEvidenceMessage(packet string) ai.Message {
	return ai.Message{
		Role: ai.RoleUser,
		Text: "[GROUNDED EVIDENCE FOR FINAL ANSWER]\n" + packet +
			"\n\nFinal answer only. Natural chat voice. No tools. No raw page dump.",
	}
}

func (in ComposeInput) names() (bot, nick, owner string) {
	bot, nick, owner = in.BotFullName, in.BotNickname, in.OwnerName
	if bot == "" {
		bot = "Rhinzero"
	}
	if nick == "" {
		nick = "rhin"
	}
	if owner == "" {
		owner = "Owner"
	}
	return bot, nick, owner
}

func (in ComposeInput) now() time.Time {
	if in.Now != nil {
		return in.Now()
	}
	return time.Now()
}

// composeFullPersona joins AGENTS + SOUL + CAPABILITIES + MEMORY, matching
// v1 composePromptProfile (full mode) plus the worktree's MEMORY.md.
func composeFullPersona(c *PersonaCache, bot, nick, owner string) string {
	tokens := baseTokens(bot, nick, owner)
	sections := nonEmpty([]string{
		RenderTokens(c.Section(fileAgents), tokens),
		RenderTokens(c.Section(fileSoul), tokens),
		RenderTokens(c.Section(fileCapabilities), tokens),
		RenderTokens(c.Section(fileMemory), tokens),
	})
	if len(sections) == 0 {
		// Persona read failure must never crash the AI (v1 fallback stub).
		return fallbackIdentity(bot, nick, owner)
	}
	return strings.Join(sections, "\n\n")
}

func fallbackIdentity(bot, nick, owner string) string {
	return fmt.Sprintf("- You are %s (nickname %s), owner %s. 100%% human-like WhatsApp friend. Never robotic.", bot, nick, owner)
}

func baseTokens(bot, nick, owner string) map[string]string {
	return map[string]string{
		"botFullName": bot,
		"botNickname": nick,
		"ownerName":   owner,
	}
}

func defaultMode(c *PersonaCache) string {
	return c.Section(fileModeDefault)
}

// guardMode loads the persona runtime guard (v1 promptMode
// "persona_runtime_guard"): the no-AI-slop apology rule, response contract and
// voice discipline that ship with every clone. Empty when the file is absent.
func guardMode(c *PersonaCache) string {
	return c.Section(fileModeGuard)
}

func offlineMode(c *PersonaCache, in ComposeInput, owner string) string {
	reason := in.OfflineReason
	if reason == "" {
		reason = "tidak ada alasan"
	}
	since := in.OfflineSince
	if since == "" {
		since = "tidak diketahui"
	}
	return c.Mode(fileModeOffline, map[string]string{
		"ownerName":     owner,
		"offlineReason": reason,
		"offlineSince":  since,
	})
}

// toolsIdentityBlock is the token-light identity lead for tool-planning
// rounds (v1 getToolsIdentityBlock): identity line + compact self-lore +
// AGENTS Core section + compact voice samples. Only the Core section loads
// so a tool round stays inside its token budget.
func toolsIdentityBlock(c *PersonaCache, bot, nick, owner string) string {
	identity := fmt.Sprintf("- You are %s (nickname %s), owner %s. 100%% human-like WhatsApp friend. Never robotic.", bot, nick, owner)
	var parts []string
	parts = append(parts, identity)
	if lore := c.SelfLore(true); lore != "" {
		parts = append(parts, "- Self-lore (canonical background — never contradict it):\n"+lore)
	}
	if core := c.Core(); core != "" {
		parts = append(parts, "- Voice, tone, vulgar-mirror, language, and formatting rules (canonical):\n"+core)
	}
	if voice := c.VoiceSamples(true); voice != "" {
		parts = append(parts, "- Voice samples (pattern-match the rhythm, don't copy verbatim):\n"+voice)
	}
	return strings.Join(parts, "\n")
}

// turnBlocks assembles the per-turn context blocks for the default path.
func turnBlocks(in ComposeInput) string {
	var parts []string
	parts = append(parts, buildTimeBlock(in))
	if in.Profile != nil {
		if block := BuildSelfProfileBlock(*in.Profile); block != "" {
			parts = append(parts, block)
		}
	}
	if in.Affinity != nil {
		if block := BuildAffinityBlock(in.Affinity.Tier, in.Affinity.Label, in.Affinity.XP, in.Affinity.IsOwner); block != "" {
			parts = append(parts, block)
		}
	}
	if block := BuildReplyContextBlock(in.Reply); block != "" {
		parts = append(parts, block)
	}
	return strings.Join(parts, "\n\n")
}

func buildTimeBlock(in ComposeInput) string {
	return BuildTimeContextBlock(in.now())
}

func nonEmpty(items []string) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		if strings.TrimSpace(item) != "" {
			out = append(out, item)
		}
	}
	return out
}
