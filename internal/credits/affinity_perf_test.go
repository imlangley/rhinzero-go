// affinity_perf_test.go — pure projection parity guard for the allocation-free
// affinity ladder. The legacy helpers below mirror the pre-optimization code.
package credits

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/store"
)

type legacyTierEntry struct {
	name      AffinityTier
	threshold int
}

var legacyRank = [5]AffinityTier{TierStranger, TierAcquaintance, TierHomie, TierConfidant, TierInseparable}

func legacyLadder(custom map[string]int) []legacyTierEntry {
	src := custom
	if len(src) == 0 {
		src = DefaultTierThresholds
	}
	tiers := make([]legacyTierEntry, 0, len(src))
	for _, t := range legacyRank {
		if v, ok := src[string(t)]; ok && v >= 0 {
			tiers = append(tiers, legacyTierEntry{name: t, threshold: v})
		}
	}
	if len(tiers) == 0 {
		for _, t := range legacyRank {
			tiers = append(tiers, legacyTierEntry{name: t, threshold: DefaultTierThresholds[string(t)]})
		}
	}
	return tiers
}

func legacyProject(tier AffinityTier, xp int, custom map[string]int) (AffinityTier, int, int) {
	ladder := legacyLadder(custom)
	for i, t := range ladder {
		if t.name != tier {
			continue
		}
		if i+1 >= len(ladder) {
			return "", 0, 100
		}
		next := ladder[i+1]
		if next.threshold <= t.threshold {
			return "", 0, 100
		}
		xpToNext := next.threshold - xp
		if xpToNext < 0 {
			xpToNext = 0
		}
		return next.name, xpToNext, clampPct(xp-t.threshold, next.threshold-t.threshold)
	}
	return "", 0, 100
}

func legacyResolve(xp int, isOwner bool, custom map[string]int) AffinityStatus {
	if isOwner {
		return AffinityStatus{
			Tier: TierSoulbound, TierLabel: tierLabels[TierSoulbound],
			DailyCreditBonus: tierBonus(TierSoulbound), IsOwner: true,
		}
	}
	current := AffinityTier(store.ResolveAffinityTier(xp, custom))
	next, xpToNext, progress := legacyProject(current, xp, custom)
	return AffinityStatus{
		Tier: current, TierLabel: tierLabels[current],
		NextTier: next, XPToNext: xpToNext, ProgressPct: progress,
		DailyCreditBonus: tierBonus(current),
	}
}

func legacyProfile(override string, xp int, isOwner bool, custom map[string]int) AffinityStatus {
	status := legacyResolve(xp, isOwner, custom)
	if isOwner {
		return status
	}
	tier := strings.ToLower(strings.TrimSpace(override))
	if tier == "" || !store.AffinityTierValid(tier) {
		return status
	}
	status.Tier = AffinityTier(tier)
	status.TierLabel = tierLabels[status.Tier]
	status.DailyCreditBonus = tierBonus(status.Tier)
	status.NextTier, status.XPToNext, status.ProgressPct = legacyProject(status.Tier, xp, custom)
	return status
}

func TestAffinityPureProjectionParity(t *testing.T) {
	cases := []struct {
		name     string
		override string
		xp       int
		owner    bool
		custom   map[string]int
	}{
		{"invalid_override", "not-a-tier", 1200, false, nil},
		{"stranger", "stranger", 0, false, nil},
		{"homie", "homie", 0, false, nil},
		{"confidant", "confidant", 1200, false, nil},
		{"soulbound", "soulbound", 3000, false, nil},
		{"owner", "homie", 0, true, nil},
		{"negative_xp", "homie", -50, false, nil},
		{"nonmonotonic_custom", "homie", 100, false, map[string]int{"homie": 100, "confidant": 50}},
		{"all_invalid_custom", "stranger", 400, false, map[string]int{"homie": -1, "confidant": -5}},
		{"partial_custom", "acquaintance", 120, false, map[string]int{"homie": 100}},
		{"empty_custom", "", 420, false, map[string]int{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := ResolveAffinity(tc.xp, tc.owner, tc.custom), legacyResolve(tc.xp, tc.owner, tc.custom); got != want {
				t.Fatalf("ResolveAffinity(%d,%v,%v) = %+v, want %+v", tc.xp, tc.owner, tc.custom, got, want)
			}
			if got, want := AffinityForProfile(tc.override, tc.xp, tc.owner, tc.custom), legacyProfile(tc.override, tc.xp, tc.owner, tc.custom); got != want {
				t.Fatalf("AffinityForProfile(%q,%d,%v,%v) = %+v, want %+v", tc.override, tc.xp, tc.owner, tc.custom, got, want)
			}
		})
	}
}

// DefaultTierThresholds is public and mutable; the fixed ladder must read it
// per call rather than caching a boot-time copy. Serial with restore by design.
func TestAffinityPureProjectionDynamicDefaults(t *testing.T) {
	original := DefaultTierThresholds
	t.Cleanup(func() { DefaultTierThresholds = original })
	DefaultTierThresholds = map[string]int{
		"stranger": 0, "acquaintance": 10, "homie": 20, "confidant": -1, "inseparable": 30,
	}
	for _, xp := range []int{-5, 0, 9, 10, 19, 20, 25, 30} {
		if got, want := ResolveAffinity(xp, false, nil), legacyResolve(xp, false, nil); got != want {
			t.Fatalf("dynamic defaults xp=%d: got %+v, want %+v", xp, got, want)
		}
		if got, want := AffinityForProfile("homie", xp, false, nil), legacyProfile("homie", xp, false, nil); got != want {
			t.Fatalf("dynamic defaults stored homie xp=%d: got %+v, want %+v", xp, got, want)
		}
	}
}

func BenchmarkAffinityForProfileStored(b *testing.B) {
	cases := []struct {
		name     string
		override string
		xp       int
	}{
		{"homie", "homie", 400},
		{"confidant", "confidant", 1200},
		{"soulbound", "soulbound", 0},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				status := AffinityForProfile(tc.override, tc.xp, false, nil)
				if status.Tier != AffinityTier(tc.override) {
					b.Fatalf("stored tier %q projected as %q", tc.override, status.Tier)
				}
			}
		})
	}
}
