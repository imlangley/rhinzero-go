package app

// group_transport_owner_cancel_test.go — the coalesced joined-group fetch must
// outlive the first caller: an owner cancellation must not fail waiters whose
// own contexts are still live.

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
)

func TestListGroupsOwnerCancelKeepsSharedFetch(t *testing.T) {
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

	ownerCtx, cancelOwner := context.WithCancel(context.Background())
	ownerErr := make(chan error, 1)
	go func() {
		_, err := w.ListGroups(ownerCtx)
		ownerErr <- err
	}()
	<-started

	reached := make(chan struct{}, 1)
	waiterN := make(chan int, 1)
	waiterErr := make(chan error, 1)
	go func() {
		groups, err := w.ListGroups(doneSignalContext{Context: context.Background(), done: reached})
		if err != nil {
			waiterErr <- err
			return
		}
		waiterN <- len(groups)
	}()
	select {
	case <-reached:
	case <-time.After(2 * time.Second):
		t.Fatal("waiter never reached the inflight wait")
	}

	cancelOwner()
	select {
	case err := <-ownerErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("owner err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("owner did not return on its cancellation")
	}

	close(release)
	select {
	case n := <-waiterN:
		if want := len(fakeJoinedGroups()); n != want {
			t.Fatalf("waiter groups = %d, want %d", n, want)
		}
	case err := <-waiterErr:
		t.Fatalf("waiter inherited owner cancellation: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not receive the shared result")
	}
}
