// affinity.go — shared affinity ladder used by the billing store and the
// credits status projection. Keeping one policy table here stops the store
// allowance and the status display from drifting (v1 AFFINITY_CREDIT_BONUS and
// resolveAffinityTier).
package store

import (
	"strings"
)

// affinityTierOrder is the v1 ranking. Soulbound is owner-only and can never be
// reached from XP, but it still ranks above inseparable for promotion checks.
var affinityTierOrder = []string{
	"stranger", "acquaintance", "homie", "confidant", "inseparable", "soulbound",
}

// affinityBonusByTier is v1 AFFINITY_CREDIT_BONUS. Unknown/empty tiers add 0.
var affinityBonusByTier = map[string]int64{
	"stranger":     0,
	"acquaintance": 2,
	"homie":        5,
	"confidant":    10,
	"inseparable":  20,
	"soulbound":    0,
}

// defaultAffinityThresholds is the v1 XP ladder (soulbound absent: owner-only).
var defaultAffinityThresholds = map[string]int{
	"stranger":     0,
	"acquaintance": 50,
	"homie":        400,
	"confidant":    1200,
	"inseparable":  3000,
}

func normalizeAffinityTier(tier string) string {
	return strings.ToLower(strings.TrimSpace(tier))
}

// AffinityTierValid reports whether tier is a canonical affinity key.
func AffinityTierValid(tier string) bool {
	_, ok := affinityBonusByTier[normalizeAffinityTier(tier)]
	return ok
}

// AffinityBonus is the v1 daily-allowance bonus for tier; unknown/empty = 0.
func AffinityBonus(tier string) int64 { return affinityBonusByTier[normalizeAffinityTier(tier)] }

// AffinityDefaultThresholds returns a copy of the default XP ladder.
func AffinityDefaultThresholds() map[string]int {
	out := make(map[string]int, len(defaultAffinityThresholds))
	for k, v := range defaultAffinityThresholds {
		out[k] = v
	}
	return out
}

// normalizeAffinityThresholds keeps only canonical non-negative entries; an
// empty/absent ladder falls back to the v1 defaults.
func normalizeAffinityThresholds(custom map[string]int) map[string]int {
	out := make(map[string]int, len(custom))
	for _, tier := range affinityTierOrder {
		if tier == "soulbound" {
			continue // never XP-reachable
		}
		if v, ok := custom[tier]; ok && v >= 0 {
			out[tier] = v
		}
	}
	if len(out) == 0 {
		return AffinityDefaultThresholds()
	}
	return out
}

// ResolveAffinityTier resolves the XP tier along the FIXED rank order (v1
// appDataStore: rank order, not threshold order). A supplied threshold only
// promotes once reached, and the highest-RANK satisfied tier wins — so a partial
// ladder never hands out a tier below its entry threshold, and a non-monotonic
// ladder (e.g. confidant:50 with homie:100) resolves to the higher rank rather
// than the smaller threshold. A tier absent from the ladder is unreachable, so
// {homie:100} resolves to stranger at XP 0; the default ladder is used only when
// no valid entry is supplied. Soulbound is owner-only and never XP-reachable.
func ResolveAffinityTier(xp int, custom map[string]int) string {
	thresholds := normalizeAffinityThresholds(custom)
	current := "stranger"
	for _, tier := range affinityTierOrder {
		if tier == "soulbound" {
			continue
		}
		if v, ok := thresholds[tier]; ok && xp >= v {
			current = tier
		}
	}
	return current
}

// affinityRank orders tiers for promotion. An empty/invalid stored tier ranks
// as stranger (the v1 default), so XP 0 never rewrites an empty override.
func affinityRank(tier string) int {
	t := normalizeAffinityTier(tier)
	for i, name := range affinityTierOrder {
		if name == t {
			return i
		}
	}
	return 0
}

// resolveStoredTier prefers a valid stored tier, else the XP ladder.
func resolveStoredTier(override string, xp int, thresholds map[string]int) string {
	if tier := normalizeAffinityTier(override); AffinityTierValid(tier) {
		return tier
	}
	return ResolveAffinityTier(xp, thresholds)
}

// effectiveDailyAllowance is the billable daily limit: plan base + resolved tier
// bonus. A persisted plan="owner" stays free here (owner bypass lives only in
// credits.Service); a non-owner stored soulbound adds 0.
func effectiveDailyAllowance(plan, override string, xp int, thresholds map[string]int) int64 {
	return effectivePlanLimit(plan) + AffinityBonus(resolveStoredTier(override, xp, thresholds))
}

// SetAffinityThresholds installs the boot-static XP ladder (config.json
// cfg.affinity_tiers). Safe to call again: the normalized map is swapped
// atomically, and readers never mutate it.
func (db *DB) SetAffinityThresholds(custom map[string]int) {
	normalized := normalizeAffinityThresholds(custom)
	db.affinityTiers.Store(&normalized)
}

func (db *DB) affinityThresholds() map[string]int {
	if p := db.affinityTiers.Load(); p != nil {
		return *p
	}
	return defaultAffinityThresholds
}
