// group_transport_test.go — offline tests for the joined-group listing. The
// server query answers 429 when repeated, so one batch is cached and a failure
// is classified (never retried) before it reaches the command layer.
package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

func fakeJoinedGroups() []*types.GroupInfo {
	return []*types.GroupInfo{
		{JID: types.NewJID("120363000000000001", types.GroupServer), Name: "Grup Satu"},
		{JID: types.NewJID("120363000000000002", types.GroupServer), Name: "Grup Dua"},
	}
}

// TestListGroupsBatchIsCached proves the joined-group batch is fetched once per
// TTL and that no per-group info call happens on the listing path.
func TestListGroupsBatchIsCached(t *testing.T) {
	fetches := 0
	w := &waAdapter{joinedGroups: func(context.Context) ([]*types.GroupInfo, error) {
		fetches++
		return fakeJoinedGroups(), nil
	}}
	first, err := w.ListGroups(context.Background())
	if err != nil {
		t.Fatalf("first list: %v", err)
	}
	second, err := w.ListGroups(context.Background())
	if err != nil {
		t.Fatalf("cached list: %v", err)
	}
	if fetches != 1 {
		t.Fatalf("server fetches = %d, want 1 within the cache TTL", fetches)
	}
	if len(first) != 2 || len(second) != 2 || first[0].Subject != "Grup Satu" {
		t.Fatalf("groups = %+v / %+v", first, second)
	}
	if first[0].JID != "120363000000000001@g.us" {
		t.Fatalf("jid = %q", first[0].JID)
	}
	// Expire the cache: the next call must query again.
	w.groupListAt = time.Now().Add(-groupListCacheTTL - time.Second)
	if _, err := w.ListGroups(context.Background()); err != nil {
		t.Fatalf("expired list: %v", err)
	}
	if fetches != 2 {
		t.Fatalf("server fetches after TTL = %d, want 2", fetches)
	}
}

// TestListGroupsRateLimitIsClassified proves a 429 keeps its cause but is
// marked for the operator hint, and a failed listing is not cached.
func TestListGroupsRateLimitIsClassified(t *testing.T) {
	w := &waAdapter{joinedGroups: func(context.Context) ([]*types.GroupInfo, error) {
		return nil, whatsmeow.ErrIQRateOverLimit
	}}
	_, err := w.ListGroups(context.Background())
	if !errors.Is(err, commands.ErrGroupListRateLimited) {
		t.Fatalf("error = %v, want ErrGroupListRateLimited", err)
	}
	if !errors.Is(err, whatsmeow.ErrIQRateOverLimit) {
		t.Fatalf("error lost the 429 cause: %v", err)
	}
	if _, ok := w.cachedGroups(); ok {
		t.Fatal("a failed listing must not be cached")
	}
}

func TestListGroupsWithoutClientFails(t *testing.T) {
	if _, err := (&waAdapter{}).ListGroups(context.Background()); err == nil {
		t.Fatal("want error without a client or seam")
	}
}
