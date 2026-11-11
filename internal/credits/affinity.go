// affinity.go — v1 resolveAffinityTier / affinityCreditBonus parity (AGENTS.md
// lines 281–285): tiers climb by XP; soulbound is owner-only and NEVER
// reachable by XP, even at ten million.
package credits

import (
	"sort"
	"strings"
)

// AffinityTier is the resolved tier key ("stranger"…"soulbound").
type AffinityTier string

// Default v1 thresholds. Soulbound is absent: it can only be granted by
// isOwner, never by XP.
const (
	TierStranger     AffinityTier = "stranger"
	TierAcquaintance AffinityTier = "acquaintance"
	TierHomie        AffinityTier = "homie"
	TierConfidant    AffinityTier = "confidant"
	TierInseparable  AffinityTier = "inseparable"
	TierSoulbound    AffinityTier = "soulbound"
)

// DefaultTierThresholds is the v1 XP ladder (stranger 0 / acquaintance 50 /
// homie 400 / confidant 1200 / inseparable 3000). Overridable per key from
// config.json cfg.affinity_tiers.
var DefaultTierThresholds = map[string]int{
	string(TierStranger):     0,
	string(TierAcquaintance): 50,
	string(TierHomie):        400,
	string(TierConfidant):    1200,
	string(TierInseparable):  3000,
}

// affinityCreditBonus — v1 AFFINITY_CREDIT_BONUS parity. Higher tiers add
// permanent-window credit on top of the plan limit; unknown/owner tiers add 0.
var affinityCreditBonus = map[string]int{
	string(TierStranger):     0,
	string(TierAcquaintance): 2,
	string(TierHomie):        5,
	string(TierConfidant):    10,
	string(TierInseparable):  20,
	string(TierSoulbound):    0,
}

// AffinityStatus is the complete resolved tier state.
type AffinityStatus struct {
	Tier        AffinityTier
	TierLabel   string
	NextTier    AffinityTier // "" when no next tier exists
	XPToNext    int          // XP still needed for the next tier; 0 when maxed
	ProgressPct int          // progress into the current tier, 0–100
	// DailyCreditBonus adds to the effective daily allowance (v1
	// affinityCreditBonus). Always 0 for unlimited plans (see
	// EffectiveDailyAllowance).
	DailyCreditBonus int
	IsOwner          bool
}

var tierLabels = map[AffinityTier]string{
	TierStranger:     "Stranger",
	TierAcquaintance: "Acquaintance",
	TierHomie:        "Homie",
	TierConfidant:    "Confidant",
	TierInseparable:  "Inseparable",
	TierSoulbound:    "Soulbound",
}

// ResolveAffinity resolves the tier for xp. isOwner forces TierSoulbound —
// the owner-only invariant. customThresholds overrides the default XP ladder
// (config.json cfg.affinity_tiers); the ladder is normalized from its values,
// so entries like {"stranger": 0, "acquaintance": 50, ...} work directly.
func ResolveAffinity(xp int, isOwner bool, customThresholds map[string]int) AffinityStatus {
	if isOwner {
		return AffinityStatus{
			Tier: TierSoulbound, TierLabel: tierLabels[TierSoulbound],
			DailyCreditBonus: affinityCreditBonus[string(TierSoulbound)], IsOwner: true,
		}
	}
	tiers := normalizeThresholds(customThresholds)
	// Tiers are sorted ascending; the last tier whose threshold is <= xp wins.
	current := tiers[len(tiers)-1].Name
	var next AffinityTier
	var lower, upper int
	for i, t := range tiers {
		if xp >= t.Threshold {
			current, next = t.Name, nextOf(tiers, i)
			lower = t.Threshold
			if i+1 < len(tiers) {
				upper = tiers[i+1].Threshold
			} else {
				upper = t.Threshold
			}
		}
	}
	xpToNext := 0
	if next != "" && upper > lower {
		xpToNext = upper - xp
	}
	progress := 100
	if next != "" && upper > lower {
		progress = clampPct((xp - lower), upper-lower)
	}
	return AffinityStatus{
		Tier:             current,
		TierLabel:        tierLabels[current],
		NextTier:         next,
		XPToNext:         xpToNext,
		ProgressPct:      progress,
		DailyCreditBonus: affinityCreditBonus[string(current)],
	}
}

// nextOf returns "" when t is the top of the ladder.
func nextOf(tiers []tierEntry, i int) AffinityTier {
	if i+1 < len(tiers) {
		return tiers[i+1].Name
	}
	return ""
}

type tierEntry struct {
	Name      AffinityTier
	Threshold int
}

// normalizeThresholds takes the raw override map, drops unknown/non-canonical
// keys and negative values, and returns tiers sorted ascending by threshold.
func normalizeThresholds(custom map[string]int) []tierEntry {
	if len(custom) == 0 {
		custom = DefaultTierThresholds
	}
	tiers := make([]tierEntry, 0, len(custom))
	for _, t := range []AffinityTier{TierStranger, TierAcquaintance, TierHomie, TierConfidant, TierInseparable} {
		if v, ok := custom[string(t)]; ok && v >= 0 {
			tiers = append(tiers, tierEntry{Name: t, Threshold: v})
		}
	}
	if len(tiers) == 0 {
		for _, t := range []AffinityTier{TierStranger, TierAcquaintance, TierHomie, TierConfidant, TierInseparable} {
			tiers = append(tiers, tierEntry{Name: t, Threshold: DefaultTierThresholds[string(t)]})
		}
	}
	sort.Slice(tiers, func(i, j int) bool {
		if tiers[i].Threshold == tiers[j].Threshold {
			return strings.Compare(string(tiers[i].Name), string(tiers[j].Name)) < 0
		}
		return tiers[i].Threshold < tiers[j].Threshold
	})
	return tiers
}

func clampPct(num, denom int) int {
	if denom <= 0 {
		return 100
	}
	pct := num * 100 / denom
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}
