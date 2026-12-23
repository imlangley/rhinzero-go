// group_transport_test.go — offline tests for the joined-group listing. The
// server query answers 429 when repeated, so one batch is cached and a failure
// is classified (never retried) before it reaches the command layer.
package app

import (
	"context"
	"errors"
	"sync/atomic"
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

// doneSignalContext reports when ListGroups evaluates Done during its inflight
// wait. ListGroups entry only calls Err, so a signal proves the caller reached
// the coalescing select instead of a cache fast path.
type doneSignalContext struct {
	context.Context
	done chan<- struct{}
}

func (c doneSignalContext) Done() <-chan struct{} {
	c.done <- struct{}{}
	return c.Context.Done()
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

// TestListGroupsRateLimitIsClassified proves a 429 keeps its cause and is
// marked for the operator hint. It is cached as a cooldown error, never as a
// successful listing.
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

// TestListGroupsRateLimitCooldown proves a 429 is cached for one TTL: a second
// tap keeps both causes without re-issuing the IQ, and expiry re-queries.
func TestListGroupsRateLimitCooldown(t *testing.T) {
	var fetches atomic.Int32
	w := &waAdapter{joinedGroups: func(context.Context) ([]*types.GroupInfo, error) {
		fetches.Add(1)
		return nil, whatsmeow.ErrIQRateOverLimit
	}}
	for i := 0; i < 2; i++ {
		_, err := w.ListGroups(context.Background())
		if !errors.Is(err, commands.ErrGroupListRateLimited) {
			t.Fatalf("call %d error = %v, want ErrGroupListRateLimited", i, err)
		}
		if !errors.Is(err, whatsmeow.ErrIQRateOverLimit) {
			t.Fatalf("call %d lost the 429 cause: %v", i, err)
		}
	}
	if got := fetches.Load(); got != 1 {
		t.Fatalf("server fetches = %d, want 1 within the cooldown", got)
	}
	// Expire the cooldown: the next call must query again.
	w.groupListMu.Lock()
	w.groupListErrAt = time.Now().Add(-groupListCacheTTL - time.Second)
	w.groupListMu.Unlock()
	if _, err := w.ListGroups(context.Background()); !errors.Is(err, commands.ErrGroupListRateLimited) {
		t.Fatalf("expired cooldown error = %v", err)
	}
	if got := fetches.Load(); got != 2 {
		t.Fatalf("server fetches after cooldown = %d, want 2", got)
	}
}

// TestListGroupsCacheReturnsCopy proves callers cannot mutate the cached batch.
func TestListGroupsCacheReturnsCopy(t *testing.T) {
	w := &waAdapter{joinedGroups: func(context.Context) ([]*types.GroupInfo, error) {
		return fakeJoinedGroups(), nil
	}}
	first, err := w.ListGroups(context.Background())
	if err != nil {
		t.Fatalf("first list: %v", err)
	}
	first[0].Subject = "mutated"
	second, err := w.ListGroups(context.Background())
	if err != nil {
		t.Fatalf("cached list: %v", err)
	}
	if second[0].Subject != "Grup Satu" {
		t.Fatalf("cache leaked caller mutation: %q", second[0].Subject)
	}
}

// TestListGroupsConcurrentCallersCoalesce proves concurrent callers share one
// in-flight fetch. Each waiter reports from Done that it reached the coalescing
// select while the owner is still blocked; channel handshakes, no sleeps.
func TestListGroupsConcurrentCallersCoalesce(t *testing.T) {
	var fetches atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	w := &waAdapter{joinedGroups: func(context.Context) ([]*types.GroupInfo, error) {
		fetches.Add(1)
		started <- struct{}{}
		<-release
		return fakeJoinedGroups(), nil
	}}
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	ownerErr := make(chan error, 1)
	go func() {
		_, err := w.ListGroups(context.Background())
		ownerErr <- err
	}()
	<-started
	const waiters = 4
	reached := make(chan struct{}, waiters)
	results := make(chan int, waiters)
	for i := 0; i < waiters; i++ {
		go func() {
			groups, err := w.ListGroups(doneSignalContext{Context: context.Background(), done: reached})
			if err != nil {
				results <- -1
				return
			}
			results <- len(groups)
		}()
	}
	for i := 0; i < waiters; i++ {
		select {
		case <-reached:
		case <-time.After(2 * time.Second):
			t.Fatal("waiter never reached the inflight wait")
		}
	}
	close(release)
	if err := <-ownerErr; err != nil {
		t.Fatalf("owner: %v", err)
	}
	want := len(fakeJoinedGroups())
	for i := 0; i < waiters; i++ {
		if n := <-results; n != want {
			t.Fatalf("waiter groups = %d, want %d", n, want)
		}
	}
	if got := fetches.Load(); got != 1 {
		t.Fatalf("server fetches = %d, want 1", got)
	}
}

// TestListGroupsWaiterCancellationReturnsOwnContext proves a waiter already
// blocked in the inflight select observes its own context cancellation instead
// of waiting for the owner. The wrapper reports the Done evaluation, so the
// cancel is issued only once the waiter is known to be waiting.
func TestListGroupsWaiterCancellationReturnsOwnContext(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	w := &waAdapter{joinedGroups: func(context.Context) ([]*types.GroupInfo, error) {
		started <- struct{}{}
		<-release
		return fakeJoinedGroups(), nil
	}}
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	ownerErr := make(chan error, 1)
	go func() {
		_, err := w.ListGroups(context.Background())
		ownerErr <- err
	}()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reached := make(chan struct{}, 1)
	waiterErr := make(chan error, 1)
	go func() {
		_, err := w.ListGroups(doneSignalContext{Context: ctx, done: reached})
		waiterErr <- err
	}()
	select {
	case <-reached:
	case <-time.After(2 * time.Second):
		t.Fatal("waiter never reached the inflight wait")
	}
	cancel()
	select {
	case err := <-waiterErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not honor its own cancellation")
	}
	close(release)
	if err := <-ownerErr; err != nil {
		t.Fatalf("owner: %v", err)
	}
}

// TestListGroupsTransientFailuresAreNotCached proves a non-429 failure and a
// caller cancellation leave neither a cached success, a 429 cooldown, nor an
// inflight entry behind: the next call fetches afresh.
func TestListGroupsTransientFailuresAreNotCached(t *testing.T) {
	generic := errors.New("synthetic transport failure")
	cases := []struct {
		name string
		err  error
	}{
		{name: "generic error", err: generic},
		{name: "context cancellation", err: context.Canceled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var fetches atomic.Int32
			w := &waAdapter{joinedGroups: func(context.Context) ([]*types.GroupInfo, error) {
				if fetches.Add(1) == 1 {
					return nil, tc.err
				}
				return fakeJoinedGroups(), nil
			}}
			if _, err := w.ListGroups(context.Background()); !errors.Is(err, tc.err) {
				t.Fatalf("first error = %v, want %v", err, tc.err)
			}
			if _, ok := w.cachedGroups(); ok {
				t.Fatal("transient failure must not be cached as success")
			}
			w.groupListMu.Lock()
			cachedErr := w.groupListErr
			inflight := w.groupListInflight
			w.groupListMu.Unlock()
			if cachedErr != nil || inflight != nil {
				t.Fatalf("transient failure left cache state: err=%v inflight=%v", cachedErr, inflight)
			}
			if _, err := w.ListGroups(context.Background()); err != nil {
				t.Fatalf("second call: %v", err)
			}
			if got := fetches.Load(); got != 2 {
				t.Fatalf("server fetches = %d, want 2 (transient failure must not be cached)", got)
			}
		})
	}
}

// TestGroupRosterFromInfo proves the one-read roster mapping: device suffixes
// stripped, duplicate participants collapsed, non-user identities dropped and
// display names carried as-is. The stanza's own second PN/LID form becomes
// AltJID so counters stored under either namespace still resolve to a member.
func TestGroupRosterFromInfo(t *testing.T) {
	dev, err := types.ParseJID("62811:4@s.whatsapp.net")
	if err != nil {
		t.Fatalf("parse device jid: %v", err)
	}
	lidDev, err := types.ParseJID("999000:14@lid")
	if err != nil {
		t.Fatalf("parse LID device jid: %v", err)
	}
	gi := &types.GroupInfo{JID: types.NewJID("120363000000000001", types.GroupServer), Participants: []types.GroupParticipant{
		{JID: dev, DisplayName: "Budi"},
		{JID: types.NewJID("62811", types.DefaultUserServer), DisplayName: "Budi dup"},
		{JID: lidDev, PhoneNumber: types.NewJID("62899", types.DefaultUserServer), DisplayName: "Lid User"},
		{JID: types.NewJID("62877", types.DefaultUserServer), LID: types.NewJID("888000", types.HiddenUserServer)},
		{JID: types.NewJID("120363000000000001", types.GroupServer)},
	}}
	roster := groupRosterFromInfo(gi)
	if len(roster) != 3 {
		t.Fatalf("roster = %+v, want the phone + lid entries only", roster)
	}
	if roster[0].JID != "62811@s.whatsapp.net" || roster[0].Name != "Budi" || roster[0].AltJID != "" {
		t.Fatalf("phone entry = %+v", roster[0])
	}
	if roster[1].JID != "999000@lid" || roster[1].Name != "Lid User" || roster[1].AltJID != "62899@s.whatsapp.net" {
		t.Fatalf("lid entry = %+v", roster[1])
	}
	if roster[2].JID != "62877@s.whatsapp.net" || roster[2].AltJID != "888000@lid" {
		t.Fatalf("pn entry alt = %+v", roster[2])
	}
	if empty := groupRosterFromInfo(nil); empty != nil {
		t.Fatalf("nil info roster = %+v", empty)
	}
}

// TestGroupMemberJIDsCanonical proves the .tagall/.hidetag/.blacklist roster
// hands back canonical primary personal JIDs only: device suffixes stripped,
// duplicates collapsed, group/newsletter participants dropped.
func TestGroupMemberJIDsCanonical(t *testing.T) {
	dev, err := types.ParseJID("62811:4@s.whatsapp.net")
	if err != nil {
		t.Fatalf("parse device jid: %v", err)
	}
	lidDev, err := types.ParseJID("999000:14@lid")
	if err != nil {
		t.Fatalf("parse lid jid: %v", err)
	}
	gi := &types.GroupInfo{Participants: []types.GroupParticipant{
		{JID: dev},
		{JID: types.NewJID("62811", types.DefaultUserServer)},
		{JID: lidDev},
		{JID: types.NewJID("123456", types.GroupServer)},
		{JID: types.NewJID("777", types.NewsletterServer)},
	}}
	got := groupMemberJIDs(gi)
	want := []string{"62811@s.whatsapp.net", "999000@lid"}
	if len(got) != len(want) {
		t.Fatalf("members = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("members[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if empty := groupMemberJIDs(nil); len(empty) != 0 {
		t.Fatalf("nil info members = %v", empty)
	}
}

// TestPruneInspectorSharesGroupListCache proves the janitor's inspector reads
// the adapter's TTL cache instead of bypassing it with a raw GetJoinedGroups.
func TestPruneInspectorSharesGroupListCache(t *testing.T) {
	var fetches atomic.Int32
	w := &waAdapter{joinedGroups: func(context.Context) ([]*types.GroupInfo, error) {
		fetches.Add(1)
		return fakeJoinedGroups(), nil
	}}
	p := pruneInspector{listGroups: w.ListGroups}
	for i := 0; i < 2; i++ {
		jids, err := p.QueryAllGroups(context.Background())
		if err != nil {
			t.Fatalf("query %d: %v", i, err)
		}
		if len(jids) != 2 || jids[0] != "120363000000000001@g.us" {
			t.Fatalf("query %d jids = %v", i, jids)
		}
	}
	if got := fetches.Load(); got != 1 {
		t.Fatalf("server fetches = %d, want 1 (janitor must share the cache)", got)
	}
}

func (w *waAdapter) cachedGroups() ([]commands.GroupSummary, bool) {
	w.groupListMu.Lock()
	defer w.groupListMu.Unlock()
	return w.cachedGroupsLocked()
}
