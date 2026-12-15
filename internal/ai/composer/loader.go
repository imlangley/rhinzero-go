// Package composer assembles Rhin's system prompts from the persona markdown
// files, mirroring v1 services/ai/promptComposer.js + promptBuilder.js blocks
// and the M3.5 honesty invariant across all four prompt paths.
package composer

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// MaxSectionChars matches v1 MAX_SECTION_CHARS: any persona section larger
	// is hard-capped so a runaway file can never bust the prompt budget.
	MaxSectionChars = 40_000
	// CoreHeading marks the canonical social-voice contract, now authored in
	// persona/SOUL.md (it moved out of AGENTS.md so every path reads one source).
	CoreHeading = "## Core — 100% human legit"
	// coreCapChars matches v1 extractCoreSection's 1850-char slice cap.
	coreCapChars = 1850
	// Compact caps for the token-light tools identity block (v1 compact mode).
	// Compact voice samples keep four exchanges (a playful/factual pair and a
	// same-words/different-context pair) inside the hard byte cap.
	loreCompactChars  = 400
	voiceCompactChars = 1300
	loreFullChars     = 1400
	voiceFullChars    = 1300

	// identityCapsuleHeading marks the curated canon anchors in IDENTITY.md.
	// Planning rounds render only this section; full composition reads the raw
	// file once (capsule + expanded background), so the capsule is never a
	// second copy on the full path.
	identityCapsuleHeading = "## Runtime Capsule"
	// operatingCoreHeading marks the runtime constraints in AGENTS.md. Only
	// planning extracts it; full composition already carries the raw AGENTS.
	operatingCoreHeading = "## Runtime Constraints"
	// Safety byte caps (not token estimates) for the progressively loaded
	// sections. Authored content is expected well under these (~1600 identity,
	// ~1100 ops); the caps only stop a runaway section.
	identityCapsuleBytes = 2600
	operatingCoreBytes   = 2000
)

// Section file names, relative to the persona root (os.Root confined).
const (
	fileAgents       = "AGENTS.md"
	fileIdentity     = "IDENTITY.md"
	fileSoul         = "SOUL.md"
	fileCapabilities = "CAPABILITIES.md"
	fileMemory       = "MEMORY.md"
	fileModeDefault  = "modes/default.md"
	fileModeOffline  = "modes/offline.md"
	fileModeGuard    = "modes/persona_runtime_guard.md"
)

var (
	placeholderRe = regexp.MustCompile(`\{\{([a-zA-Z0-9_]+)\}\}`)
	selfLoreHead  = regexp.MustCompile(`(?i)background\s*\(self-lore[^)]*\)\s*:`)
	selfLoreStop  = regexp.MustCompile(`\n[a-z#>-][^\n]*:\s*(?:\n|$)`)
	voiceHead     = regexp.MustCompile(`(?i)contoh suara[^\n]*\n`)
	markdownHead  = regexp.MustCompile(`^#{1,4}\s`)
)

// personaFile is one cached persona section with its parsed derivatives.
type personaFile struct {
	content   string
	modTime   time.Time
	size      int64
	core      string // SOUL.md only
	voice     string // compact samples for tool planning
	capsule   string // IDENTITY.md only: bounded Runtime Capsule
	operating string // AGENTS.md only: bounded Runtime Constraints
}

// PersonaCache loads persona markdown sections from a directory-confined
// os.Root with (ModTime, Size) invalidation, so hot turns do zero re-reads
// and re-splits. Concurrency-safe. Missing files warn (never panic) and
// yield an empty string, matching v1 readAllowedFileOrEmpty.
type PersonaCache struct {
	root *os.Root

	mu      sync.RWMutex
	entries map[string]*personaFile
	warns   []string
}

// NewPersonaCache opens dir as the persona root. The cache lives for the
// whole process; the root is never closed (one fd, closed at exit).
func NewPersonaCache(dir string) (*PersonaCache, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("composer: open persona root %q: %w", dir, err)
	}
	return &PersonaCache{root: root, entries: make(map[string]*personaFile)}, nil
}

// warnf records a warning for the tests (never fatal).
func (c *PersonaCache) warnf(format string, args ...any) {
	c.mu.Lock()
	c.warns = append(c.warns, fmt.Sprintf(format, args...))
	c.mu.Unlock()
}

