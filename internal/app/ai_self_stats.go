package app

// ai_self_stats.go loads the CURRENT private speaker's own profile plus live
// credit status for the DM get_user_stats tool. Identity and owner state come
// from the admitted frame (ToolContext), never from model arguments. A missing
// profile is reported as no-data, not as an invented zero balance.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// aiSelfStatsBackend is the DM-only authoritative self view. It reads the
// profile ONCE and projects it with the pure credits.StatusFromProfile, so a
// concurrent reservation cannot mix balances and counters from two snapshots.
// It never writes, resets a window or reserves.
func (a *App) aiSelfStatsBackend(ctx context.Context, deps *commands.Deps, senderJID string, isOwner bool) (tools.ToolSelfStats, error) {
	if deps == nil || deps.DB == nil {
		return tools.ToolSelfStats{}, fmt.Errorf("self stats unavailable: no trusted store")
	}
	jid := canonicalToolJID(senderJID)
	if jid == "" {
		return tools.ToolSelfStats{}, fmt.Errorf("self stats unavailable: no sender identity")
	}
	if err := ctx.Err(); err != nil {
		return tools.ToolSelfStats{}, fmt.Errorf("tools: %w", err)
	}
	p, err := deps.DB.GetProfile(ctx, jid)
	if errors.Is(err, store.ErrNotFound) {
		return tools.ToolSelfStats{}, nil
	}
	if err != nil {
		return tools.ToolSelfStats{}, fmt.Errorf("self stats unavailable: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return tools.ToolSelfStats{}, fmt.Errorf("tools: %w", err)
	}
	status := credits.StatusFromProfile(p, isOwner, deps.Tiers)
	windowCurrent := p.DailyWindowKey == status.Window.Key

	stats := tools.ToolSelfStats{
		HasProfile:         true,
		JID:                jid,
		Plan:               status.Plan,
		Affinity:           string(status.Affinity.Tier),
		XP:                 p.XP,
		AIUsageCount:       p.AIUsageCount,
		CommandCount:       p.CommandCount,
		PCMessages:         p.PCMessages,
		PCCommands:         p.PCCommands,
		PCStickers:         p.PCStickers,
		PCMedia:            p.PCMedia,
		PCLastSeenAt:       p.PCLastSeenAt,
		MemberSince:        isoProfileTime(p.CreatedAt),
		ProfileUpdatedAt:   isoProfileTime(p.UpdatedAt),
		TopupCreditBalance: status.TopupBalance,
		Unlimited:          status.Unlimited,
		WindowKey:          status.Window.Key,
		WindowCurrent:      windowCurrent,
	}
	if p.AffinityOverride.Valid && validAffinityTier(p.AffinityOverride.String) {
		stats.StoredAffinity = strings.ToLower(strings.TrimSpace(p.AffinityOverride.String))
	}
	// Owner/unlimited keeps its real top-up balance, but the live PeriodUsed is
	// not meaningful there (statusFromProfile leaves the remaining allowance in
	// it). A stale profile window is likewise not a current balance. In both
	// cases those three fields stay unavailable instead of a fake number.
	if !status.Unlimited && windowCurrent {
		used, planRemaining, totalRemaining := status.PeriodUsed, status.PlanRemaining, status.TotalRemaining
		stats.PeriodCreditUsed = &used
		stats.PlanRemaining = &planRemaining
		stats.TotalRemaining = &totalRemaining
	}
	return stats, nil
}

func isoProfileTime(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano)
}

func validAffinityTier(tier string) bool {
	switch credits.AffinityTier(strings.ToLower(strings.TrimSpace(tier))) {
	case credits.TierStranger, credits.TierAcquaintance, credits.TierHomie,
		credits.TierConfidant, credits.TierInseparable, credits.TierSoulbound:
		return true
	}
	return false
}
