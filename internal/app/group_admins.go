package app

import (
	"context"
	"fmt"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/types"
)

// groupAdminProbeTimeout bounds the metadata IQ: moderation runs it on the
// serial WA pump, where whatsmeow's own 75s would freeze every chat.
const groupAdminProbeTimeout = 10 * time.Second

// groupAdmins caches who is admin per group, and its name and settings (v1
// toolkit/func.js group cache). The full member list is never kept.
type groupAdmins struct {
	ttl time.Duration

	mu      sync.Mutex
	gen     uint64 // bumped by forget/reset so an older in-flight read is not stored
	entries map[types.JID]groupAdminEntry
}

type groupAdminEntry struct {
	at     time.Time
	admins map[types.JID]struct{}
	info   *types.GroupInfo // Participants holds only the admins
}

// lookup returns the group's entry, reading it with fetch once the entry is
// older than ttl. When the read fails, an expired entry still answers: a rank
// change would have dropped it (forget), so it is the last known truth.
func (c *groupAdmins) lookup(ctx context.Context, group types.JID, fetch func(context.Context, types.JID) (*types.GroupInfo, error)) (groupAdminEntry, error) {
	c.mu.Lock()
	entry, known := c.entries[group]
	gen := c.gen
	c.mu.Unlock()
	if known && time.Since(entry.at) < c.ttl {
		return entry, nil
	}
	fctx, cancel := context.WithTimeout(ctx, groupAdminProbeTimeout)
	defer cancel()
	info, err := fetch(fctx, group)
	if err != nil {
		if known && ctx.Err() == nil {
			return entry, nil
		}
		return groupAdminEntry{}, fmt.Errorf("wa adapter: group info: %w", err)
	}
	slim := *info
	slim.Participants = nil
	for _, p := range info.Participants {
		if p.IsAdmin || p.IsSuperAdmin {
			slim.Participants = append(slim.Participants, p)
		}
	}
	entry = groupAdminEntry{at: time.Now(), admins: adminIdentities(info), info: &slim}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen == gen {
		if c.entries == nil {
			c.entries = make(map[types.JID]groupAdminEntry)
		}
		c.entries[group] = entry
	}
	return entry, nil
}

// forget drops one group after any change to it.
func (c *groupAdmins) forget(group types.JID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	delete(c.entries, group)
}

// reset drops everything: rank changes may have been missed while offline.
func (c *groupAdmins) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	c.entries = nil
}

// adminIdentities lists every identity shape (JID, LID, phone) of the admins,
// because mixed-addressing groups name the same person differently.
func adminIdentities(info *types.GroupInfo) map[types.JID]struct{} {
	admins := make(map[types.JID]struct{})
	for _, p := range info.Participants {
		if !p.IsAdmin && !p.IsSuperAdmin {
			continue
		}
		for _, id := range []types.JID{p.JID, p.LID, p.PhoneNumber} {
			if !id.IsEmpty() {
				admins[id.ToNonAD()] = struct{}{}
			}
		}
	}
	return admins
}