// load returns the cached (or freshly read) file, or nil when missing or
// unreadable (warned, never fatal). Safe on a nil cache. name must be a
// relative path inside the persona root; os.Root rejects any escape.
func (c *PersonaCache) load(name string) *personaFile {
	if c == nil {
		return nil
	}
	info, err := c.root.Stat(name)
	if err != nil {
		c.mu.RLock()
		_, cached := c.entries[name]
		c.mu.RUnlock()
		if !cached {
			c.warnf("persona section missing: %s", name)
		}
		return nil
	}

	c.mu.RLock()
	hit := c.entries[name]
	c.mu.RUnlock()
	if hit != nil && hit.modTime.Equal(info.ModTime()) && hit.size == info.Size() {
		return hit
	}
	return c.readFresh(name, info)
}

// readFresh parses one persona file inside the root and caches it.
func (c *PersonaCache) readFresh(name string, info os.FileInfo) *personaFile {
	f, err := c.root.Open(name)
	if err != nil {
		c.warnf("persona section unreadable: %s: %v", name, err)
		return nil
	}
	defer f.Close()

	stat, err := f.Stat()
	if err != nil {
		c.warnf("persona section stat failed: %s: %v", name, err)
		return nil
	}
	var buf strings.Builder
	if _, err := io.Copy(&buf, f); err != nil {
		c.warnf("persona section read failed: %s: %v", name, err)
		return nil
	}

	pf := parsePersona(name, buf.String())
	if pf == nil {
		return nil
	}
	pf.modTime, pf.size = stat.ModTime(), stat.Size()

	c.mu.Lock()
	c.entries[name] = pf
	c.mu.Unlock()
	return pf
}

// Section returns the raw (truncated) persona section, or "" with a warning
// when missing.
func (c *PersonaCache) Section(name string) string {
	if pf := c.load(name); pf != nil && pf.content != "" {
		return pf.content
	}
	return ""
}

// Core returns the cached compact "## Core" section of SOUL.md ("" when the
// heading is absent). SOUL.md is the single canonical source for the social
// voice contract on every path. Extracted once per file version, not per turn.
func (c *PersonaCache) Core() string {
	if pf := c.load(fileSoul); pf != nil {
		return pf.core
	}
	return ""
}

// IdentityCapsule returns the cached, bounded "## Runtime Capsule" section of
// IDENTITY.md ("" when the heading is absent). Callers render it with
// RenderTokens; planning is the only path that loads it separately because the
// full path already carries the raw IDENTITY.md once.
func (c *PersonaCache) IdentityCapsule() string {
	if pf := c.load(fileIdentity); pf != nil {
		return pf.capsule
	}
	return ""
}

// OperatingCore returns the cached, bounded "## Runtime Constraints" section of
// AGENTS.md ("" when absent). Planning loads it separately; full composition
// already carries the raw AGENTS.md.
func (c *PersonaCache) OperatingCore() string {
	if pf := c.load(fileAgents); pf != nil {
		return pf.operating
	}
	return ""
}

// SelfLore returns the canonical identity background in compact or full form.
// IDENTITY.md is authoritative when present: compact yields its Runtime Capsule
// and full yields the whole identity. Older deployments without IDENTITY.md keep
// the historical SOUL.md self-lore extraction. A present IDENTITY.md without a
// capsule never falls back to SOUL lore; it warns and keeps a bounded full
// identity so the planner still has truthful canon.
func (c *PersonaCache) SelfLore(compact bool) string {
	if pf := c.load(fileIdentity); pf != nil {
		if pf.capsule != "" {
			if compact {
				return pf.capsule
			}
			return pf.content
		}
		if pf.content != "" {
			c.warnf("persona IDENTITY.md missing %q; using bounded full identity", identityCapsuleHeading)
			return truncateRunes(pf.content, identityCapsuleBytes)
		}
		c.warnf("persona IDENTITY.md is empty; no identity background")
		return ""
	}
	if pf := c.load(fileSoul); pf != nil {
		return extractSelfLoreSection(pf.content, compact)
	}
	return ""
}

// VoiceSamples returns the SOUL.md voice-sample exchanges in compact or full
// form.
func (c *PersonaCache) VoiceSamples(compact bool) string {
	if pf := c.load(fileSoul); pf != nil {
		if compact {
			return pf.voice
		}
		return extractVoiceSamplesSection(pf.content, false)
	}
	return ""
}

// Mode renders a modes/*.md file with {{token}} placeholder substitution.
func (c *PersonaCache) Mode(name string, tokens map[string]string) string {
	return RenderTokens(c.Section(name), tokens)
}

// RenderTokens substitutes {{key}} placeholders; unknown keys become "".
func RenderTokens(template string, tokens map[string]string) string {
	return placeholderRe.ReplaceAllStringFunc(template, func(m string) string {
		key := m[2 : len(m)-2]
		if v, ok := tokens[key]; ok {
			return v
		}
		return ""
	})
}

