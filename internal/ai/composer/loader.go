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
	// CoreHeading marks the social-voice contract in persona/SOUL.md. Planning
	// rounds, which write most replies, see only this section and the samples.
	CoreHeading  = "## Core"
	coreCapChars = 3200
	loreCapChars = 400
	// voiceCapChars bounds the sample exchanges.
	voiceCapChars = 2000

	// operatingCoreHeading marks the runtime constraints in AGENTS.md. Only
	// planning extracts it; full composition already carries the raw AGENTS.
	operatingCoreHeading = "## Runtime Constraints"
	operatingCoreBytes   = 2000
)

// Section file names, relative to the persona root (os.Root confined).
const (
	fileAgents       = "AGENTS.md"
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

// OperatingCore returns the cached, bounded "## Runtime Constraints" section of
// AGENTS.md ("" when absent). Planning loads it separately; full composition
// already carries the raw AGENTS.md.
func (c *PersonaCache) OperatingCore() string {
	if pf := c.load(fileAgents); pf != nil {
		return pf.operating
	}
	return ""
}

// SelfLore returns the short character background from SOUL.md.
func (c *PersonaCache) SelfLore() string {
	if pf := c.load(fileSoul); pf != nil {
		return extractSelfLoreSection(pf.content)
	}
	return ""
}

// VoiceSamples returns the cached SOUL.md sample exchanges.
func (c *PersonaCache) VoiceSamples() string {
	if pf := c.load(fileSoul); pf != nil {
		return pf.voice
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
// "## Core" from SOUL.md: collapsed to single newlines and capped.
func ExtractCoreSection(soul string) string {
	return extractMarkdownSection(soul, CoreHeading, coreCapChars)
}

// extractMarkdownSection returns the body under heading, stopping at the next
// "## " heading, collapsed to single newlines and capped at maxBytes on a rune
// boundary. It is the shared mechanic behind the Core and operating
// core so each keeps the same bounded extraction.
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
	after = cutBytes(after, maxBytes)
	return strings.TrimSpace(after)
}

// extractSelfLoreSection returns the first two bullets under
// "background (self-lore):".
func extractSelfLoreSection(soul string) string {
	loc := selfLoreHead.FindStringIndex(soul)
	if loc == nil {
		return ""
	}
	lines := nonEmptyTrimmedLines(soul[loc[1]:])
	return strings.TrimSpace(cutBytes(strings.Join(lines[:min(2, len(lines))], "\n"), loreCapChars))
}

// extractVoiceSamplesSection returns the example exchanges under
// "contoh suara …" up to the next markdown heading. Blank lines stay: inside a
// reply they show where one chat bubble ends and the next begins.
func extractVoiceSamplesSection(soul string) string {
	loc := voiceHead.FindStringIndex(soul)
	if loc == nil {
		return ""
	}
	var kept []string
	for _, line := range strings.Split(soul[loc[1]:], "\n") {
		if markdownHead.MatchString(strings.TrimSpace(line)) {
			break
		}
		kept = append(kept, line)
	}
	return strings.TrimSpace(cutBytes(strings.TrimSpace(strings.Join(kept, "\n")), voiceCapChars))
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

// cutBytes caps s at max bytes without splitting a character.
func cutBytes(s string, max int) string {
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
// needs (SOUL Core and samples, AGENTS operating core) once per file
// version so hot turns never re-split.
func parsePersona(name, raw string) *personaFile {
	content := strings.TrimPrefix(raw, "\uFEFF")
	content = strings.TrimSpace(content)
	if content == "" {
		// An empty file is a warning, not a cache entry (re-stat next turn).
		return &personaFile{}
	}
	if len(content) > MaxSectionChars {
		content = strings.TrimSpace(cutBytes(content, MaxSectionChars))
	}
	pf := &personaFile{content: content}
	switch name {
	case fileSoul:
		pf.core = ExtractCoreSection(content)
		pf.voice = extractVoiceSamplesSection(content)
	case fileAgents:
		pf.operating = extractMarkdownSection(content, operatingCoreHeading, operatingCoreBytes)
	}
	return pf
}
