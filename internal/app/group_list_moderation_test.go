// group_list_moderation_test.go — proves configured per-group lists actually
// drive the inbound moderation consumer, not just the command handlers.
package app

import (
	"context"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
)

func TestGroupListsDriveInboundModeration(t *testing.T) {
	a, fake := moderationTestApp(t)
	ctx := context.Background()
	const (
		configured = "120363000000000001@g.us"
		plain      = "120363000000000002@g.us"
		other      = "120363000000000003@g.us"
		sender     = "6281111111111@s.whatsapp.net"
	)

	for _, chat := range []string{configured, plain, other} {
		if err := a.Store.UpsertGroupSettings(ctx, store.GroupSettings{
			GroupJID: chat, AntilinkMode: groups.AntilinkDelete,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Store.SetGroupFeature(ctx, configured, func(f *store.GroupFeatures) {
		f.Antitoxic = true
		f.Links = []string{"t.me"}
		f.Badwords = []string{"budot"}
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.SetGroupFeature(ctx, plain, func(f *store.GroupFeatures) {
		f.Antitoxic = true
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.SetGroupFeature(ctx, other, func(f *store.GroupFeatures) {
		f.Links = []string{"example.com"}
	}); err != nil {
		t.Fatal(err)
	}

	// Per-group badword fires only in the group that configured it.
	a.HandleInboundMessage(ctx, groupEvent("GL1", configured, sender, "dasar budot"))
	if len(fake.revoked) != 1 {
		t.Fatalf("configured badword should revoke once, got %v", fake.revoked)
	}
	a.HandleInboundMessage(ctx, groupEvent("GL2", plain, sender, "dasar budot"))
	if len(fake.revoked) != 1 {
		t.Fatalf("another group's badword must not fire globally, got %v", fake.revoked)
	}

	// Per-group antilink filter: t.me fires only where configured; an unlisted
	// URL is ignored by that group, and another group's list differs.
	a.HandleInboundMessage(ctx, groupEvent("GL3", configured, sender, "https://t.me/channel"))
	if len(fake.revoked) != 2 {
		t.Fatalf("configured link should revoke, got %v", fake.revoked)
	}
	a.HandleInboundMessage(ctx, groupEvent("GL4", configured, sender, "https://example.com/x"))
	if len(fake.revoked) != 2 {
		t.Fatalf("unlisted link must not fire in configured group, got %v", fake.revoked)
	}
	a.HandleInboundMessage(ctx, groupEvent("GL5", other, sender, "https://example.com/x"))
	if len(fake.revoked) != 3 {
		t.Fatalf("other group's link list should revoke, got %v", fake.revoked)
	}
}
