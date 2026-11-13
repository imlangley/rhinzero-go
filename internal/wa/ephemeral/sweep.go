package ephemeral

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
	"time"
)

// ToggleScope applies one `.set ephemeral <arg>` toggle to a chat list:
// on/off (all), group-on/group-off, priv-on/priv-off. For every target group
// the transport receives exactly one change:
//   - group + on  → SetGroupEphemeralOn(jid, OnSeconds)   [quirk a]
//   - group + off → SetGroupEphemeralOff(jid)             [quirk b]
//   - private     → SetDefaultDisappearingMode per quirk (c) below
//
// Quirk (c): toggling private or all ALWAYS rewrites the account default for
// NEW 1:1 chats via SetDefaultDisappearingMode, even when the chat list is
// empty or every chat is already at the target — the default governs chats the
// bot has never talked to, and skipping it would let a brand-new chat start
// with a 24h timer after the owner turned the feature off.
func ToggleScope(ctx context.Context, tr Transport, states ScopeStates, scope Scope, enabled bool, chatJIDs []string) error {
	// Account default first: the owner's switch must reach new chats the bot
	// has not seen, regardless of what the existing list contains.
	if scope == ScopeAll || scope == ScopePrivate {
		seconds := uint32(0)
		if enabled {
			seconds = OnSeconds
		}
		if err := tr.SetDefaultDisappearingMode(ctx, seconds); err != nil {
			return fmt.Errorf("ephemeral: set default disappearing mode: %w", err)
		}
	}

	targets := filterByScope(chatJIDs, scope)
	for _, jid := range targets {
		if IsGroupJID(jid) {
			if err := applyGroup(ctx, tr, jid, enabled); err != nil {
				return err
			}
			continue
		}
		// 1:1 chats: the account default above already covers new chats; an
		// existing 1:1 chat follows the same profile default in v2 (v1 sent a
		// per-chat EPHEMERAL_SETTING protocol message; the v2 send guard in
		// ApplySendPolicy stamps expiration at send time instead).
	}
	return nil
}

// applyGroup applies the toggle to one group, enforcing quirks (a) and (b).
func applyGroup(ctx context.Context, tr Transport, groupJID string, enabled bool) error {
	if enabled {
		// Quirk (a): the enable path MUST carry a real duration (86400). A
		// zero duration would reach setEphemeralDuration(jid, 0), which the
		// live server answers with "400 bad-request".
		if err := tr.SetGroupEphemeralOn(ctx, groupJID, OnSeconds); err != nil {
			return fmt.Errorf("ephemeral: enable group %s: %w", groupJID, err)
		}
		return nil
	}
	// Quirk (b): disable uses the boolean setting path
	// (group.setSetting(jid, "ephemeral", false)) — NEVER a zero duration.
	if err := tr.SetGroupEphemeralOff(ctx, groupJID); err != nil {
		return fmt.Errorf("ephemeral: disable group %s: %w", groupJID, err)
	}
	return nil
}

// filterByScope narrows a chat list to one scope (v1 filterByScope): status /
// broadcast / newsletter ids are always dropped.
func filterByScope(jids []string, scope Scope) []string {
	var out []string
	for _, jid := range jids {
		switch scope {
		case ScopeGroup:
			if IsGroupJID(jid) {
				out = append(out, jid)
			}
		case ScopePrivate:
			if isPrivateJID(jid) {
				out = append(out, jid)
			}
		default: // all
			if IsGroupJID(jid) || isPrivateJID(jid) {
				out = append(out, jid)
			}
		}
	}
	return out
}

// SweepResult reports what one SweepGroups run did.
type SweepResult struct {
	Applied   []string
	Failed    []string
	Remaining []string // queued but never started after an abort
	Aborted   bool
}

