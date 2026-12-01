package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/types"
)

const detailsTransportGroup = "120363021212121299@g.us"

// TestAIParityGroupDetailsTransport covers the offline-reachable contract: the
// pinned client is absent in tests, but parsing, context and error wrapping are
// real. The success IQ path itself is the whatsmeow Client method.
func TestAIParityGroupDetailsTransport(t *testing.T) {
	w := &waAdapter{}
	ctx := context.Background()
	if err := w.GroupSetName(ctx, "", "Tim"); err == nil || !strings.Contains(err.Error(), "parse group jid") {
		t.Fatalf("invalid jid name err = %v", err)
	}
	if err := w.GroupSetDescription(ctx, "", "desc"); err == nil || !strings.Contains(err.Error(), "parse group jid") {
		t.Fatalf("invalid jid desc err = %v", err)
	}
	if err := w.GroupSetName(ctx, detailsTransportGroup, "Tim"); err == nil || !strings.Contains(err.Error(), "no whatsmeow client") {
		t.Fatalf("nil client name err = %v", err)
	}
	if err := w.GroupSetDescription(ctx, detailsTransportGroup, "desc"); err == nil || !strings.Contains(err.Error(), "no whatsmeow client") {
		t.Fatalf("nil client desc err = %v", err)
	}
}

func TestGroupDetailsTransportHelper(t *testing.T) {
	w := &waAdapter{}
	var got types.JID
	if err := w.groupSetEffect(context.Background(), detailsTransportGroup, func(jid types.JID) error {
		got = jid
		return nil
	}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got.String() != detailsTransportGroup {
		t.Fatalf("jid = %q", got.String())
	}

	sentinel := errors.New("host refused")
	if err := w.groupSetEffect(context.Background(), detailsTransportGroup, func(types.JID) error {
		return sentinel
	}); !errors.Is(err, sentinel) {
		t.Fatalf("cause lost: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := w.groupSetEffect(ctx, detailsTransportGroup, func(types.JID) error {
		return ctx.Err()
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel lost: %v", err)
	}

	called := false
	if err := w.groupSetEffect(context.Background(), "", func(types.JID) error {
		called = true
		return nil
	}); err == nil || called {
		t.Fatalf("invalid jid applied=%v err=%v", called, err)
	}
	if err := w.groupSetEffect(context.Background(), detailsTransportGroup, nil); err == nil {
		t.Fatal("nil apply accepted")
	}
}
