// affinity.go — v1 resolveAffinityTier / affinityCreditBonus parity (AGENTS.md
// lines 281–285): tiers climb by XP; soulbound is owner-only and NEVER
// reachable by XP, even at ten million.
package credits

import (
	"strings"

	"github.com/imlangley/rhinzero-go/internal/store"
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

// DefaultTierThresholds is the v1 XP ladder, sourced from the shared store
// policy so billing and status cannot drift.
var DefaultTierThresholds = store.AffinityDefaultThresholds()

// tierBonus is v1 AFFINITY_CREDIT_BONUS for tier (shared store policy).
func tierBonus(tier AffinityTier) int { return int(store.AffinityBonus(string(tier))) }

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
			DailyCreditBonus: tierBonus(TierSoulbound), IsOwner: true,
		}
	}
	// The tier comes from the shared store rank ladder; next/progress use the
	// same fixed rank order, so the display never points below the shown tier.
	current := AffinityTier(store.ResolveAffinityTier(xp, customThresholds))
	next, xpToNext, progress := projectTier(current, xp, customThresholds)
	return AffinityStatus{
		Tier:             current,
		TierLabel:        tierLabels[current],
		NextTier:         next,
		XPToNext:         xpToNext,
		ProgressPct:      progress,
		DailyCreditBonus: tierBonus(current),
	}
}

// AffinityForProfile projects the STORED tier when it is valid (an explicit
// override is billing truth), else the XP-resolved tier. Owners keep the forced
// soulbound/unlimited state; a non-owner stored soulbound adds 0 and is never
// owner.
func AffinityForProfile(override string, xp int, isOwner bool, customThresholds map[string]int) AffinityStatus {
	if isOwner {
		return ResolveAffinity(xp, true, customThresholds)
	}
	tier := strings.ToLower(strings.TrimSpace(override))
	if tier == "" || !store.AffinityTierValid(tier) {
		return ResolveAffinity(xp, false, customThresholds)
	}
	// A valid stored tier is billing truth: project the displayed rung directly
	// instead of resolving the XP tier and then overriding every projected field.
	shown := AffinityTier(tier)
	next, xpToNext, progress := projectTier(shown, xp, customThresholds)
	return AffinityStatus{
		Tier:             shown,
		TierLabel:        tierLabels[shown],
		NextTier:         next,
		XPToNext:         xpToNext,
		ProgressPct:      progress,
		DailyCreditBonus: tierBonus(shown),
	}
}

type tierEntry struct {
	Name      AffinityTier
	Threshold int
}

// tierLadder returns the supplied (valid, non-negative) tiers in fixed RANK
// order — the same order the store uses to resolve a tier — excluding the
// owner-only soulbound rung. An empty/absent config falls back to the default
// ladder so progress still has a basis; a tier absent from a partial ladder is
// simply not present. The fixed rung array keeps projection allocation-free;
// DefaultTierThresholds is deliberately read per call because callers mutate it.
func tierLadder(custom map[string]int) ([5]tierEntry, int) {
	var ladder [5]tierEntry
	rank := [...]AffinityTier{TierStranger, TierAcquaintance, TierHomie, TierConfidant, TierInseparable}
	src := custom
	if len(src) == 0 {
		src = DefaultTierThresholds
	}
	n := 0
	for _, t := range rank {
		if v, ok := src[string(t)]; ok && v >= 0 {
			ladder[n] = tierEntry{Name: t, Threshold: v}
			n++
		}
	}
	if n == 0 {
		for _, t := range rank {
			ladder[n] = tierEntry{Name: t, Threshold: DefaultTierThresholds[string(t)]}
			n++
		}
	}
	return ladder, n
}

// projectTier projects the next higher rung and the progress band for the shown
// tier, in fixed rank order. A tier not present in the ladder (a stored
// soulbound, or a stored tier outside a partial custom config) reports no next
// rung rather than inventing a threshold. A non-increasing next threshold is
// ambiguous and also reports no next rung instead of a lower-ranked tier.
func projectTier(tier AffinityTier, xp int, custom map[string]int) (AffinityTier, int, int) {
	ladder, n := tierLadder(custom)
	for i := 0; i < n; i++ {
		t := ladder[i]
		if t.Name != tier {
			continue
		}
		if i+1 >= n {
			return "", 0, 100 // top of the supplied ladder
		}
		next := ladder[i+1]
		if next.Threshold <= t.Threshold {
			return "", 0, 100 // non-monotonic: no honest next rung
		}
		xpToNext := next.Threshold - xp
		if xpToNext < 0 {
			xpToNext = 0
		}
		return next.Name, xpToNext, clampPct(xp-t.Threshold, next.Threshold-t.Threshold)
	}
	return "", 0, 100 // shown tier is not in this ladder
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