// SweepOptions tunes the sweep; zero values fall back to the v1 constants.
type SweepOptions struct {
	Concurrency int           // default 6
	DelayMin    time.Duration // default 120ms
	DelayMax    time.Duration // default 400ms
	Random      *rand.Rand    // jitter source (nil = global rand)
	Sleep       func(ctx context.Context, d time.Duration) error
}

// SweepGroups applies the policy to groups not already at the target duration.
// Quirk (d): workers run with bounded concurrency (6), a jittered 120–400ms
// gap between starts, and the run aborts immediately after 5 consecutive
// failures (the shape of a throttle or dropped socket).
// Quirk (e): an unknown group is resolved via QueryGroupMetadata BEFORE any
// write, so a stale / non-admin group cannot turn the toggle into a blind
// "400 bad-request"; a group the server does not know is skipped outright.
func SweepGroups(ctx context.Context, tr Transport, groupJIDs []string, targetSec uint32, opts SweepOptions) SweepResult {
	concurrency := opts.Concurrency
	if concurrency <= 0 {
		concurrency = SweepWorkerN
	}
	delayMin, delayMax := opts.DelayMin, opts.DelayMax
	if delayMax <= 0 {
		delayMin, delayMax = SweepDelayMinMS*time.Millisecond, SweepDelayMaxMS*time.Millisecond
	}
	sleep := opts.Sleep
	if sleep == nil {
		sleep = func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		}
	}
	rng := opts.Random
	if rng == nil {
		rng = rand.New(rand.NewSource(time.Now().UnixNano()))
	}

	jobs := make(chan string)
	var applied, failed, remaining []string
	var consecutive int
	var abortMu sync.Mutex
	var aborted bool
	// opts.Random is shared by every worker and math/rand.Rand is not
	// concurrency-safe; guard only the draw, never sleep or transport.
	var rngMu sync.Mutex

	apply := func(ctx context.Context, jid string) error {
		// Quirk (e): resolve the group first. A metadata query is read-only;
		// a group that does not answer it is stale in our list, and writing
		// to it would bounce off "400 bad-request" for nothing.
		meta, err := tr.QueryGroupMetadata(ctx, jid)
		if err != nil {
			return fmt.Errorf("metadata: %w", err)
		}
		if meta.Ephemeral == targetSec {
			return nil // already correct: traffic stays proportional to real work
		}
		if targetSec == 0 {
			return tr.SetGroupEphemeralOff(ctx, jid) // quirk (b)
		}
		return tr.SetGroupEphemeralOn(ctx, jid, targetSec) // quirk (a)
	}

	var wg sync.WaitGroup
	workers := concurrency
	if workers > len(groupJIDs) {
		workers = len(groupJIDs)
	}
	if workers <= 0 {
		return SweepResult{}
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for jid := range jobs {
				abortMu.Lock()
				if consecutive >= AbortAfterFails {
					remaining = append(remaining, jid)
					abortMu.Unlock()
					continue
				}
				abortMu.Unlock()

				if err := apply(ctx, jid); err != nil {
					abortMu.Lock()
					failed = append(failed, jid)
					consecutive++
					if consecutive >= AbortAfterFails {
						aborted = true
					}
					abortMu.Unlock()
				} else {
					abortMu.Lock()
					applied = append(applied, jid)
					consecutive = 0
					abortMu.Unlock()
				}

				if delayMax > 0 {
					rngMu.Lock()
					gap := delayMin + time.Duration(rng.Int63n(int64(delayMax-delayMin+1)))
					rngMu.Unlock()
					if err := sleep(ctx, gap); err != nil {
						return
					}
				}
			}
		}()
	}
	for _, jid := range groupJIDs {
		select {
		case jobs <- jid:
		case <-ctx.Done():
			// Context cancelled: never started jobs are remaining.
			abortMu.Lock()
			remaining = append(remaining, jid)
			abortMu.Unlock()
		}
	}
	close(jobs)
	wg.Wait()

	return SweepResult{
		Applied:   applied,
		Failed:    failed,
		Remaining: remaining,
		Aborted:   aborted,
	}
}
