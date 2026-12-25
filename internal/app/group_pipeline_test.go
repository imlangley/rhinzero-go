// group_pipeline_test.go — end-to-end regression for the group inbound pipeline
// through HandleInboundMessage: plain group frames reach moderation/AFK, the
// persisted GroupFeatures document (not just legacy scalars) drives enforcement,
// the v1 antitagall formula and the AFK tag counter/ban behave, and a duplicate
// redelivery never double-counts.
package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waCommon "go.mau.fi/whatsmeow/proto/waCommon"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// groupEvent builds a raw group text frame the whatsmeow loop would deliver.
func groupEvent(id, chat, sender, text string) *events.Message {
	chatJID, _ := types.ParseJID(chat)
	senderJID, _ := types.ParseJID(sender)
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID, IsGroup: true},
			ID:            id,
			PushName:      "member",
			Timestamp:     time.Unix(1700000000, 0),
		},
		Message: &waE2E.Message{Conversation: proto.String(text)},
	}
}

// groupMentionEvent builds a group frame with a real mention context so the
// envelope carries MentionedJIDs (antitagall / AFK tag paths).
func groupMentionEvent(id, chat, sender, text string, mentions []string) *events.Message {
	evt := groupEvent(id, chat, sender, text)
	evt.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String(text),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: mentions},
	}}
	return evt
}

