// credit_adjustment.go — trusted post-admission cost increase seam.
//
// A passive AI turn is reserved at its text price (1). Only after the caller
// holds the real evidence for the vision price (validated image bytes) may it
// ask to raise that same pending reservation. This function is deliberately
// inert outside an admitted frame and unless the trusted admission set
// AllowCostIncrease, so explicit .rhin, ordinary routes, nested children and
// bare tool callers keep their reserved cost.
package dispatch

import (
	"context"
	"fmt"
)

// EnsureCreditCost raises the admitted frame's pending reservation to total
// credits. It returns nil when there is nothing to raise (no admitted frame, no
// permission, owner/free lease, or the lease already costs at least total).
// A store denial (ErrInsufficientCredits, ErrReservationStale, ...) is returned
// with its cause so the caller can refuse the paid work honestly.
func EnsureCreditCost(ctx context.Context, total int) error {
	cc, ok := ctx.Value(commandContextKey{}).(*CommandContext)
	if !ok || cc == nil || !cc.allowCreditCostIncrease || cc.CreditLease == nil {
		return nil
	}
	if total <= 0 || total > maxAdmissionCost {
		return fmt.Errorf("dispatch: credit cost out of range")
	}
	return cc.CreditLease.EnsureCost(ctx, total)
}
