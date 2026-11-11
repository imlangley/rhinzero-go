// Private auto-AI guard — v1 helpers/interactive/privateAutoAiGuard.js parity.
// Skips the auto-AI lane for messages that look like OTP/verification codes or
// machine-generated traffic (transactional/support/shipping), so the bot never
// feeds one-time codes into an AI prompt and never chats at automated senders.
// This file is the matcher only: the group/command bypass lives in
// ResolveAutoAI (runtime.go). The v1 owner bypass is NOT applied here — wiring
// it (a.ownerMatcher.IsOwner || cc.IsOwner) is a runtime.go change owned by the
// parent/integration step.
package app

import (
	"regexp"
	"strings"
	"sync"

	"github.com/imlangley/rhinzero-go/internal/config"
)

// v1 FALLBACK_GUARD_CONFIG: only the code-context check is active when the
// operator config is absent.
var fallbackAIGuard = config.AIGuardConfig{
	CodeContextKeyword: []string{
		"kode", "code", "otp", "pin", "token", "verifikasi", "verification",
		"login", "masuk", "auth", "authentication", "keamanan", "security",
		"jangan bagikan", "do not share",
	},
}

// Machine-signal regexes (v1 privateAutoAiGuard.js lines 21-28): a category
// whose reason is a known machine category ALWAYS demands machine-generated
// wording (v1 needsSignal = requires_machine_signal === true ||
// reason in MACHINE_SIGNAL_BY_REASON); requires_machine_signal additionally
// arms unknown reasons.
var (
	aiGuardSupportSignal = regexp.MustCompile(`(?i)\b(?:nomor\s+(?:tiket|case)|no\.?\s*(?:tiket|case)|tiket\s+(?:anda|kamu|nomor)|case\s+(?:id|number)|terima\s+kasih\s+telah\s+menghubungi|kami\s+(?:sedang|telah)|sedang\s+kami\s+proses|laporan\s+(?:anda|kamu)\s+(?:sedang|telah))\b`)
	aiGuardStatusSignal  = regexp.MustCompile(`(?i)\b(?:anda|kamu|nomor\s+(?:tiket|pesanan|transaksi|referensi)|no\.?\s*(?:tiket|pesanan|transaksi|referensi)|id\s+(?:tiket|transaksi)|#\d+|rp\s?[\d.,]+|sebesar|telah|kami|dengan\s+ini\s+kami|status\s+(?:pesanan|transaksi|pengiriman))\b`)
)

var aiGuardSignalByReason = map[string]*regexp.Regexp{
	"customer_support": aiGuardSupportSignal,
	"transactional":    aiGuardStatusSignal,
	"order_shipping":   aiGuardStatusSignal,
}

// v1 caps (privateAutoAiGuard.js constants).
const (
	aiGuardMaxKeywords     = 40
	aiGuardMaxGroups       = 8
	aiGuardMaxCategories   = 12
	aiGuardMaxKeywordRunes = 80
)

// aiGuardHasNumericCode mirrors v1's
// /(?:^|\D)(?:\d[\s-]?){4,8}(?=\D|$)/ exactly (RE2 has no lookaround):
//   - a run starts at a digit preceded by text-start or a non-digit;
//   - a "unit" is a digit plus an optional single space/dash separator;
//   - 4..8 units must be followed by a non-digit or end-of-text.
//
// A 9+ CONTIGUOUS digit run (a phone number) therefore never matches, while a
// spaced run can still match when a separator gives a valid 4..8 boundary.
func aiGuardHasNumericCode(text string) bool {
	digit := func(b byte) bool { return b >= '0' && b <= '9' }
	sep := func(b byte) bool { return b == ' ' || b == '-' }
	for start := 0; start < len(text); start++ {
		if !digit(text[start]) || (start > 0 && digit(text[start-1])) {
			continue // only the first digit of a run (v1 (?:^|\D))
		}
		pos, units := start, 0
		for pos < len(text) && digit(text[pos]) && units < 8 {
			units++
			pos++
			if units >= 4 && (pos >= len(text) || !digit(text[pos])) {
				return true // valid 4..8 boundary (v1 lookahead)
			}
			// Optional single separator continues the run.
			if pos+1 < len(text) && sep(text[pos]) && digit(text[pos+1]) {
				pos++
			}
		}
	}
	return false
}

