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
	// CoreHeading matches v1 CORE_HEADING in persona/AGENTS.md.
	CoreHeading = "## Core — 100% human legit"
	// coreCapChars matches v1 extractCoreSection's 1850-char slice cap.
	coreCapChars = 1850
	// Compact caps for the token-light tools identity block (v1 compact mode).
	loreCompactChars  = 400
	voiceCompactChars = 500
	loreFullChars     = 1400
	voiceFullChars    = 1300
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
	selfLoreStop  = regexp.MustCompile(`\n[a-z#>-][^\n]*:\s*(?:\n|$)`)
	voiceHead     = regexp.MustCompile(`(?i)contoh suara[^\n]*\n`)
	voiceLabel    = regexp.MustCompile(`^[a-z][\w &/-]*:\s*$`)
	markdownHead  = regexp.MustCompile(`^#{1,4}\s`)
)

// personaFile is one cached persona section with its parsed derivatives.
type personaFile struct {
	content      string
	modTime      time.Time
	size         int64
	core         string // AGENTS.md only
	selfLore     string // SOUL.md only
	voiceSamples string // SOUL.md only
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

// NewPersonaCache opens dir as the persona root. Callers own the lifetime
// and must Close it.
func NewPersonaCache(dir string) (*PersonaCache, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("composer: open persona root %q: %w", dir, err)
	}
	return &PersonaCache{root: root, entries: make(map[string]*personaFile)}, nil
}

// Close releases the persona root.
func (c *PersonaCache) Close() error { return c.root.Close() }

// Warnings returns every warning recorded so far (missing sections, caps).
func (c *PersonaCache) Warnings() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, len(c.warns))
	copy(out, c.warns)
	return out
}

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

// Core returns the cached compact "## Core" section of AGENTS.md ("" when
// the heading is absent). Extracted once per file version, not per turn.
func (c *PersonaCache) Core() string {
	if pf := c.load(fileAgents); pf != nil {
		return pf.core
	}
	return ""
}

// SelfLore returns the SOUL.md self-lore bullets in compact or full form.
func (c *PersonaCache) SelfLore(compact bool) string {
	if pf := c.load(fileSoul); pf != nil {
		return extractSelfLoreSection(pf.content, compact)
	}
	return ""
}

// VoiceSamples returns the SOUL.md voice-sample exchanges in compact or full
// form.
func (c *PersonaCache) VoiceSamples(compact bool) string {
	if pf := c.load(fileSoul); pf != nil {
		return extractVoiceSamplesSection(pf.content, compact)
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
// "## Core — 100% human legit": collapsed to single newlines and capped at
// 1850 chars, exactly like v1 extractCoreSection.
func ExtractCoreSection(agents string) string {
	start := strings.Index(agents, CoreHeading)
	if start == -1 {
		return ""
	}
	after := agents[start+len(CoreHeading):]
	if idx := strings.Index(after, "\n## "); idx != -1 {
		after = after[:idx]
	}
	after = collapseBlankLines(after)
	after = truncateRunes(after, coreCapChars)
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

// extractVoiceSamplesSection ports v1 extractVoiceSamplesSection: the
// example exchanges under "contoh suara …", compact mode keeps only the
// first block plus the "emotional map" block.
func extractVoiceSamplesSection(soul string, compact bool) string {
	loc := voiceHead.FindStringIndex(soul)
	if loc == nil {
		return ""
	}
	after := soul[loc[1]:]
	var kept []string
	for _, line := range strings.Split(after, "\n") {
		trimmed := strings.TrimSpace(line)
		if voiceLabel.MatchString(trimmed) {
			break
		}
		if markdownHead.MatchString(trimmed) {
			break
		}
		kept = append(kept, line)
	}
	body := truncateRunes(collapseBlankLines(strings.Join(kept, "\n")), capFor(compact, voiceCompactChars, voiceFullChars))
	if !compact {
		return strings.TrimSpace(body)
	}
	// Compact: keep the first block + the "emotional map" block. Splits at
	// speaker-label lines ("casual/playful:") and "emotional map …" lines.
	var blocks []string
	var current []string
	flush := func() {
		if text := strings.TrimSpace(strings.Join(current, "\n")); text != "" {
			blocks = append(blocks, text)
		}
		current = nil
	}
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && (voiceLabel.MatchString(trimmed) || strings.HasPrefix(trimmed, "emotional map")) && len(current) > 0 {
			flush()
		}
		current = append(current, line)
	}
	flush()

	first := ""
	if len(blocks) > 0 {
		first = blocks[0]
	}
	emo := ""
	for _, b := range blocks {
		if strings.HasPrefix(b, "emotional map") {
			emo = b
			break
		}
	}
	parts := make([]string, 0, 2)
	if first != "" {
		parts = append(parts, first)
	}
	if emo != "" {
		parts = append(parts, emo)
	}
	return strings.Join(parts, "\n")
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
// applies the hard char cap, and pre-extracts the AGENTS Core section
// (memoized per file version so hot turns never re-split).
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
	if name == fileAgents {
		pf.core = ExtractCoreSection(content)
	}
	return pf
}