// TestGroupModeratedFrameDoesNotAFKCount proves the AFK path runs ONLY when
// moderation takes no action: a frame that is both a feature violation (antilink
// delete) and an AFK tag must delete the message WITHOUT also bumping the tag
// counter or warning the sender.
func TestGroupModeratedFrameDoesNotAFKCount(t *testing.T) {
	a, fake := moderationTestApp(t)
	a.pending.dispatcher.Groups = fake
	ctx := context.Background()
	chat := "120363021212121218@g.us"
	tagger := "6281111111111@s.whatsapp.net"
	target := "6282222222222@s.whatsapp.net"
	if err := a.Store.UpsertGroupSettings(ctx, store.GroupSettings{GroupJID: chat, AntilinkMode: groups.AntilinkDelete}); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.SetAFK(ctx, target, "tidur", time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	// One frame: mentions the AFK target AND carries a prohibited link.
	got := a.HandleInboundMessage(ctx, groupMentionEvent("AFMD", chat, tagger, "@target https://chat.whatsapp.com/AbCdEfGhIjKlMnOpQrSt", []string{target}))
	if got != dispatch.ResultOK {
		t.Fatalf("moderated AFK frame = %v, want ResultOK", got)
	}
	if len(fake.revoked) != 1 {
		t.Fatalf("antilink delete must still revoke, got %v", fake.revoked)
	}
	for _, r := range fake.replies {
		if strings.Contains(strings.ToLower(r), "afk") {
			t.Fatalf("a moderated frame must NOT also AFK-count/warn, got %q", r)
		}
	}
}

// TestGroupIngressGuardBlocksModerationEffects proves a banned sender's ambient
// frame is dropped BEFORE moderation: no delete/kick, no AFK counter, no leaf
// capture, and the frame is journaled so a redelivery is a duplicate.
func TestGroupIngressGuardBlocksModerationEffects(t *testing.T) {
	a, fake := moderationTestApp(t)
	a.pending.dispatcher.Groups = fake
	ctx := context.Background()
	chat := "120363021212121219@g.us"
	sender := "6281111111111@s.whatsapp.net"
	if err := a.Store.UpsertGroupSettings(ctx, store.GroupSettings{GroupJID: chat, AntilinkMode: groups.AntilinkKick}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.ExtendBan(ctx, sender, time.Hour, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	evt := groupEvent("IGB1", chat, sender, "join https://example.com/page")
	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultOK {
		t.Fatalf("banned ambient frame = %v, want a policy drop (ResultOK)", got)
	}
	if len(fake.kicked) != 0 || len(fake.revoked) != 0 {
		t.Fatalf("banned sender must get no moderation effects, kicked=%v revoked=%v", fake.kicked, fake.revoked)
	}
	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultDuplicate {
		t.Fatalf("dropped frame redelivery = %v, want ResultDuplicate", got)
	}

	// A banned sender's COMMAND frame still reaches the dispatcher, which owns
	// the rejection (guard) and replies nothing.
	if got := a.HandleInboundMessage(ctx, groupEvent("IGB2", chat, sender, ".menu")); got != dispatch.ResultGuardRejected {
		t.Fatalf("banned command frame = %v, want ResultGuardRejected", got)
	}
	if len(fake.kicked) != 0 || len(fake.revoked) != 0 {
		t.Fatalf("banned command must get no moderation effects, kicked=%v revoked=%v", fake.kicked, fake.revoked)
	}
}

// TestGroupCommandBanSkipsModeration proves a command banned for the group is
// rejected by the dispatcher WITHOUT running moderation first: an armed antilink
// kick does not fire on a `.menu` frame the group has banned, and the dispatcher
// owns the guard rejection.
func TestGroupCommandBanSkipsModeration(t *testing.T) {
	a, fake := moderationTestApp(t)
	a.pending.dispatcher.Groups = fake
	fake.cmdBanned = true
	ctx := context.Background()
	chat := "120363021212121220@g.us"
	sender := "6281111111111@s.whatsapp.net"
	if err := a.Store.UpsertGroupSettings(ctx, store.GroupSettings{GroupJID: chat, AntilinkMode: groups.AntilinkKick}); err != nil {
		t.Fatal(err)
	}
	a.pending.dispatcher.Reply = &captureReply{}
	got := a.HandleInboundMessage(ctx, groupEvent("CB1", chat, sender, ".menu https://example.com/page"))
	if got != dispatch.ResultGuardRejected {
		t.Fatalf("banned command = %v, want ResultGuardRejected", got)
	}
	if len(fake.kicked) != 0 || len(fake.revoked) != 0 {
		t.Fatalf("a banned command must skip moderation effects, kicked=%v revoked=%v", fake.kicked, fake.revoked)
	}
}

// TestClassifyLaneBroadcastIsOrdinary proves the owner-category `broadcast`
// (`bc`) command is pinned to the ORDINARY lane even though its menu category is
// "owner": its handler runs a long INLINE batch, so control would be blocked for
// the whole batch. A synthetic registry is used because the broadcast family is
// wired into RegisterAll by the parent lane, not at this package's boot, so the
// pin must not depend on that registration.
func TestClassifyLaneBroadcastIsOrdinary(t *testing.T) {
	reg := dispatch.NewRegistry()
	noop := func(context.Context, *dispatch.CommandContext) error { return nil }
	if err := reg.Register(dispatch.RouteSpec{Name: "broadcast", Aliases: []string{"bc"}, Category: "owner", Handler: noop}); err != nil {
		t.Fatalf("register broadcast: %v", err)
	}
	r := reg.Freeze()
	for _, cmd := range []string{"broadcast", "bc"} {
		if got := classifyLane(r, ingest.Envelope{Command: cmd}, false); got != laneOrdinary {
			t.Errorf("classifyLane(%s) = %v, want laneOrdinary (long inline batch)", cmd, got)
		}
	}
}

// TestSameJIDFailsClosedAndPreservesNamespace proves the identity helper:
//   - a malformed input never matches (the discarded-error partial parse would
//     otherwise equate a malformed "…:a@s.whatsapp.net" with the valid
//     "…@s.whatsapp.net" — a fail-open impersonation hole);
//   - the same digits under different namespaces (@s.whatsapp.net PN vs @lid)
//     are NEVER the same identity (opaque LID);
//   - the device/agent suffix is stripped (ToNonAD), so AD forms of one JID match.
func TestSameJIDFailsClosedAndPreservesNamespace(t *testing.T) {
	base := "628123456789@s.whatsapp.net"
	if !sameJID(base, base) {
		t.Fatal("a JID must equal itself")
	}
	if !sameJID(base, "628123456789:5@s.whatsapp.net") {
		t.Fatal("the AD (device) suffix must be stripped before comparison")
	}
	if !sameJID(base, "628123456789.0:5@s.whatsapp.net") {
		t.Fatal("the agent+device suffix must be stripped before comparison")
	}
	// Namespace is part of the identity: identical digits, different server.
	if sameJID(base, "628123456789@lid") {
		t.Fatal("PN and LID with the same digits must NOT match (opaque LID)")
	}
	// Malformed inputs fail closed, and never match a valid JID with the same digits.
	for _, bad := range []string{
		"628123456789:a@s.whatsapp.net",     // non-numeric device
		"628123456789.0:5:9@s.whatsapp.net", // too many colons
		"628123456789.0.1@s.whatsapp.net",   // too many dots
	} {
		if sameJID(base, bad) {
			t.Fatalf("malformed %q must not match the valid JID", bad)
		}
		if sameJID(bad, bad) {
			t.Fatalf("two malformed copies of %q must not match (fail closed)", bad)
		}
	}
	if sameJID(base, "") || sameJID("", base) || sameJID("", "") {
		t.Fatal("an empty JID must never match")
	}
}

// TestGroupPlainMessageReachesModeration proves a prefix-less group frame with
// auto-AI OFF still runs moderation: an antilink delete revokes and the frame is
// consumed (ResultOK), and a redelivery is a duplicate (no second revoke).
func TestGroupPlainMessageReachesModeration(t *testing.T) {
	a, fake := moderationTestApp(t)
	a.pending.dispatcher.Groups = fake
	ctx := context.Background()
	chat := "120363021212121212@g.us"
	sender := "6281111111111@s.whatsapp.net"

	if err := a.Store.UpsertGroupSettings(ctx, store.GroupSettings{GroupJID: chat, AntilinkMode: groups.AntilinkKick}); err != nil {
		t.Fatal(err)
	}
	evt := groupEvent("GP1", chat, sender, "join https://chat.whatsapp.com/AbCdEfGhIjKlMnOpQrSt")
	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultOK {
		t.Fatalf("plain group antilink = %v, want ResultOK", got)
	}
	if len(fake.kicked) != 1 {
		t.Fatalf("antilink kick must fire on a plain group frame, got %v", fake.kicked)
	}
	// Redelivery: canonical dedupe stops a re-enforcement.
	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultDuplicate {
		t.Fatalf("group redelivery = %v, want ResultDuplicate", got)
	}
	if len(fake.kicked) != 1 {
		t.Fatalf("redelivery must not re-enforce, got %v", fake.kicked)
	}
}

// TestGroupMuteDropsWithoutCredit proves mute drops the frame silently with no
// enforcement and no dispatch (no credit spend).
func TestGroupMuteDropsWithoutCredit(t *testing.T) {
	a, fake := moderationTestApp(t)
	a.pending.dispatcher.Groups = fake
	ctx := context.Background()
	chat := "120363021212121213@g.us"
	sender := "6281111111111@s.whatsapp.net"
	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { f.Mute = true }); err != nil {
		t.Fatal(err)
	}
	got := a.HandleInboundMessage(ctx, groupEvent("GM1", chat, sender, "halo semua"))
	if got != dispatch.ResultOK {
		t.Fatalf("mute drop = %v, want ResultOK", got)
	}
	if len(fake.revoked) != 0 || len(fake.kicked) != 0 {
		t.Fatalf("mute must not delete/kick, revoked=%v kicked=%v", fake.revoked, fake.kicked)
	}
}

// TestGroupAdminBypass proves an admin's toxic message is not deleted even with
// antitoxic on (the admin flag comes from live metadata).
func TestGroupAdminBypass(t *testing.T) {
	a, fake := moderationTestApp(t)
	fake.userAdmin = true
	a.pending.dispatcher.Groups = fake
	ctx := context.Background()
	chat := "120363021212121214@g.us"
	sender := "6289999999999@s.whatsapp.net"
	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { f.Antitoxic = true }); err != nil {
		t.Fatal(err)
	}
	a.HandleInboundMessage(ctx, groupEvent("GA1", chat, sender, "dasar tolol"))
	if len(fake.revoked) != 0 {
		t.Fatalf("admin toxic must not be revoked, got %v", fake.revoked)
	}
}

// TestGroupAntitagallPipeline proves the v1 antitagall formula end-to-end: five
// mentions with no URL delete the message; four do not; a URL suppresses it.
func TestGroupAntitagallPipeline(t *testing.T) {
	a, fake := moderationTestApp(t)
	a.pending.dispatcher.Groups = fake
	ctx := context.Background()
	chat := "120363021212121215@g.us"
	sender := "6281111111111@s.whatsapp.net"
	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { f.Antitagall = true }); err != nil {
		t.Fatal(err)
	}
	five := []string{"1@s.whatsapp.net", "2@s.whatsapp.net", "3@s.whatsapp.net", "4@s.whatsapp.net", "5@s.whatsapp.net"}

	a.HandleInboundMessage(ctx, groupMentionEvent("AT1", chat, sender, "@1 @2 @3 @4", five[:4]))
	if len(fake.revoked) != 0 {
		t.Fatalf("4 mentions must not fire antitagall, got %v", fake.revoked)
	}
	a.HandleInboundMessage(ctx, groupMentionEvent("AT2", chat, sender, "@1 @2 @3 @4 @5", five))
	if len(fake.revoked) != 1 {
		t.Fatalf("5 mentions must fire antitagall, got %v", fake.revoked)
	}
	a.HandleInboundMessage(ctx, groupMentionEvent("AT3", chat, sender, "@1 @2 @3 @4 @5 https://x.com", five))
	if len(fake.revoked) != 1 {
		t.Fatalf("a URL must suppress antitagall, got %v", fake.revoked)
	}
}