// aiGuardHasAlphaCode mirrors v1's ALPHANUMERIC_CODE_PATTERN (lookahead-based):
// a 5–12 char token of [A-Z0-9-] containing at least one digit and one letter,
// dash-separated groups allowed. RE2 has no lookahead, so tokenize and test.
func aiGuardHasAlphaCode(text string) bool {
	for _, tok := range strings.FieldsFunc(text, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-')
	}) {
		if len(tok) < 5 || len(tok) > 12 {
			continue
		}
		var hasDigit, hasLetter bool
		for _, r := range tok {
			switch {
			case r >= '0' && r <= '9':
				hasDigit = true
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
				hasLetter = true
			}
		}
		if hasDigit && hasLetter {
			return true
		}
	}
	return false
}

// normalizeAIGuardText: fullwidth→ASCII digits + whitespace collapse (v1
// normalizeDigits/normalizeText).
func normalizeAIGuardText(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if r >= 0xFF10 && r <= 0xFF19 {
			r -= 0xFEE0
		}
		b.WriteRune(r)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// aiGuardKeywordCache mirrors v1's keywordCache (one compiled regex per
// keyword; repeated matching is map-hit + MatchString). Dispatch is concurrent
// (pump FIFO fan-out), so the map is mutex-guarded — an unsynchronized global
// map here is a data race. Keys are capped, so the map cannot grow unbounded
// beyond the distinct configured keywords.
var (
	aiGuardKeywordMu    sync.RWMutex
	aiGuardKeywordCache = map[string]*regexp.Regexp{}
)

func aiGuardKeywordRegex(keyword string) *regexp.Regexp {
	clean := normalizeAIGuardText(keyword)
	if runes := []rune(clean); len(runes) > aiGuardMaxKeywordRunes {
		clean = string(runes[:aiGuardMaxKeywordRunes])
	}
	if clean == "" {
		return nil
	}
	aiGuardKeywordMu.RLock()
	re, ok := aiGuardKeywordCache[clean]
	aiGuardKeywordMu.RUnlock()
	if ok {
		return re
	}
	// v1 compiles with the /i flag and re-escapes spaces into \s+ so
	// multi-word keywords match across any whitespace run.
	pattern := `(?i)(?:^|\b)` + strings.ReplaceAll(regexp.QuoteMeta(clean), `\ `, `\s+`) + `(?:\b|$)`
	re = regexp.MustCompile(pattern)
	aiGuardKeywordMu.Lock()
	aiGuardKeywordCache[clean] = re
	aiGuardKeywordMu.Unlock()
	return re
}

func aiGuardHasAnyKeyword(text string, keywords []string) bool {
	if len(keywords) > aiGuardMaxKeywords {
		keywords = keywords[:aiGuardMaxKeywords]
	}
	for _, kw := range keywords {
		if re := aiGuardKeywordRegex(kw); re != nil && re.MatchString(text) {
			return true
		}
	}
	return false
}

// aiGuardCategoryMatches mirrors v1 matchesCategory: every keyword group must
// hit, and the machine signal is demanded when requires_machine_signal is set
// OR the reason is one of v1's known machine categories (v1 needsSignal).
func aiGuardCategoryMatches(c config.AIGuardCategoryConfig, text string) bool {
	if len(c.KeywordGroups) == 0 || len(c.KeywordGroups) > aiGuardMaxGroups {
		return false
	}
	for _, group := range c.KeywordGroups {
		if !aiGuardHasAnyKeyword(text, group) {
			return false
		}
	}
	signal, knownMachineReason := aiGuardSignalByReason[c.Reason]
	if c.RequiresMachineSignal || knownMachineReason {
		if signal != nil && !signal.MatchString(text) {
			return false
		}
	}
	return true
}

// aiGuardMatchedReason is v1 getMatchedCategory ("" = no match).
func aiGuardMatchedReason(g *config.AIGuardConfig, text string) string {
	if !g.GuardEnabled() {
		return ""
	}
	if aiGuardHasAnyKeyword(text, g.CodeContextKeyword) &&
		(aiGuardHasNumericCode(text) || aiGuardHasAlphaCode(text)) {
		return "verification_code"
	}
	cats := g.Categories
	if len(cats) > aiGuardMaxCategories {
		cats = cats[:aiGuardMaxCategories]
	}
	for _, cat := range cats {
		if aiGuardCategoryMatches(cat, text) {
			return cat.Reason
		}
	}
	return ""
}

// autoAIGuardReason resolves the effective guard (operator config or v1
// fallback) and returns the skip reason for a plain private DM ("" = run the
// AI). Mirrors v1 getGuardConfig's fallback-on-missing.
func (a *App) autoAIGuardReason(text string) string {
	g := &fallbackAIGuard
	if a.ConfigMgr != nil {
		if cfg := a.ConfigMgr.Snapshot().Cfg.PrivateAutoAIGuard; cfg != nil {
			g = cfg
		}
	}
	return aiGuardMatchedReason(g, normalizeAIGuardText(text))
}
