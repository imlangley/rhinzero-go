package dispatch

// admission.go - the trusted passive-cost seam for an already-admitted frame.
//
// Only the app's verified passive-AI path may override the route cost, and only
// for the "rhin" trigger. Normal Dispatch/DispatchAdmitted keep the typed route
// cost; nested child dispatch never inherits this override.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// maxAdmissionCost bounds a caller-supplied override; it is not a billing
// catalog and must never be used to invent arbitrary prices.
const maxAdmissionCost = 100_000

// Admission carries an optional trusted cost override for one admitted frame.
type Admission struct {
	CostSpec *credits.CostSpec
	// AllowCostIncrease lets the trusted handler raise the pending reservation
	// AFTER admission (a passive text turn that obtains a vision image). It is
	// set only by the verified passive-AI origin, never by a model or command
	// string; explicit .rhin and ordinary routes keep their reserved cost.
	AllowCostIncrease bool
}

// DispatchAdmittedWith runs the admitted pipeline with an optional cost
// override. The override is accepted only for the verified "rhin" trigger with
// a non-negative, bounded spec; every other command keeps its normal route
// cost. It still journals the terminal outcome once.
func (d *Dispatcher) DispatchAdmittedWith(ctx context.Context, env ingest.Envelope, now time.Time, admission Admission) Result {
	opts := dispatchOptions{journal: true, allowCostIncrease: admission.AllowCostIncrease}
	if (opts.allowCostIncrease || admission.CostSpec != nil) &&
		!strings.EqualFold(strings.TrimSpace(env.Command), "rhin") {
		return ResultGuardRejected
	}
	if admission.CostSpec != nil {
		spec := *admission.CostSpec
		if err := validateAdmissionCost(spec); err != nil {
			if logger := d.logger(); logger != nil {
				logger.Warn("admission_cost_rejected", "err", err)
			}
			return ResultGuardRejected
		}
		opts.costSpec = &spec
	}
	return d.dispatchAdmittedWith(ctx, env, now, opts)
}

func validateAdmissionCost(spec credits.CostSpec) error {
	if spec.Cost < 0 || spec.Cost > maxAdmissionCost {
		return fmt.Errorf("dispatch: admission cost out of range")
	}
	if spec.DefaultRefundRatio < 0 || spec.DefaultRefundRatio > 1 {
		return fmt.Errorf("dispatch: admission refund ratio out of range")
	}
	if spec.Category == "" {
		return fmt.Errorf("dispatch: admission category required")
	}
	return nil
}