func TestGroupAntitagallAdminBypassUsesMetadata(t *testing.T) {
	a, fake := moderationTestApp(t)
	fake.userAdmin = true
	a.pending.dispatcher.Groups = fake
	chat := "120363021212121231@g.us"
	if err := a.Store.SetGroupFeature(context.Background(), chat, func(f *store.GroupFeatures) { f.Antitagall = true }); err != nil {
		t.Fatal(err)
	}
	five := []string{"1@s.whatsapp.net", "2@s.whatsapp.net", "3@s.whatsapp.net", "4@s.whatsapp.net", "5@s.whatsapp.net"}
	a.HandleInboundMessage(context.Background(), groupMentionEvent("ATA", chat, "6281111111111@s.whatsapp.net", "@1 @2 @3 @4 @5", five))
	if len(fake.revoked) != 0 {
		t.Fatalf("admin antitagall should bypass, revoked=%v", fake.revoked)
	}
}

// TestGroupAFKReturnAndTagBan proves v1's AFK handling end-to-end: a returning
// sender gets the afkBack notice, tagging an AFK member warns with a counter,
// and the 10th tag bans the tagger 1 day.
func TestGroupAFKReturnAndTagBan(t *testing.T) {
	a, fake := moderationTestApp(t)
	a.pending.dispatcher.Groups = fake
	ctx := context.Background()
	chat := "120363021212121216@g.us"
	tagger := "6281111111111@s.whatsapp.net"
	target := "6282222222222@s.whatsapp.net"

	// Tagging a member who is NOT afk: nothing.
	a.HandleInboundMessage(ctx, groupMentionEvent("AF0", chat, tagger, "@target", []string{target}))
	if len(fake.replies) != 0 {
		t.Fatalf("tagging a non-AFK member must be silent, got %v", fake.replies)
	}

	now := time.Now().UnixMilli()
	if err := a.Store.SetAFK(ctx, target, "tidur", now); err != nil {
		t.Fatal(err)
	}
	// Nine tags: each warns with an incrementing counter, no ban yet.
	for i := 0; i < groups.AFKTagLimit-1; i++ {
		a.HandleInboundMessage(ctx, groupMentionEvent("AFT"+string(rune('a'+i)), chat, tagger, "@target "+string(rune('a'+i)), []string{target}))
	}
	if banned, err := a.Store.UserBanned(ctx, tagger, now); err != nil {
		t.Fatalf("UserBanned: %v", err)
	} else if banned {
		t.Fatal("tagger must not be banned before the ceiling")
	}
	// 10th tag: ban + DM.
	a.HandleInboundMessage(ctx, groupMentionEvent("AFTz", chat, tagger, "@target z", []string{target}))
	if banned, err := a.Store.UserBanned(ctx, tagger, now); err != nil {
		t.Fatalf("UserBanned: %v", err)
	} else if !banned {
		t.Fatal("10th tag must ban the tagger")
	}

	// AFK return: the target speaks and gets the afkBack notice + state cleared.
	before := len(fake.replies)
	a.HandleInboundMessage(ctx, groupEvent("AFBK", chat, target, "udah balik"))
	if len(fake.replies) != before+1 {
		t.Fatalf("AFK return must produce one notice, got %v", fake.replies[before:])
	}
	if _, away, _ := a.Store.GetAFK(ctx, target); away {
		t.Fatal("AFK state must be cleared after speaking")
	}
}

