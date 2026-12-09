package groups

// archive_cancel_test.go — the janitor's prune pass must stop issuing metadata
// IQs once its bounded context is canceled, so one large archive cannot starve
// every other cleanup.

import (
	"context"
	"errors"
	"testing"
)

type cancelingInspector struct {
	cancel context.CancelFunc
	calls  int
}

func (c *cancelingInspector) QueryAllGroups(context.Context) ([]string, error) {
	return []string{"live@g.us"}, nil
}

func (c *cancelingInspector) GroupStillExists(context.Context, string) (bool, error) {
	c.calls++
	c.cancel()
	return false, nil
}

func TestPruneStaleGroupsStopsOnCancelledContext(t *testing.T) {
	db := newTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	insp := &cancelingInspector{cancel: cancel}
	report, err := PruneStaleGroups(ctx, db, []string{"a@g.us", "b@g.us"}, insp)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if insp.calls != 1 {
		t.Fatalf("GroupStillExists calls = %d, want 1 (no IQ after cancel)", insp.calls)
	}
	if len(report.Pruned) != 0 {
		t.Fatalf("pruned after cancel: %v", report.Pruned)
	}
}
