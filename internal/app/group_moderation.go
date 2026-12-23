// group_moderation.go — group gates in order: command bans, blacklist, feature moderation, warnings.

package app

import (
	"context"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/types/events"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

type groupFeaturesKey struct{}

// withGroupFeatures lets every gate of one group message share one settings
// read. The value is read-only and lives as long as the message's own context.
func withGroupFeatures(ctx context.Context, db *store.DB, chat string) context.Context {
	if db == nil {
		return ctx
	}
	read := sync.OnceValues(func() (store.GroupFeatures, error) { return db.GetGroupFeatures(ctx, chat) })
	return context.WithValue(ctx, groupFeaturesKey{}, read)
}

func groupFeatures(ctx context.Context, db *store.DB, chat string) (store.GroupFeatures, error) {
	if read, ok := ctx.Value(groupFeaturesKey{}).(func() (store.GroupFeatures, error)); ok {
		return read()
	}
	return db.GetGroupFeatures(ctx, chat)
}

// groupIngress applies the sender-level gates BEFORE any group effect
// (moderation, AFK counting, antidelete capture, auto-content routing): the
// owner exemption, private mode (v1 client.js:231) and an active user ban
// (v1 client.js:182). A blocked sender must never delete/kick, bump an AFK
// counter, retain a leaf or reach provider work.
//
// effects=false means "blocked command frame": the frame still goes to the
// dispatcher, which re-checks these gates and owns the rejection reply/journal.
// handled=true means the frame ends here — an ambient frame from a blocked
// sender is a journaled policy drop, and a guard READ error fails CLOSED as
// ResultFailed instead of silently passing the frame through.
func (a *App) groupIngress(ctx context.Context, dispatcher *dispatch.Dispatcher, env ingest.Envelope) (effects bool, result dispatch.Result, handled bool) {
	if env.IsFromMe {
		return true, dispatch.ResultOK, false
	}
	a.mu.Lock()
	owner := a.ownerCheck
	a.mu.Unlock()
	if owner != nil && owner(env.SenderJID, env.SenderLID) {
		return true, dispatch.ResultOK, false
	}
	if dispatcher.Config != nil && !dispatcher.Config() {
		return a.blockGroupIngress(env, "private_mode")
	}
	if dispatcher.DB != nil {
		banned, err := dispatcher.DB.UserBanned(ctx, credits.CanonicalUserJID(env.SenderJID), time.Now().UnixMilli())
		if err != nil {
			a.Logger.Warn("ingress_ban_check_failed", "err", err)
			return false, dispatch.ResultFailed, true
		}
		if banned {
			return a.blockGroupIngress(env, "user_banned")
		}
	}
	// Per-group command ban (v1 admin-blocked command): a banned COMMAND frame
	// must not run moderation/AFK either. The dispatcher re-checks and owns the
	// rejection reply; a blocked read still lets it decide.
	if dispatcher.Groups != nil && env.Command != "" && dispatcher.Router != nil {
		if route, ok := dispatcher.Router.Lookup(env.Command); ok {
			if banned, err := dispatcher.Groups.IsCommandBanned(ctx, env.ChatJID, route.Spec.Name); err != nil {
				a.Logger.Warn("ingress_group_ban_check_failed", "err", err)
			} else if banned {
				return false, dispatch.ResultOK, false
			}
		}
	}
	return true, dispatch.ResultOK, false
}

// blockGroupIngress settles a gate rejection: a command frame proceeds to the
// dispatcher (it rejects + replies), an ambient frame is dropped here.
func (a *App) blockGroupIngress(env ingest.Envelope, reason string) (effects bool, result dispatch.Result, handled bool) {
	if env.Command != "" {
		return false, dispatch.ResultOK, false
	}
	a.Logger.Info("group_ingress_drop",
		"reason", reason, "chat", env.ChatJID, "msg_id", env.MessageID)
	return false, dispatch.ResultOK, true
}

// enforceBlacklist deletes a blacklisted member's group frame and reports
// handled=true so NOTHING else runs (no command, no feature). It runs before the
// group-ingress gates (user ban, command ban) so they cannot skip it, but AFTER
// the global public-mode gate (v1 client.js:219-230: public before interactive),
// which retains precedence. Deletion needs the bot to hold admin; a missing
// inspector, a metadata error, or a failed delete is an honest FAILED
// (retry-once), never a fake success.
func (a *App) enforceBlacklist(ctx context.Context, env ingest.Envelope) (dispatch.Result, bool) {
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	if wiring == nil || wiring.cmdDeps == nil || wiring.cmdDeps.DB == nil || env.IsFromMe || !env.IsGroup {
		return dispatch.ResultOK, false
	}
	features, err := groupFeatures(ctx, wiring.cmdDeps.DB, env.ChatJID)
	if err != nil {
		a.Logger.Warn("moderation_features_load_failed", "err", err)
		return dispatch.ResultFailed, true
	}
	if !blacklistContains(features.Blacklist, env.SenderJID) {
		return dispatch.ResultOK, false
	}
	a.Logger.Warn("moderation_hit",
		"chat", env.ChatJID, "action", "delete", "reason", "blacklist", "msg_id", env.MessageID)
	insp := wiring.dispatcher.Groups
	if insp == nil {
		a.Logger.Warn("moderation_missing_adapter")
		return dispatch.ResultFailed, true
	}
	_, botAdmin, err := insp.IsGroupAdmin(ctx, env.ChatJID, env.SenderJID)
	if err != nil {
		a.Logger.Warn("moderation_admin_check_failed", "err", err)
		return dispatch.ResultFailed, true
	}
	if !botAdmin {
		a.Logger.Warn("moderation_blacklist_bot_not_admin", "chat", env.ChatJID, "msg_id", env.MessageID)
		return dispatch.ResultFailed, true
	}
	runner, ok := wiring.cmdDeps.Media.(dispatch.ReplyMessenger)
	if !ok {
		a.Logger.Warn("moderation_missing_adapter")
		return dispatch.ResultFailed, true
	}
	if err := runner.RevokeMessage(ctx, env.ChatJID, env.SenderJID, env.MessageID); err != nil {
		a.Logger.Warn("moderation_delete_failed", "err", err.Error())
		return dispatch.ResultFailed, true
	}
	return dispatch.ResultOK, true
}

// moderateGroup runs the group feature-moderation checks for an admitted group
// frame, using the PERSISTED GroupFeatures document (not just the legacy
// scalars). handled=true means moderation already decided the outcome.
//
// Permission facts come from real state: the sender's admin status and the
// bot's admin status from the live GroupInspector (metadata round-trip only
// when a feature is armed), the owner flag from the shared owner matcher, and
// the antilink mode from the legacy scalar. Enforcement mirrors v1
// interactive.js: delete the offending message; kick removes the sender.
//
// Any error loading metadata fails CLOSED and HANDLED (ResultFailed, true): the
// frame is not dispatched as if moderation had passed, and the honest failure is
// journaled as retry-once rather than fabricated into a success.
func (a *App) moderateGroup(ctx context.Context, env ingest.Envelope, evt *events.Message) (dispatch.Result, bool) {
	a.mu.Lock()
	wiring := a.pending
	a.mu.Unlock()
	if wiring == nil || wiring.cmdDeps == nil || wiring.cmdDeps.DB == nil {
		return dispatch.ResultOK, false
	}
	features, err := groupFeatures(ctx, wiring.cmdDeps.DB, env.ChatJID)
	if err != nil {
		// Fail CLOSED and HANDLED: a feature state we cannot read must not fall
		// through to dispatch (that would run the frame as if moderation passed).
		a.Logger.Warn("moderation_features_load_failed", "err", err)
		return dispatch.ResultFailed, true
	}
	// antidelete capture rides this one features read (v1 utils.js:610-616):
	// a leaf is retained only while the toggle is ON and moderation did not
	// delete/kick the frame. Folding it here reuses the admin facts, so a group
	// does not pay a second features read + metadata round-trip per message.
	g, err := groups.Settings(ctx, wiring.cmdDeps.DB, env.ChatJID)
	if err != nil {
		a.Logger.Warn("moderation_settings_load_failed", "err", err)
		return dispatch.ResultFailed, true // fail closed + handled
	}
	gate := groupGate{AntilinkMode: g.AntilinkMode}
	a.mu.Lock()
	owner := a.ownerCheck
	a.mu.Unlock()
	if owner != nil {
		gate.SenderIsOwner = owner(env.SenderJID, env.SenderLID)
	}
	if env.IsFromMe {
		gate.SenderIsOwner = true // v1 is.owner includes is.me
	}
	// Metadata round-trip ONLY when this frame could actually change the
	// outcome: the delete/kick family with an optimistically admin bot, or the
	// antidelete retention whose owner/admin exclusion needs the sender's flag.
	// A plain text frame in a group that only armed antiimg pays no round-trip.
	if needsLiveGroupAdmin(features, env, gate) && !gate.SenderIsOwner {
		if insp := wiring.dispatcher.Groups; insp != nil {
			ua, ba, err := insp.IsGroupAdmin(ctx, env.ChatJID, env.SenderJID)
			if err != nil {
				a.Logger.Warn("moderation_admin_check_failed", "err", err)
				if verdictNeedsAdmin(features, env, gate) {
					return dispatch.ResultFailed, true // fail closed + handled
				}
				// Only antidelete retention asked, and no rule can act on this
				// frame: serve it, but retain nothing (the sender may be admin).
				ua = true
			}
			gate.SenderIsAdmin, gate.BotIsAdmin = ua, ba
		}
	}

	verdict := EvaluateGroupFeatures(features, env, gate)
	// v1 switch order (interactive.js:944+): the mute/onlyadmin drop wins, then
	// the AFK cases, then the delete/kick family. AFK is independent of the
	// feature toggles, so it is evaluated even when no feature is armed — but
	// ONLY when moderation itself takes no action. An armed delete/kick frame
	// must not also AFK-count or ban the sender.
	if verdict.Action == groups.ActionIgnore {
		a.Logger.Warn("moderation_mute",
			"chat", env.ChatJID, "reason", verdict.Reason, "msg_id", env.MessageID)
		return dispatch.ResultOK, true
	}
	if verdict.Action == groups.ActionNone {
		a.captureAntidelete(wiring, features, gate, env, evt)
		if result, handled := a.handleAFK(ctx, env); handled {
			return result, true
		}
		return dispatch.ResultOK, false
	}
	a.Logger.Warn("moderation_hit",
		"chat", env.ChatJID, "action", string(verdict.Action),
		"reason", verdict.Reason,
		"msg_id", env.MessageID)
	// Enforcement needs the live adapter (wired with WhatsApp). A REAL failure
	// here is an honest failed outcome (retry-once), never a fake success: a
	// switch arm that missed is logged, and the frame is not journaled as served.
	switch verdict.Action {
	case groups.ActionIgnore:
		// Already handled above; unreachable but kept exhaustive.
	case groups.ActionDelete:
		runner, ok := wiring.cmdDeps.Media.(dispatch.ReplyMessenger)
		if !ok {
			a.Logger.Warn("moderation_missing_adapter")
			return dispatch.ResultFailed, true
		}
		if err := runner.RevokeMessage(ctx, env.ChatJID, env.SenderJID, env.MessageID); err != nil {
			a.Logger.Warn("moderation_delete_failed", "err", err.Error())
			return dispatch.ResultFailed, true
		}
		// The warning ladder (v1 utils.js warnGc) runs only AFTER the delete
		// succeeded: each DELETE-family hit bumps a 24h (group,sender,type)
		// counter and escalates to a kick past the ceiling. A ladder/kick miss is
		// reported honestly (never a fake kick line).
		if !a.applyWarnLadder(ctx, env, verdict, wiring) {
			return dispatch.ResultFailed, true
		}
	case groups.ActionKick:
		transport := wiring.cmdDeps.GroupsTransport
		if transport == nil {
			a.Logger.Warn("moderation_missing_adapter")
			return dispatch.ResultFailed, true
		}
		if err := transport.GroupKick(ctx, env.ChatJID, env.SenderJID); err != nil {
			a.Logger.Warn("moderation_kick_failed", "err", err.Error())
			return dispatch.ResultFailed, true
		}
	}
	return dispatch.ResultOK, true
}

// applyWarnLadder implements v1's warnGc (utils.js:797-819; interactive.js warn
// call sites): bump the (group,sender,type) counter capped at WarnCeiling; when
// it is exceeded, send the kick line and remove the member, otherwise send the
// warn bubble. The counter lives in the store so a restart never loses it.
//
// It returns false when a required step failed (counter write, or the kick at
// the ceiling): the caller then reports an honest failed outcome instead of a
// fake success. A missing transport also fails: no fake kick line is sent.
func (a *App) applyWarnLadder(ctx context.Context, env ingest.Envelope, verdict groups.ModerationVerdict, wiring *pendingWiring) bool {
	warnType := verdict.Reason
	if warnType == "" {
		return true
	}
	reply, _ := wiring.cmdDeps.Media.(dispatch.ReplyMessenger)
	max := groups.WarnCeiling(warnType)
	v, err := wiring.cmdDeps.DB.WarnUpsert(ctx, env.ChatJID, env.SenderJID, warnType, max, time.Now().UnixMilli())
	if err != nil {
		a.Logger.Warn("warn_ladder_failed", "err", err)
		return false
	}
	if v.Kick {
		transport := wiring.cmdDeps.GroupsTransport
		if transport == nil {
			a.Logger.Warn("moderation_missing_adapter")
			return false
		}
		if err := transport.GroupKick(ctx, env.ChatJID, env.SenderJID); err != nil {
			a.Logger.Warn("warn_kick_failed", "err", err.Error())
			return false
		}
		// Only claim the kick after it actually happened.
		if reply != nil {
			_ = reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID, groups.WarnKickText(warnType))
		}
		return true
	}
	if reply != nil {
		_ = reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			groups.WarnNoticeText(warnType, v.Count))
	}
	return true
}