// TestGroupAFKOwnerReturnClears proves an owner's AFK ends when they speak, like
// anyone else's: it once stayed on for days and kept warning people who replied.
func TestGroupAFKOwnerReturnClears(t *testing.T) {
	a, fake := moderationTestApp(t)
	a.pending.dispatcher.Groups = fake
	ctx := context.Background()
	chat := "120363021212121219@g.us"
	owner := "6283333333333@s.whatsapp.net"
	away := "6284444444444@s.whatsapp.net"
	a.ownerCheck = func(jid, _ string) bool { return jid == owner }
	for _, jid := range []string{owner, away} {
		if err := a.Store.SetAFK(ctx, jid, "tidur", time.Now().UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}

	// Replying to an AFK member still never counts against the owner, and it
	// ends the owner's own AFK.
	a.HandleInboundMessage(ctx, groupMentionEvent("AFO1", chat, owner, "@away", []string{away}))
	if _, still, err := a.Store.GetAFK(ctx, owner); err != nil || still {
		t.Fatalf("owner still AFK after speaking: %v, err %v", still, err)
	}
	if len(fake.replies) != 1 || !strings.Contains(fake.replies[0], "balik lagi") {
		t.Fatalf("want one return notice, got %v", fake.replies)
	}
	// Tagging the owner afterwards is silent.
	a.HandleInboundMessage(ctx, groupMentionEvent("AFO2", chat, "6281111111111@s.whatsapp.net", "@owner", []string{owner}))
	if len(fake.replies) != 1 {
		t.Fatalf("tagging a returned owner must be silent, got %v", fake.replies)
	}
}

// TestGroupDuplicateAFKTagCountsOnce proves canonical dedupe stops a redelivered
// AFK tag from double-counting (the frame is journaled as handled).
func TestGroupDuplicateAFKTagCountsOnce(t *testing.T) {
	a, fake := moderationTestApp(t)
	ctx := context.Background()
	chat := "120363021212121217@g.us"
	tagger := "6281111111111@s.whatsapp.net"
	target := "6282222222222@s.whatsapp.net"
	if err := a.Store.SetAFK(ctx, target, "tidur", time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	evt := groupMentionEvent("AFKD", chat, tagger, "@target", []string{target})
	a.HandleInboundMessage(ctx, evt)
	first := len(fake.replies)
	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultDuplicate {
		t.Fatalf("AFK tag redelivery = %v, want ResultDuplicate", got)
	}
	if len(fake.replies) != first {
		t.Fatalf("redelivered AFK tag must not reply again, got %v", fake.replies[first:])
	}
}

// TestRouteAutoDownload proves v1's autodownload routing: a supported platform
// link becomes its download command; custom-only/unknown links are skipped; and
// no route happens when `.autodownload` is off.
func TestRouteAutoDownload(t *testing.T) {
	a, _ := moderationTestApp(t)
	ctx := context.Background()
	chat := "120363021212121230@g.us"
	sender := "6281111111111@s.whatsapp.net"

	// Off by default: no route.
	env := ingest.Envelope{ChatJID: chat, SenderJID: sender, IsGroup: true, RawText: "https://youtu.be/x", URLs: []string{"https://youtu.be/x"}}
	if _, ok := a.routeAutoFeature(ctx, env); ok {
		t.Fatal("autodownload off must not route")
	}
	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { f.AutoDownload = true }); err != nil {
		t.Fatal(err)
	}
	got, ok := a.routeAutoFeature(ctx, env)
	if !ok || got.Command != "yt" || got.RawArgs != "https://youtu.be/x" {
		t.Fatalf("youtube route = (%+v, %v), want command yt", got.Command, ok)
	}
	// A custom-only platform must be skipped even when autodownload is on.
	env.URLs = []string{"https://open.spotify.com/track/1"}
	if _, ok := a.routeAutoFeature(ctx, env); ok {
		t.Fatal("spotify (custom-only) must not route")
	}
}

// TestRouteAutoSticker proves v1's autosticker routing: an image/video frame
// becomes `.s` when on; a sticker/text frame never routes.
func TestRouteAutoSticker(t *testing.T) {
	a, _ := moderationTestApp(t)
	ctx := context.Background()
	chat := "120363021212121231@g.us"
	sender := "6281111111111@s.whatsapp.net"
	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { f.AutoSticker = true }); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []ingest.MediaKind{ingest.MediaImage, ingest.MediaVideo} {
		env := ingest.Envelope{ChatJID: chat, SenderJID: sender, IsGroup: true, Media: ingest.MediaInfo{Kind: kind}}
		got, ok := a.routeAutoFeature(ctx, env)
		if !ok || got.Command != "s" {
			t.Fatalf("media %v route = (%q, %v), want command s", kind, got.Command, ok)
		}
	}
	// A sticker is already a sticker; a text frame is not media.
	for _, kind := range []ingest.MediaKind{ingest.MediaSticker, ingest.MediaNone} {
		env := ingest.Envelope{ChatJID: chat, SenderJID: sender, IsGroup: true, Media: ingest.MediaInfo{Kind: kind}}
		if _, ok := a.routeAutoFeature(ctx, env); ok {
			t.Fatalf("media %v must not route to autosticker", kind)
		}
	}
}