// ExtractCoreSection extracts the compact voice contract under
// "## Core — 100% human legit" from SOUL.md: collapsed to single newlines and
// capped at 1850 bytes, exactly like v1 extractCoreSection.
func ExtractCoreSection(soul string) string {
	return extractMarkdownSection(soul, CoreHeading, coreCapChars)
}

// extractMarkdownSection returns the body under heading, stopping at the next
// "## " heading, collapsed to single newlines and capped at maxBytes on a rune
// boundary. It is the shared mechanic behind the Core, identity capsule and
// operating core so each keeps the same bounded extraction.
func extractMarkdownSection(doc, heading string, maxBytes int) string {
	start := strings.Index(doc, heading)
	if start == -1 {
		return ""
	}
	after := doc[start+len(heading):]
	if idx := strings.Index(after, "\n## "); idx != -1 {
		after = after[:idx]
	}
	after = collapseBlankLines(after)
	after = truncateRunes(after, maxBytes)
	return strings.TrimSpace(after)
}

// extractSelfLoreSection ports v1 extractSelfLoreSection: the bullet list
// under "background (self-lore…):" until the next "key:" line or heading.
func extractSelfLoreSection(soul string, compact bool) string {
	loc := selfLoreHead.FindStringIndex(soul)
	if loc == nil {
		return ""
	}
	after := soul[loc[1]:]
	if stop := selfLoreStop.FindStringIndex(after); stop != nil {
		after = after[:stop[0]]
	}
	lines := nonEmptyTrimmedLines(after)
	if compact {
		lines = lines[:min(2, len(lines))]
	}
	out := truncateRunes(strings.Join(lines, "\n"), capFor(compact, loreCompactChars, loreFullChars))
	return strings.TrimSpace(out)
}

// extractVoiceSamplesSection ports v1 extractVoiceSamplesSection: the example
// exchanges under "contoh suara …", bounded at the next markdown heading (the
// category labels inside the section are not section boundaries). Compact mode
// keeps the first four exchanges — SOUL.md front-loads a playful/factual pair
// and a same-words/different-context pair — then applies the hard byte cap.
func extractVoiceSamplesSection(soul string, compact bool) string {
	loc := voiceHead.FindStringIndex(soul)
	if loc == nil {
		return ""
	}
	var kept []string
	exchanges := 0
	for _, line := range strings.Split(soul[loc[1]:], "\n") {
		trimmed := strings.TrimSpace(line)
		if markdownHead.MatchString(trimmed) {
			break
		}
		if compact && strings.HasPrefix(trimmed, "user:") {
			if exchanges == 4 {
				break
			}
			exchanges++
		}
		kept = append(kept, line)
	}
	body := collapseBlankLines(strings.Join(kept, "\n"))
	return strings.TrimSpace(truncateRunes(body, capFor(compact, voiceCompactChars, voiceFullChars)))
}

func capFor(compact bool, compactCap, fullCap int) int {
	if compact {
		return compactCap
	}
	return fullCap
}

// collapseBlankLines trims each line and joins non-empty ones with "\n".
func collapseBlankLines(s string) string {
	return strings.Join(nonEmptyTrimmedLines(s), "\n")
}

func nonEmptyTrimmedLines(s string) []string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// truncateRunes truncates at a rune boundary (never mid-rune).
func truncateRunes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !isRuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// parsePersona builds a personaFile from raw bytes: strips a BOM, trims,
// applies the hard char cap, and pre-extracts the bounded sections each path
// needs (SOUL Core, IDENTITY capsule, AGENTS operating core) once per file
// version so hot turns never re-split.
func parsePersona(name, raw string) *personaFile {
	content := strings.TrimPrefix(raw, "\uFEFF")
	content = strings.TrimSpace(content)
	if content == "" {
		// An empty file is a warning, not a cache entry (re-stat next turn).
		return &personaFile{}
	}
	if len(content) > MaxSectionChars {
		content = strings.TrimSpace(truncateRunes(content, MaxSectionChars))
	}
	pf := &personaFile{content: content}
	switch name {
	case fileSoul:
		pf.core = ExtractCoreSection(content)
		pf.voice = extractVoiceSamplesSection(content, true)
	case fileIdentity:
		pf.capsule = extractMarkdownSection(content, identityCapsuleHeading, identityCapsuleBytes)
	case fileAgents:
		pf.operating = extractMarkdownSection(content, operatingCoreHeading, operatingCoreBytes)
	}
	return pf
}
