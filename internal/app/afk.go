// afk.go — AFK for group frames: the return notice, the tag counter and its ban.
// The command layer owns the shared text and target helpers, so .afk and this
// path format the same way.
package app

import (
	"context"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// sendAFKBack is best-effort like the previous plain reply: a failed send is
// logged, never retried or replayed, and never changes the AFK state already
// cleared by the caller. The mention target and the @token are the same
// canonical sender form; without a mention surface the text falls back to the
// readable name only (no fake @handle).
func (a *App) sendAFKBack(ctx context.Context, wiring *pendingWiring, env ingest.Envelope, elapsedMS int64) {
	if wiring == nil || wiring.cmdDeps == nil {
		return
	}
	deps := wiring.cmdDeps
	target := commands.AFKMentionTarget(env)
	name := commands.AFKDisplayName(target, env.PushName)
	duration := commands.DurationWords(time.Duration(elapsedMS) * time.Millisecond)
	if target != "" && deps.GroupLister != nil {
		text := commands.AFKBackNotice(name, mention.Token(target), duration)
		if err := deps.GroupLister.SendMentions(ctx, env.ChatJID, env.MessageID, env.SenderJID, text, []string{target}); err != nil {
			if a.Logger != nil {
				a.Logger.Warn("afk_back_send_failed", "err", err)
			}
		}
		return
	}
	if r, ok := deps.Media.(dispatch.ReplyMessenger); ok {
		_ = r.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			commands.AFKBackNotice(name, "", duration))
	}
}

// handleAFK ports v1's AFK cases (interactive.js:945-991) for one group frame:
//
//   - the sender returning from AFK (isAfkBack) gets a notice and their AFK
//     state is cleared;
//   - tagging an AFK member bumps a bounded (target,tagger) counter; at the
//     v1 ceiling (10) the tagger is banned 1 day and notified in DM.
//
// handled=true means the frame was consumed. All identities are opaque: the
// AFK target and tagger are canonical JIDs from the envelope/store, never
// derived from LID digits. Missing metadata fails closed (no counter, no ban).
func (a *App) handleAFK(ctx context.Context, env ingest.Envelope) (dispatch.Result, bool) {
	a.mu.Lock()
	wiring := a.pending
	owner := a.ownerCheck
	a.mu.Unlock()
	if wiring == nil || wiring.cmdDeps == nil || wiring.cmdDeps.DB == nil {
		return dispatch.ResultOK, false
	}
	if env.IsFromMe || env.SenderJID == "" {
		return dispatch.ResultOK, false
	}
	// The bot's owner/coowner never trips the AFK rules (v1 !is.owner &&
	// !is.coowner, interactive.js:915-916). is.me is already excluded above.
	if owner != nil && owner(env.SenderJID, env.SenderLID) {
		return dispatch.ResultOK, false
	}
	db := wiring.cmdDeps.DB

	// isTagAfk (v1:911-917): mention of an AFK member other than the sender,
	// with the message carrying "@" (or a quote).
	target, ok := a.afkTagTarget(ctx, db, wiring.cmdDeps.GroupLister, env)
	if ok {
		return a.handleAFKTag(ctx, db, env, target)
	}

	// isAfkBack (v1:930, 983-991): the sender was away and speaks again. A
	// cheap read first so an ordinary group message never opens a write
	// transaction just to discover it is not AFK.
	if _, away, err := db.GetAFK(ctx, env.SenderJID); err != nil {
		a.Logger.Warn("afk_get_failed", "err", err)
		return dispatch.ResultOK, false
	} else if !away {
		return dispatch.ResultOK, false
	}
	elapsed, was, err := db.ClearAFK(ctx, env.SenderJID, time.Now().UnixMilli())
	if err != nil {
		a.Logger.Warn("afk_clear_failed", "err", err)
		return dispatch.ResultOK, false
	}
	if was {
		a.sendAFKBack(ctx, wiring, env, elapsed)
		return dispatch.ResultOK, true
	}
	return dispatch.ResultOK, false
}

// afkTagTarget returns the store key of the first candidate who is currently
// AFK and is not the sender (v1 interactive.js:913). Candidates are the frame's
// explicit mentions plus the quoted participant's own provenance when the
// stanza carries it (Participant + paired alt), never the unrelated original
// sender and never a digit-derived JID. Each candidate keeps its PN/LID
// namespace with any device suffix stripped.
//
// A direct GetAFK hit is authoritative. On a miss, ONE bounded roster read (the
// same chat, verified PN/LID pairs only) may resolve the other form of the same
// participant — the AFK state may have been saved under the paired form. No
// roster means exact matches only (fail closed); the roster call uses the
// caller's context and never runs for an ordinary message without a candidate.
func (a *App) afkTagTarget(ctx context.Context, db *store.DB, lister commands.GroupLister, env ingest.Envelope) (string, bool) {
	if !strings.Contains(env.RawText, "@") && env.Quoted == nil {
		return "", false
	}
	candidates := afkTargetCandidates(env)
	if len(candidates) == 0 {
		return "", false
	}
	self := afkSelfKeys(env)
	var roster []commands.GroupMemberName
	rosterLoaded := false
	for _, key := range candidates {
		if _, isSelf := self[key]; isSelf {
			continue // the sender's own PN/LID is never a tag target
		}
		away, err := afkAway(ctx, db, key)
		if err != nil {
			a.Logger.Warn("afk_get_failed", "err", err)
			return "", false
		}
		if away {
			return key, true
		}
		// Direct miss: try the participant's verified other form once.
		if !rosterLoaded {
			rosterLoaded = true
			roster = afkRoster(ctx, lister, env.ChatJID)
		}
		pair, ok := afkRosterPair(roster, key)
		if !ok {
			continue
		}
		if _, isSelf := self[pair]; isSelf {
			continue
		}
		away, err = afkAway(ctx, db, pair)
		if err != nil {
			a.Logger.Warn("afk_get_failed", "err", err)
			return "", false
		}
		if away {
			return pair, true
		}
	}
	return "", false
}