// groupStatusMentionEvent builds a raw group status ("status mention") frame.
func groupStatusMentionEvent(id, chat, sender, text string) *events.Message {
	evt := groupEvent(id, chat, sender, text)
	evt.Message = &waE2E.Message{
		GroupStatusMentionMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{Conversation: proto.String(text)},
		},
	}
	return evt
}

// TestGroupAntitagswPipeline proves the status-mention guard end-to-end: with
// antitagsw on and the bot an admin, a status mention from a member is deleted;
// an ordinary message is not.
func TestGroupAntitagswPipeline(t *testing.T) {
	a, fake := moderationTestApp(t)
	a.pending.dispatcher.Groups = fake
	ctx := context.Background()
	chat := "120363021212121232@g.us"
	sender := "6281111111111@s.whatsapp.net"
	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { f.Antitagsw = true }); err != nil {
		t.Fatal(err)
	}
	if got := a.HandleInboundMessage(ctx, groupStatusMentionEvent("SW1", chat, sender, "liat status gua")); got != dispatch.ResultOK {
		t.Fatalf("antitagsw status mention = %v, want ResultOK", got)
	}
	if len(fake.revoked) != 1 {
		t.Fatalf("antitagsw must delete the status mention, got %v", fake.revoked)
	}
	// An ordinary message is not a status mention.
	a.HandleInboundMessage(ctx, groupEvent("SW2", chat, sender, "halo biasa"))
	if len(fake.revoked) != 1 {
		t.Fatalf("ordinary message must not be deleted by antitagsw, got %v", fake.revoked)
	}
}

