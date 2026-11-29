// group_features_runtime_test.go — the pure ingest->groups bridge: media class
// mapping, bot-mention matching (namespace-safe), and admin/owner bypass
// happening BEFORE any content check.
package app

import (
	"testing"

	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestMediaClassOf(t *testing.T) {
	cases := map[ingest.MediaKind]groups.MediaClass{
		ingest.MediaImage:           groups.MediaImage,
		ingest.MediaVideo:           groups.MediaVideo,
		ingest.MediaGif:             groups.MediaVideo,
		ingest.MediaSticker:         groups.MediaSticker,
		ingest.MediaAnimatedSticker: groups.MediaSticker,
		ingest.MediaVoiceNote:       groups.MediaVoice,
		ingest.MediaAudio:           groups.MediaAudio,
		ingest.MediaDocument:        groups.MediaDoc,
		ingest.MediaContact:         groups.MediaNone,
		ingest.MediaLocation:        groups.MediaNone,
		ingest.MediaNone:            groups.MediaNone,
	}
	for in, want := range cases {
		if got := mediaClassOf(in); got != want {
			t.Errorf("mediaClassOf(%v) = %q, want %q", in, got, want)
		}
	}
}

// TestMentionsBotNamespaceSafe proves mention matching is namespace-preserving:
// a phone JID and a LID with the same digits are different identities and must
// never be treated as the same bot (LIDs are opaque; only a verified mapping
// could relate them, which this bridge is never given).
func TestMentionsBotNamespaceSafe(t *testing.T) {
	const botPN = "628111111111@s.whatsapp.net"
	const botLID = "30168034869324@lid"

	// Same phone JID matches; a device suffix does not change identity.
	if !mentionsBot(ingest.Envelope{MentionedJIDs: []string{botPN}}, botPN) {
		t.Fatal("same phone JID must match")
	}
	if !mentionsBot(ingest.Envelope{MentionedJIDs: []string{"628111111111:14@s.whatsapp.net"}}, botPN) {
		t.Fatal("device-suffixed phone JID must still match its canonical form")
	}
	// Same LID matches the LID bot.
	if !mentionsBot(ingest.Envelope{MentionedJIDs: []string{botLID}}, botLID) {
		t.Fatal("same LID must match")
	}

	// The spoof: identical digits across namespaces must NOT match, both ways.
	if mentionsBot(ingest.Envelope{MentionedJIDs: []string{"628111111111@lid"}}, botPN) {
		t.Fatal("a LID with the phone's digits must not match the phone bot")
	}
	if mentionsBot(ingest.Envelope{MentionedJIDs: []string{botPN}}, botLID) {
		t.Fatal("a phone JID must not match a LID bot")
	}

	// Different identity in the same namespace does not match.
	if mentionsBot(ingest.Envelope{MentionedJIDs: []string{"628999999999@s.whatsapp.net"}}, botPN) {
		t.Fatal("an unrelated phone JID must not match")
	}
	if mentionsBot(ingest.Envelope{MentionedJIDs: []string{"30168034869999@lid"}}, botLID) {
		t.Fatal("an unrelated LID must not match")
	}

	// Malformed / empty / non-personal mentions never match.
	for _, bad := range []string{"", "628111111111", "not-a-jid", "123456789@g.us", "123@broadcast", "@s.whatsapp.net"} {
		if mentionsBot(ingest.Envelope{MentionedJIDs: []string{bad}}, botPN) {
			t.Fatalf("malformed/non-personal mention %q must not match", bad)
		}
	}
	// An empty bot JID can never be matched.
	if mentionsBot(ingest.Envelope{MentionedJIDs: []string{botPN}}, "") {
		t.Fatal("empty bot JID must not match")
	}
}

// TestGroupAITriggeredBotLID proves the LID half of the group trigger: an
// LID-addressed group mentions/replies to the bot's own LID, while a foreign
// LID that merely shares the PN digits never matches (opaque namespace).
func TestGroupAITriggeredBotLID(t *testing.T) {
	const botPN = "628111111111@s.whatsapp.net"
	const botLID = "30168034869324@lid"

	if !groupAITriggered(ingest.Envelope{MentionedJIDs: []string{botLID}}, "rhin", botPN, botLID) {
		t.Fatal("mention of the bot LID must trigger")
	}
	if groupAITriggered(ingest.Envelope{MentionedJIDs: []string{"628111111111@lid"}}, "rhin", botPN, botLID) {
		t.Fatal("a LID with the PN's digits must not trigger")
	}
	// PN-only behavior is unchanged when no LID is known.
	if !groupAITriggered(ingest.Envelope{MentionedJIDs: []string{botPN}}, "rhin", botPN, "") {
		t.Fatal("PN mention must still trigger without a LID")
	}
	// Reply to the bot's LID-addressed message.
	env := ingest.Envelope{Quoted: &ingest.QuotedMessage{Participant: botLID}}
	if !groupAITriggered(env, "rhin", botPN, botLID) {
		t.Fatal("reply to the bot LID must trigger")
	}
	env.Quoted = &ingest.QuotedMessage{Participant: "628111111111@lid"}
	if groupAITriggered(env, "rhin", botPN, botLID) {
		t.Fatal("reply to a foreign LID with the PN's digits must not trigger")
	}
}

// TestEvaluateGroupFeaturesAdminBypass proves an admin/owner never triggers a
// feature, even for a toxic message with a media-block on.
func TestEvaluateGroupFeaturesAdminBypass(t *testing.T) {
	feats := store.GroupFeatures{Antitoxic: true, AntiIMG: true}
	env := ingest.Envelope{RawText: "dasar tolol", Media: ingest.MediaInfo{Kind: ingest.MediaImage}}
	if v := EvaluateGroupFeatures(feats, env, groupGate{BotIsAdmin: true, SenderIsAdmin: true}); v.Action != groups.ActionNone {
		t.Fatalf("admin should bypass, got %+v", v)
	}
	if v := EvaluateGroupFeatures(feats, env, groupGate{BotIsAdmin: true, SenderIsOwner: true}); v.Action != groups.ActionNone {
		t.Fatalf("owner should bypass, got %+v", v)
	}
	if v := EvaluateGroupFeatures(feats, env, groupGate{BotIsAdmin: true}); v.Action != groups.ActionDelete {
		t.Fatalf("non-admin toxic+image should delete, got %+v", v)
	}
	// Fail closed: without bot-admin metadata the delete family does not fire.
	if v := EvaluateGroupFeatures(feats, env, groupGate{}); v.Action != groups.ActionNone {
		t.Fatalf("non-bot-admin must not enforce, got %+v", v)
	}
}

// TestEvaluateGroupFeaturesAntitagall proves the v1 antitagall mapping: it fires
// on >=5 mentions with no URL (utils.js:590-595), NOT on a single bot mention,
// and does not exempt commands.
func TestEvaluateGroupFeaturesAntitagall(t *testing.T) {
	feats := store.GroupFeatures{Antitagall: true}
	five := []string{"a@s.whatsapp.net", "b@s.whatsapp.net", "c@s.whatsapp.net", "d@s.whatsapp.net", "e@s.whatsapp.net"}
	env := ingest.Envelope{RawText: "@a @b @c @d @e", MentionedJIDs: five}
	if v := EvaluateGroupFeatures(feats, env, groupGate{}); v.Reason != "antitagall" {
		t.Fatalf("antitagall not fired: %+v", v)
	}
	// A single mention (even the bot) must NOT fire.
	if v := EvaluateGroupFeatures(feats, ingest.Envelope{RawText: "oi @bot", MentionedJIDs: []string{"628999999999@s.whatsapp.net"}}, groupGate{}); v.Action != groups.ActionNone {
		t.Fatalf("single mention must not fire antitagall: %+v", v)
	}
	// A command is NOT exempt (v1 has no command carve-out).
	env.Command = "menu"
	if v := EvaluateGroupFeatures(feats, env, groupGate{}); v.Reason != "antitagall" {
		t.Fatalf("a command must not be exempt from antitagall: %+v", v)
	}
	// A URL in the message suppresses antitagall (v1 `url.length < 1`).
	env.Command = ""
	env.URLs = []string{"https://x.com"}
	if v := EvaluateGroupFeatures(feats, env, groupGate{}); v.Action != groups.ActionNone {
		t.Fatalf("a URL must suppress antitagall: %+v", v)
	}
}

// TestEvaluateGroupFeaturesOnlyAdminAndMute proves the two whole-group gates
// map to ActionIgnore (drop, never delete), but a firing antitagall takes
// precedence over mute (v1 client.js:332 `except`).
func TestEvaluateGroupFeaturesOnlyAdminAndMute(t *testing.T) {
	env := ingest.Envelope{RawText: "hai"}
	if v := EvaluateGroupFeatures(store.GroupFeatures{OnlyAdmin: true}, env, groupGate{}); v.Action != groups.ActionIgnore {
		t.Fatalf("onlyadmin non-admin = %+v, want ignore", v)
	}
	if v := EvaluateGroupFeatures(store.GroupFeatures{Mute: true}, env, groupGate{}); v.Action != groups.ActionIgnore {
		t.Fatalf("mute = %+v, want ignore", v)
	}
	five := []string{"a@s.whatsapp.net", "b@s.whatsapp.net", "c@s.whatsapp.net", "d@s.whatsapp.net", "e@s.whatsapp.net"}
	both := store.GroupFeatures{Mute: true, Antitagall: true}
	if v := EvaluateGroupFeatures(both, ingest.Envelope{RawText: "@a @b @c @d @e", MentionedJIDs: five}, groupGate{}); v.Reason != "antitagall" {
		t.Fatalf("antitagall must beat mute: %+v", v)
	}
}
