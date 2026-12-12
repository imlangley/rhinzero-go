package store

import (
	"context"
	"testing"
)

// TestFlushPrivateUserStatsAddsCanonicalRow proves the DM activity writer
// creates the profile row on first sight, adds every counter and never moves
// last_seen backwards, without inventing plan or credit values.
func TestFlushPrivateUserStatsAddsCanonicalRow(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	jid := "6281111111111@s.whatsapp.net"

	if err := db.FlushPrivateUserStats(ctx, PrivateUserStat{
		UserJID: jid, Messages: 1, Commands: 1, Stickers: 1, Media: 1, LastSeenAt: 1764400002000,
	}); err != nil {
		t.Fatalf("first flush: %v", err)
	}
	// Older timestamp must not pull last-seen back.
	if err := db.FlushPrivateUserStats(ctx, PrivateUserStat{
		UserJID: jid, Messages: 1, Media: 1, LastSeenAt: 1764400001000,
	}); err != nil {
		t.Fatalf("second flush: %v", err)
	}

	p, err := db.GetProfile(ctx, jid)
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	if p.PCMessages != 2 || p.PCCommands != 1 || p.PCStickers != 1 || p.PCMedia != 2 {
		t.Fatalf("counters = %d/%d/%d/%d, want messages 2, commands 1, stickers 1, media 2",
			p.PCMessages, p.PCCommands, p.PCStickers, p.PCMedia)
	}
	if p.PCLastSeenAt != 1764400002000 {
		t.Fatalf("last seen = %d, want the newer 1764400002000", p.PCLastSeenAt)
	}
	if p.Plan != "free" || p.Credits != 0 {
		t.Fatalf("counter write changed defaults: plan %q credits %d", p.Plan, p.Credits)
	}
}