// needsLiveGroupAdmin reports whether this frame's live admin flags could
// change the moderation outcome, so a frame no armed feature can act on pays no
// group-metadata round-trip:
//
//   - antidelete retention excludes group admins, so it always needs the
//     sender's live flag;
//   - otherwise the verdict is probed optimistically (sender not admin, bot
//     admin). Sender-admin only widens the bypass and bot-admin only disables
//     the delete/kick family, so an optimistic ActionNone stays None for every
//     real combination; anything else must fetch the real facts.
func needsLiveGroupAdmin(features store.GroupFeatures, env ingest.Envelope, gate groupGate) bool {
	return features.Antidelete || verdictNeedsAdmin(features, env, gate)
}

func verdictNeedsAdmin(features store.GroupFeatures, env ingest.Envelope, gate groupGate) bool {
	probe := gate
	probe.SenderIsAdmin = false
	probe.BotIsAdmin = true
	return EvaluateGroupFeatures(features, env, probe).Action != groups.ActionNone
}

// blacklistContains reports whether sender matches any stored blacklist entry.
// Identity uses the app's namespace-preserving comparison (sameJID): the device
// suffix is stripped and the server is part of the key, so a LID never matches
// a phone JID by shared digits. A migrated v1 entry that is a phone JID while
// the group is LID-addressed therefore does not match — a known limit.
func blacklistContains(list []string, sender string) bool {
	if sender == "" {
		return false
	}
	for _, e := range list {
		if sameJID(e, sender) {
			return true
		}
	}
	return false
}
