package groups

import (
	"context"
	"fmt"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// Archive hygiene (M6.3 — v1 connection/chatArchive.js + the stale group
// pruner from ephemeralPolicy.js#pruneStaleGroups).
//
// v1 bug this fixes: zapo never pruned its thread archive when the bot left or
// was kicked from a group, so the stale record stayed addressable and every
// later send/IQ to it answered "400 bad-request". ForgetChat is the honest
// state — the account is not in that chat.

// ForgetChat drops every trace of a chat when the bot leaves or is kicked
// from a group (stubTypeMsg leave/kick): group settings, member stats, AI
// threads and state. User profiles are never touched. Message history lives in
// the WA session store and is also left alone, matching v1.
func ForgetChat(ctx context.Context, db *store.DB, groupJID string) error {
	if groupJID == "" {
		return nil
	}
	if err := db.ForgetChat(ctx, groupJID); err != nil {
		return fmt.Errorf("groups: forget chat %s: %w", groupJID, err)
	}
	return nil
}

// GroupExistenceInspector is the read-only WA surface the pruner needs. An
// implementation wraps whatsmeow's group queries; the groups package only
// depends on this narrow interface so the pruning rules are unit-testable.
type GroupExistenceInspector interface {
	// QueryAllGroups returns the server's own list of group JIDs the account
	// participates in (group.queryAllGroups: one IQ, complete, not paginated).
	QueryAllGroups(ctx context.Context) ([]string, error)
	// GroupStillExists positively proves the account is still in one group:
	// its metadata answers. v1 groupStillExists.
	GroupStillExists(ctx context.Context, groupJID string) (bool, error)
}

// PruneReport summarizes one PruneStaleGroups run.
type PruneReport struct {
	// Pruned lists groups whose archive record was actually removed
	// (omitted from QueryAllGroups AND confirmed absent via GroupStillExists).
	Pruned []string
	// Kept lists candidate groups whose metadata still answered: the
	// membership list missed them, but they demonstrably exist, so they are
	// kept (deleting a live group's record would be worse than keeping a
	// stale one).
	Kept []string
	// Candidates is the raw candidate count (archived − live) before
	// per-group confirmation.
	Candidates int
}

// PruneStaleGroups drops archive records for groups the account is no longer
// a member of.
//
// CRITICAL v1 semantics (Blueprint §8 M6.3):
//
//   - `group.queryAllGroups` (the server's own membership list) is the primary
//     signal. A group missing from a successful answer is a candidate.
//   - A raw `400` or `403` from a group operation is NOT proof the bot left.
//     `403 not-authorized` means the bot is a non-admin member — a real
//     permission failure on a LIVE group. So candidates are only pruned when
//     the per-group confirmation `GroupStillExists` returns
//     `ConfirmedAbsent == true` (in this interface: `false`, backed by a
//     metadata query that demonstrably failed as absence, not as permission
//     denial).
//   - An unreadable or empty server list yields NO candidates at all: deleting
//     a live group's record is worse than keeping a stale one.
func PruneStaleGroups(ctx context.Context, db *store.DB, knownGroupJIDs []string, inspector GroupExistenceInspector) (PruneReport, error) {
	var report PruneReport

	live, err := inspector.QueryAllGroups(ctx)
	if err != nil || len(live) == 0 {
		// Unreadable or empty list: no candidates, prune nothing.
		return report, nil
	}
	liveSet := make(map[string]bool, len(live))
	for _, jid := range live {
		liveSet[jid] = true
	}

	for _, jid := range knownGroupJIDs {
		if err := ctx.Err(); err != nil {
			return report, err // bounded pass: stop issuing IQs once cancelled
		}
		if liveSet[jid] {
			continue // the server's own list still has it
		}
		report.Candidates++
		exists, err := inspector.GroupStillExists(ctx, jid)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return report, ctxErr
		}
		if err != nil {
			// The confirmation itself failed (transport trouble, ambiguous
			// "400"): never guess. Keep the record and report the group kept.
			report.Kept = append(report.Kept, jid)
			continue
		}
		if exists {
			// Metadata answers: the account is still in the group. The
			// membership list missed it; keep the record.
			report.Kept = append(report.Kept, jid)
			continue
		}
		// ConfirmedAbsent: the server's list omits the group AND its metadata
		// does not answer. This is the only path that prunes.
		if err := ForgetChat(ctx, db, jid); err != nil {
			return report, err
		}
		report.Pruned = append(report.Pruned, jid)
	}
	return report, nil
}