// TestGroupAutoAIGate proves the group auto-AI gate: with the global group flag
// off (default) and no per-group toggle a plain group frame is never routed to
// the AI; an explicit `.on ai_interactive` plus a nickname-prefix trigger routes
// it (offline provider ⇒ refund path, no panic).
func TestGroupAutoAIGate(t *testing.T) {
	a, _ := e2eApp(t)
	// Headless Boot does not attach the WA runtime, so seed the bot JID the
	// production attach would set (mention/reply triggers compare against it).
	a.pending.cmdDeps.BotJID = a.Env.WAPhoneNumber + "@s.whatsapp.net"
	ctx := context.Background()
	chat := "120363021212121218@g.us"
	sender := "6281111111111@s.whatsapp.net"

	// Global off, per-group unset: no trigger, no route.
	if a.ResolveAutoAI(ctx, ingest.Envelope{ChatJID: chat, SenderJID: sender, IsGroup: true, RawText: "rhin halo"}) {
		t.Fatal("group auto-AI must be off by default")
	}
	// Per-group toggle ON but no trigger: still no route (no ghost).
	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { b := true; f.AIInteractive = &b }); err != nil {
		t.Fatal(err)
	}
	if a.ResolveAutoAI(ctx, ingest.Envelope{ChatJID: chat, SenderJID: sender, IsGroup: true, RawText: "halo biasa"}) {
		t.Fatal("an untriggered group frame must not route to AI")
	}
	// Trigger: the bot's nickname prefix now routes it.
	if !a.ResolveAutoAI(ctx, ingest.Envelope{ChatJID: chat, SenderJID: sender, IsGroup: true, RawText: "rhin halo"}) {
		t.Fatal("nickname prefix must trigger group auto-AI when the group toggle is on")
	}

	// A mention of the bot also triggers.
	if !a.ResolveAutoAI(ctx, ingest.Envelope{
		ChatJID: chat, SenderJID: sender, IsGroup: true, RawText: "hey bot",
		MentionedJIDs: []string{a.pending.cmdDeps.BotJID},
	}) {
		t.Fatal("a bot mention must trigger group auto-AI")
	}
}

