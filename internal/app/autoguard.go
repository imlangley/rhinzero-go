// Private auto-AI guard — v1 helpers/interactive/privateAutoAiGuard.js parity.
// Skips the auto-AI lane for messages that look like OTP/verification codes or
// machine-generated traffic (transactional/support/shipping), so the bot never
// feeds one-time codes into an AI prompt and never chats at automated senders.
// Owner/group/command frames always pass (v1 shouldSkipPrivateAutoAi).
package app

import (
	"regexp"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/config"
)

// v1 FALLBACK_GUARD_CONFIG: only the code-context check is active when the
// operator config is absent.
var fallbackAIGuard = config.AIGuardConfig{
	Enabled: true,
	CodeContextKeyword: []string{
		"kode", "code", "otp", "pin", "token", "verifikasi", "verification",
		"login", "masuk", "auth", "authentication", "keamanan", "security",
		"jangan bagikan", "do not share",
	},
}

// Machine-signal regexes (v1 privateAutoAiGuard.js lines 21-28): a category
// with requires_machine_signal only matches machine-generated wording.
var (
	aiGuardSupportSignal = regexp.MustCompile(`(?i)\b(?:nomor\s+(?:tiket|case)|no\.?\s*(?:tiket|case)|tiket\s+(?:anda|kamu|nomor)|case\s+(?:id|number)|terima\s+kasih\s+telah\s+menghubungi|kami\s+(?:sedang|telah)|sedang\s+kami\s+proses|laporan\s+(?:anda|kamu)\s+(?:sedang|telah))\b`)
	aiGuardStatusSignal  = regexp.MustCompile(`(?i)\b(?:anda|kamu|nomor\s+(?:tiket|pesanan|transaksi|referensi)|no\.?\s*(?:tiket|pesanan|transaksi|referensi)|id\s+(?:tiket|transaksi)|#\d+|rp\s?[\d.,]+|sebesar|telah|kami|dengan\s+ini\s+kami|status\s+(?:pesanan|transaksi|pengiriman))\b`)
)

var aiGuardSignalByReason = map[string]*regexp.Regexp{
	"customer_support": aiGuardSupportSignal,
	"transactional":    aiGuardStatusSignal,
	"order_shipping":   aiGuardStatusSignal,
}

// v1 patterns translated to RE2 (no lookahead): a 4–8 digit code where a
// trailing digit would have extended the match (greedy {4,8} + the \D|$ tail
// in v1's lookahead) is equivalent to matching any 4–8 digit run — Go's leftmost
// match plus a manual boundary check below.
var aiGuardNumericCode = regexp.MustCompile(`(?:\d[\s-]?){4,8}`)

// aiGuardHasNumericCode: any 4+ digit run (v1's {4,8}+lookahead degenerates to
// this for *detection* — a run longer than 8 still contains a code-shaped run
// for our skip decision).
func aiGuardHasNumericCode(text string) bool {
	return aiGuardNumericCode.MatchString(text)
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
// keyword; repeated matching is map-hit + MatchString). Caps mirror v1:
// keyword ≤80 runes, ≤40 per group, ≤8 groups per category.
var aiGuardKeywordCache = map[string]*regexp.Regexp{}

func aiGuardKeywordRegex(keyword string) *regexp.Regexp {
	clean := normalizeAIGuardText(keyword)
	runes := []rune(clean)
	if len(runes) > 80 {
		clean = string(runes[:80])
	}
	if clean == "" {
		return nil
	}
	if re, ok := aiGuardKeywordCache[clean]; ok {
		return re
	}
	// v1 re-escapes spaces into \s+ so multi-word keywords match across any
	// whitespace run.
	pattern := `(?:^|\b)` + strings.ReplaceAll(regexp.QuoteMeta(clean), `\ `, `\s+`) + `(?:\b|$)`
	re := regexp.MustCompile(pattern)
	aiGuardKeywordCache[clean] = re
	return re
}

func aiGuardHasAnyKeyword(text string, keywords []string) bool {
	if len(keywords) > 40 {
		keywords = keywords[:40]
	}
	for _, kw := range keywords {
		if re := aiGuardKeywordRegex(kw); re != nil && re.MatchString(text) {
			return true
		}
	}
	return false
}

// matches mirrors v1 matchesCategory: every keyword group must hit; a
// machine-signal category additionally demands machine wording.
func aiGuardCategoryMatches(c config.AIGuardCategoryConfig, text string) bool {
	if len(c.KeywordGroups) == 0 || len(c.KeywordGroups) > 8 {
		return false
	}
	for _, group := range c.KeywordGroups {
		if !aiGuardHasAnyKeyword(text, group) {
			return false
		}
	}
	if c.RequiresMachineSignal {
		if re, ok := aiGuardSignalByReason[c.Reason]; ok && re != nil && !re.MatchString(text) {
			return false
		}
	}
	return true
}

// aiGuardMatchedReason is v1 getMatchedCategory ("" = no match).
func aiGuardMatchedReason(g *config.AIGuardConfig, text string) string {
	if g == nil || !g.Enabled {
		return ""
	}
	if aiGuardHasAnyKeyword(text, g.CodeContextKeyword) &&
		(aiGuardHasNumericCode(text) || aiGuardHasAlphaCode(text)) {
		return "verification_code"
	}
	for _, cat := range g.Categories {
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