// afkTargetCandidates normalizes the frame's real target provenance to
// canonical personal JIDs: mentions first, then the quoted participant and its
// stanza-paired alternate. Group/newsletter/unknown servers are dropped, and
// the result is deduped by canonical key.
func afkTargetCandidates(env ingest.Envelope) []string {
	raw := make([]string, 0, len(env.MentionedJIDs)+2)
	raw = append(raw, env.MentionedJIDs...)
	if env.Quoted != nil {
		raw = append(raw, env.Quoted.Participant, env.QuotedParticipantAlt)
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, r := range raw {
		key, ok := personalJIDKey(r)
		if !ok {
			continue // opaqueness: only 1:1 identities can hold AFK state
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	return out
}

// afkSelfKeys is the sender's own identity in every namespace the frame proves:
// canonical PN, LID and original wire address. A candidate matching any of
// them is self tagging, never an AFK target.
func afkSelfKeys(env ingest.Envelope) map[string]struct{} {
	out := make(map[string]struct{}, 3)
	for _, raw := range []string{env.SenderJID, env.SenderLID, env.SenderAddress} {
		if key, ok := personalJIDKey(raw); ok {
			out[key] = struct{}{}
		}
	}
	return out
}

// afkAway reads one canonical store key.
func afkAway(ctx context.Context, db *store.DB, key string) (bool, error) {
	_, away, err := db.GetAFK(ctx, key)
	return away, err
}

// afkRoster returns one bounded roster read for this chat when the lister
// exposes verified PN/LID pairs. An unavailable roster is nil (exact matches
// only), never an inferred mapping.
func afkRoster(ctx context.Context, lister commands.GroupLister, chat string) []commands.GroupMemberName {
	if lister == nil {
		return nil
	}
	dir, ok := lister.(commands.GroupMemberDirectory)
	if !ok {
		return nil
	}
	roster, err := dir.GroupMemberNames(ctx, chat)
	if err != nil {
		return nil
	}
	return roster
}

// afkRosterPair returns the participant's other verified form when key matches
// the primary or AltJID of one roster entry. Same-namespace or digit-only
// coincidences never produce a pair.
func afkRosterPair(roster []commands.GroupMemberName, key string) (string, bool) {
	for _, m := range roster {
		primary, okP := personalJIDKey(m.JID)
		alt, okA := personalJIDKey(m.AltJID)
		if okP && primary == key && okA && alt != key {
			return alt, true
		}
		if okA && alt == key && okP && primary != key {
			return primary, true
		}
	}
	return "", false
}

// handleAFKTag applies v1's tag-AFK rule for one frame whose target is away
// (interactive.js:945-982).
func (a *App) handleAFKTag(ctx context.Context, db *store.DB, env ingest.Envelope, target string) (dispatch.Result, bool) {
	entry, away, err := db.GetAFK(ctx, target)
	if err != nil || !away {
		return dispatch.ResultOK, false // fail closed: no counter without AFK state
	}
	nowMS := time.Now().UnixMilli()
	count, err := db.IncrementAFKTag(ctx, target, env.SenderJID, nowMS)
	if err != nil {
		a.Logger.Warn("afk_tag_increment_failed", "err", err)
		return dispatch.ResultOK, false
	}
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	reply, _ := wiring.cmdDeps.Media.(dispatch.ReplyMessenger)

	if count >= groups.AFKTagLimit {
		// v1: ban the tagger 1 day. The ban MUST land first: only then clear the
		// counter and claim it in-group/DM. A failed ban is an honest failure
		// (retry-once), never a fake "kena ban" line.
		if _, err := db.ExtendBan(ctx, env.SenderJID, 24*time.Hour, nowMS); err != nil {
			a.Logger.Warn("afk_tag_ban_failed", "err", err)
			return dispatch.ResultFailed, true
		}
		if err := db.ClearAFKTag(ctx, target, env.SenderJID); err != nil {
			// The next tag would ban the same person again at once.
			a.Logger.Warn("afk_tag_clear_failed", "err", err)
		}
		if reply != nil {
			_ = reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				groups.AFKBanText(groups.AFKTagLimit))
		}
		if reply != nil {
			_ = reply.ReplyText(ctx, env.SenderJID, "", env.SenderJID,
				groups.AFKBanPMText("1 hari", groups.AFKTagLimit))
		}
		return dispatch.ResultOK, true
	}
	if reply != nil {
		_ = reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			groups.AFKTaggedText(entry.Reason, commands.DateWIB(entry.SinceAt), count, groups.AFKTagLimit))
	}
	return dispatch.ResultOK, true
}