// TestPrivateAutoAIOverride proves the per-user private gate: an explicit
// `.on/.off ai` in the sender's profile overrides the global
// cfg.AIInteractive.Private default, unset inherits it, users are independent,
// and a LID-only sender (no trusted PN) inherits the global default.
func TestPrivateAutoAIOverride(t *testing.T) {
	a, _ := e2eApp(t)
	ctx := context.Background()
	const alice = "6281" + "1111" + "1111@s.whatsapp.net"
	const bob = "6282" + "2222" + "2222@s.whatsapp.net"
	dm := func(sender, text string) ingest.Envelope {
		return ingest.Envelope{ChatJID: sender, SenderJID: sender, RawText: text}
	}

	// Global default is OFF and nobody has an override: no route.
	if a.ResolveAutoAI(ctx, dm(alice, "halo")) {
		t.Fatal("private auto-AI must be off by default")
	}
	// Alice opts in: only alice routes.
	if err := a.Store.SetAIInteractiveOverride(ctx, alice, true); err != nil {
		t.Fatal(err)
	}
	if !a.ResolveAutoAI(ctx, dm(alice, "halo")) {
		t.Fatal("alice's explicit .on ai must route her DM")
	}
	if a.ResolveAutoAI(ctx, dm(bob, "halo")) {
		t.Fatal("bob must not inherit alice's override")
	}
	// Explicit off beats a global ON.
	if err := a.ConfigMgr.Update(func(c *config.FileConfig) error {
		c.Cfg.AIInteractive.Private = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !a.ResolveAutoAI(ctx, dm(bob, "halo")) {
		t.Fatal("unset user must inherit global ON")
	}
	if err := a.Store.SetAIInteractiveOverride(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	if a.ResolveAutoAI(ctx, dm(alice, "halo")) {
		t.Fatal("explicit .off ai must override global ON")
	}
	// LID-only sender has no trusted PN key: inherits global, never digit-matched.
	if !a.ResolveAutoAI(ctx, ingest.Envelope{ChatJID: "123@lid", SenderJID: "999@lid", RawText: "halo"}) {
		t.Fatal("LID-only sender must inherit the global default (ON)")
	}
}

// TestAutoAIPropagatesCancelledContext proves the request-path store reads
// honor the caller context instead of context.Background().
func TestAutoAIPropagatesCancelledContext(t *testing.T) {
	a, _ := e2eApp(t)
	ctx := context.Background()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	const alice = "6281" + "1111" + "1111@s.whatsapp.net"
	dm := ingest.Envelope{ChatJID: alice, SenderJID: alice, RawText: "halo"}
	if err := a.Store.SetAIInteractiveOverride(ctx, alice, true); err != nil {
		t.Fatal(err)
	}
	if !a.ResolveAutoAI(ctx, dm) {
		t.Fatal("override should route with a live context")
	}
	if a.ResolveAutoAI(cancelled, dm) {
		t.Fatal("cancelled context was not propagated to the override read")
	}
	group := "120363021212121299@g.us"
	if err := a.Store.SetGroupFeature(ctx, group, func(f *store.GroupFeatures) { b := true; f.AIInteractive = &b }); err != nil {
		t.Fatal(err)
	}
	groupEnv := ingest.Envelope{ChatJID: group, SenderJID: alice, IsGroup: true, RawText: "rhin halo"}
	if !a.ResolveAutoAI(ctx, groupEnv) {
		t.Fatal("group toggle should route with a live context")
	}
	if a.ResolveAutoAI(cancelled, groupEnv) {
		t.Fatal("cancelled context was not propagated to the group features read")
	}
}

// ── antidelete (v1 utils.js:610-616 / interactive.js:1004-1052) ──────────────

// groupRevokeEvent builds a raw group protocol REVOKE frame for targetID.
func groupRevokeEvent(id, chat, sender, targetID string) *events.Message {
	evt := groupEvent(id, chat, sender, "")
	evt.Message = &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_REVOKE.Enum(),
		Key:  &waCommon.MessageKey{ID: proto.String(targetID), RemoteJID: proto.String(chat), FromMe: proto.Bool(false)},
	}}
	return evt
}

// TestGroupAntideleteCaptureAndRevoke proves the end-to-end slice: while the
// toggle is ON a member's message is retained in RAM, then a member's revoke of
// it resurrects the retained leaf (notice + forwarded content). A replayed revoke
// of the same id resurrects nothing again (one-shot take).
func TestGroupAntideleteCaptureAndRevoke(t *testing.T) {
	a, fake := moderationTestApp(t)
	a.pending.dispatcher.Reply = fake
	ctx := context.Background()
	chat := "120363021212121241@g.us"
	sender := "6281111111111@s.whatsapp.net"
	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { f.Antidelete = true }); err != nil {
		t.Fatal(err)
	}
	// Retain one member message.
	if got := a.HandleInboundMessage(ctx, groupEvent("AD1", chat, sender, "rahasia")); got != dispatch.ResultOK {
		t.Fatalf("capture frame = %v, want ResultOK", got)
	}
	if !a.pending.antidelete.has(chat, "AD1") {
		t.Fatal("antidelete ON must retain the member message")
	}
	// Another member revokes it: notice + resurrected content.
	if got := a.HandleInboundMessage(ctx, groupRevokeEvent("RV1", chat, "6282222222222@s.whatsapp.net", "AD1")); got != dispatch.ResultOK {
		t.Fatalf("revoke frame = %v, want ResultOK", got)
	}
	if len(fake.sent) != 2 {
		t.Fatalf("resurrection = %d sends, want notice + resurrected", len(fake.sent))
	}
	if got := fake.sent[1].GetConversation(); got != "rahasia" {
		t.Fatalf("resurrected text = %q, want the retained leaf", got)
	}
	// One-shot take: a second revoke of the same id resurrects nothing.
	fake.sent = nil
	a.HandleInboundMessage(ctx, groupRevokeEvent("RV2", chat, "6282222222222@s.whatsapp.net", "AD1"))
	if len(fake.sent) != 0 {
		t.Fatalf("replayed revoke must not resurrect again, got %d", len(fake.sent))
	}
}

// TestGroupAntideleteRefusesViewOnce proves the privacy gate end-to-end: a
// view-once member message is NEVER retained, so a later revoke resurrects nothing.
func TestGroupAntideleteRefusesViewOnce(t *testing.T) {
	a, fake := moderationTestApp(t)
	a.pending.dispatcher.Reply = fake
	ctx := context.Background()
	chat := "120363021212121242@g.us"
	sender := "6281111111111@s.whatsapp.net"
	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { f.Antidelete = true }); err != nil {
		t.Fatal(err)
	}
	vo := groupEvent("VO1", chat, sender, "")
	vo.Message = viewOnce(&waE2E.Message{Conversation: proto.String("sekali lihat")})
	vo.IsViewOnce = true
	if got := a.HandleInboundMessage(ctx, vo); got != dispatch.ResultOK {
		t.Fatalf("view-once frame = %v, want ResultOK", got)
	}
	if a.pending.antidelete.has(chat, "VO1") {
		t.Fatal("a view-once frame must never be retained")
	}
	fake.sent = nil
	a.HandleInboundMessage(ctx, groupRevokeEvent("RV3", chat, "6282222222222@s.whatsapp.net", "VO1"))
	if len(fake.sent) != 0 {
		t.Fatalf("view-once must never be resurrected, got %d sends", len(fake.sent))
	}
}

