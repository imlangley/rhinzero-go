// service.go — high-level credit Service on top of store.DB.
//
// Reservation policy (v1 dispatcher parity):
//   - owners and zero-cost commands take the Noop fast path: no DB write at
//     all (v1 "owner-like sender bypasses with cost 0").
//   - everyone else reserves through store.ReserveCredits, which deducts
//     daily-first and inserts a 30m reserved ledger row.
//   - Commit finalizes (no balance change); Refund restores buckets
//     (media-failure / command-error parity, refundRatio from CostSpec).
//   - sync.Once makes double Commit / double Refund in-process no-ops even
//     though the store is already SQL-idempotent (cross-process safety too).
package credits

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// Service wraps the atomic credit ledger.
type Service struct {
	db *store.DB
}

// NewService builds a Service over the app-data store.
func NewService(db *store.DB) *Service { return &Service{db: db} }

// UserCreditStatus is the complete status for .profile/.credit/.limit and the
// DM self-profile block. PublicGroupSummary is the redacted group variant.
type UserCreditStatus struct {
	JID string

	Plan           string
	PlanName       string
	Unlimited      bool
	PlanLimit      int // plan base + affinity bonus (0 when unlimited)
	BasePlanLimit  int
	AffinityBonus  int
	PeriodUsed     int64
	PlanRemaining  int64 // clamped ≥ 0 (0 when unlimited)
	TopupBalance   int64
	TotalRemaining int64 // plan remaining + topup (0 when unlimited)

	Affinity AffinityStatus
	Window   WindowInfo
}

// PublicGroupSummary strips every plan/credit field: paid tier and balances
// can never leak into a group room (v1 DM vs Group boundary, AGENTS.md
// lines 286–289). Affinity and window remain — those are public.
func (s UserCreditStatus) PublicGroupSummary() UserCreditStatus {
	s.Plan = ""
	s.PlanName = ""
	s.Unlimited = false
	s.PlanLimit = 0
	s.BasePlanLimit = 0
	s.AffinityBonus = 0
	s.PeriodUsed = 0
	s.PlanRemaining = 0
	s.TopupBalance = 0
	s.TotalRemaining = 0
	return s
}

// PeekStatus loads profile + affinity + window without reserving anything.
// customTiers overrides the XP ladder (config.json cfg.affinity_tiers).
// A missing profile reports the free plan with zero usage.
func (s *Service) PeekStatus(ctx context.Context, jid, pushName string, isOwner bool, customTiers map[string]int) (UserCreditStatus, error) {
	canonical := CanonicalUserJID(jid)
	p, err := s.db.GetOrCreateProfile(ctx, canonical, pushName)
	if err != nil {
		return UserCreditStatus{}, err
	}
	return s.statusFromProfile(p, isOwner, customTiers), nil
}

func (s *Service) statusFromProfile(p *store.Profile, isOwner bool, customTiers map[string]int) UserCreditStatus {
	status := UserCreditStatus{
		JID:          p.JID,
		PeriodUsed:   p.DailyCredits, // daily_credits stores the remaining allowance
		TopupBalance: p.Credits,
		Window:       WIBWindow(time.Now()),
	}
	status.Affinity = ResolveAffinity(int(p.XP), isOwner, customTiers)
	status.Plan = NormalizePlan(p.Plan, isOwner)
	if isOwner {
		status.Plan = "owner"
	}
	plan := Plans[status.Plan]
	status.PlanName = plan.Name
	status.Unlimited = plan.Unlimited || isOwner
	if !status.Unlimited {
		status.BasePlanLimit = plan.CreditLimit
		status.AffinityBonus = status.Affinity.DailyCreditBonus
		status.PlanLimit = plan.CreditLimit + status.AffinityBonus
		// daily_credits is the remaining allowance for this window; period
		// used = allowance − remaining, clamped to ≥ 0.
		remaining := p.DailyCredits
		if remaining < 0 {
			remaining = 0
		}
		periodUsed := int64(status.PlanLimit) - remaining
		if periodUsed < 0 {
			periodUsed = 0
		}
		status.PeriodUsed = periodUsed
		status.PlanRemaining = remaining
		status.TotalRemaining = remaining + p.Credits
	}
	return status
}

// leaseState is the in-process finalization state of one Lease. The store's
// SQL is already idempotent across processes; this only guards the local
// decision so a FAILED attempt never consumes the guard.
type leaseState uint8

const (
	leasePending leaseState = iota // reserved, not yet finalized in-process
	leaseCommitted
	leaseRefunded
)