// TestGroupAntideleteSkipsProtectedProvenance proves owner/admin/bot frames are
// never retained (v1 !is.owner && !is.groupAdmins && !is.bot).
func TestGroupAntideleteSkipsProtectedProvenance(t *testing.T) {
	a, fake := moderationTestApp(t)
	a.pending.dispatcher.Reply = fake
	ctx := context.Background()
	chat := "120363021212121243@g.us"
	sender := "6281111111111@s.whatsapp.net"
	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { f.Antidelete = true }); err != nil {
		t.Fatal(err)
	}
	// An admin's message is not retained.
	fake.userAdmin = true
	a.HandleInboundMessage(ctx, groupEvent("AD2", chat, sender, "rahasia"))
	if a.pending.antidelete.has(chat, "AD2") {
		t.Fatal("an admin frame must not be retained")
	}
	// The bot's own frame is not retained.
	fake.userAdmin = false
	a.pending.cmdDeps.BotJID = sender
	a.HandleInboundMessage(ctx, groupEvent("AD3", chat, sender, "rahasia"))
	if a.pending.antidelete.has(chat, "AD3") {
		t.Fatal("a bot frame must not be retained")
	}
}

// TestGroupAntideleteAdminRevokeIgnored proves an admin (or owner) revoking a
// member's message does NOT resurrect it, and an unknown target id is ignored.
func TestGroupAntideleteAdminRevokeIgnored(t *testing.T) {
	a, fake := moderationTestApp(t)
	a.pending.dispatcher.Reply = fake
	ctx := context.Background()
	chat := "120363021212121244@g.us"
	sender := "6281111111111@s.whatsapp.net"
	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { f.Antidelete = true }); err != nil {
		t.Fatal(err)
	}
	a.HandleInboundMessage(ctx, groupEvent("AD4", chat, sender, "rahasia"))
	if !a.pending.antidelete.has(chat, "AD4") {
		t.Fatal("member message should be retained")
	}
	// An admin revokes it: no resurrection.
	fake.userAdmin = true
	fake.sent = nil
	a.HandleInboundMessage(ctx, groupRevokeEvent("RV4", chat, "6282222222222@s.whatsapp.net", "AD4"))
	if len(fake.sent) != 0 {
		t.Fatalf("admin revoke must be ignored, got %d sends", len(fake.sent))
	}
	// Unknown target id: never fabricated.
	fake.userAdmin = false
	a.pending.antidelete.has(chat, "AD4") // still retained
	fake.sent = nil
	a.HandleInboundMessage(ctx, groupRevokeEvent("RV5", chat, "6282222222222@s.whatsapp.net", "AD-unknown"))
	if len(fake.sent) != 0 {
		t.Fatalf("unknown target must be ignored, got %d sends", len(fake.sent))
	}
}

// TestGroupAntideleteOffClearsCache proves the toggle OFF clears the retained
// history (cache only while ON, never an archive).
func TestGroupAntideleteOffClearsCache(t *testing.T) {
	a, fake := moderationTestApp(t)
	a.pending.dispatcher.Reply = fake
	ctx := context.Background()
	chat := "120363021212121245@g.us"
	sender := "6281111111111@s.whatsapp.net"
	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { f.Antidelete = true }); err != nil {
		t.Fatal(err)
	}
	a.HandleInboundMessage(ctx, groupEvent("AD5", chat, sender, "rahasia"))
	if !a.pending.antidelete.has(chat, "AD5") {
		t.Fatal("should be retained while ON")
	}
	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { f.Antidelete = false }); err != nil {
		t.Fatal(err)
	}
	// The next group frame observes OFF and clears that chat's history.
	a.HandleInboundMessage(ctx, groupEvent("AD6", chat, sender, "lain"))
	if a.pending.antidelete.has(chat, "AD5") {
		t.Fatal("toggle OFF must clear the retained history")
	}
	// And the revoke no longer resurrects.
	fake.sent = nil
	a.HandleInboundMessage(ctx, groupRevokeEvent("RV6", chat, "6282222222222@s.whatsapp.net", "AD5"))
	if len(fake.sent) != 0 {
		t.Fatalf("OFF must not resurrect, got %d sends", len(fake.sent))
	}
}

// has reports whether (chat, msgID) is currently retained. Test/diagnostic only.
func (c *antideleteCache) has(chat, msgID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := c.chats[chat]
	if ch == nil {
		return false
	}
	_, ok := ch.index[msgID]
	return ok
}