// Lease is one command's reserved credit.
type Lease struct {
	TxID      string // empty on the Noop path
	Cost      int
	CostSpec  CostSpec
	Command   string
	Noop      bool // zero-cost or owner: Commit/Refund are no-ops
	Committed bool

	mu    sync.Mutex
	state leaseState
	db    *store.DB

	refundRatio float64
}

// ErrLeaseFinalized is returned when Commit or Refund is attempted after the
// OPPOSITE operation already completed on the same Lease (in-process guard;
// the store's own SQL idempotency covers cross-process cases).
var ErrLeaseFinalized = errors.New("credits: lease already finalized")

// ReserveForCommand resolves the cost for cmd and reserves credits unless the
// caller is an owner or the command is free. A denied reservation returns
// ErrInsufficientCredits (from the store). The static CommandCost table is the
// only source for this convenience wrapper.
func (s *Service) ReserveForCommand(ctx context.Context, jid, cmd string, isOwner bool) (*Lease, error) {
	return s.ReserveForCommandSpec(ctx, jid, cmd, isOwner, CommandCost(cmd))
}

// ReserveForCommandSpec reserves using a caller-supplied CostSpec. The
// dispatcher uses it to bill the ACTUAL trigger while honouring the resolved
// route's canonical identity (a catalog alias of the voice route bills the
// elevenlabs tier, v1 featureCosts.js isVoiceAlias). cmd stays the ledger
// Command, so the row keeps the exact trigger the user typed.
func (s *Service) ReserveForCommandSpec(ctx context.Context, jid, cmd string, isOwner bool, spec CostSpec) (*Lease, error) {
	canonical := CanonicalUserJID(jid)
	if isOwner || spec.Cost <= 0 {
		// Zero DB write contention: owners and free commands never touch the
		// ledger (v1 owner bypass, cost-0 commands).
		return &Lease{Cost: spec.Cost, CostSpec: spec, Command: cmd, Noop: true}, nil
	}
	res, err := s.db.ReserveCredits(ctx, store.ReserveRequest{
		JID:     canonical,
		Command: cmd,
		Cost:    int64(spec.Cost),
		Reason:  "command",
	})
	if err != nil {
		return nil, err
	}
	return &Lease{
		TxID: res.TxID, Cost: spec.Cost, CostSpec: spec, Command: cmd,
		db: s.db, refundRatio: spec.DefaultRefundRatio,
	}, nil
}

// Commit finalizes the reservation (no balance change).
//
// Semantics:
//   - pending → attempt the store commit; success moves the lease to
//     committed, and a repeated Commit afterwards is a documented no-op.
//   - failure leaves the lease pending, so the caller may retry the commit OR
//     recover with one Refund on a detached budget. A failed attempt must
//     never consume the finalization guard.
//   - a lease already REFUNDED cannot be committed (ErrLeaseFinalized).
func (l *Lease) Commit(ctx context.Context) error {
	if l.Noop {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch l.state {
	case leaseCommitted:
		return nil // documented idempotent double-commit
	case leaseRefunded:
		return ErrLeaseFinalized
	}
	if err := l.db.CommitReservation(ctx, l.TxID, 0); err != nil {
		return err // stay pending: retry or recover with Refund
	}
	l.state = leaseCommitted
	l.Committed = true
	return nil
}

// Refund restores credits. Errors refund in full (v1 parity); a media failure
// refunds the command's CostSpec.DefaultRefundRatio partial ratio when the
// spec carries one. reason is recorded on the ledger row.
//
// Semantics mirror Commit: pending → attempt; success moves the lease to
// refunded and a repeated Refund afterwards returns (0, nil) (documented
// no-op). A failed attempt leaves the lease pending so the caller can retry.
// A lease already COMMITTED cannot be refunded through this guard
// (ErrLeaseFinalized) — a failed commit stays pending and remains refundable,
// which is the recovery path that matters.
func (l *Lease) Refund(ctx context.Context, mediaFailed bool, reason string) (int64, error) {
	if l.Noop {
		return 0, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch l.state {
	case leaseRefunded:
		return 0, nil // documented idempotent double-refund
	case leaseCommitted:
		return 0, ErrLeaseFinalized
	}
	ratio := 1.0
	if mediaFailed && l.refundRatio > 0 {
		ratio = l.refundRatio
	}
	if reason == "" {
		reason = "refund"
	}
	amount, err := l.db.RefundReservation(ctx, l.TxID, ratio, reason, 0)
	if err != nil {
		return 0, err // stay pending: retryable
	}
	l.state = leaseRefunded
	l.Committed = false
	return amount, nil
}
