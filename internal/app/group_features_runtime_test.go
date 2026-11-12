// group_features_runtime_test.go — the pure ingest→groups bridge: media class
// mapping, bot-mention matching, and admin/owner bypass happening BEFORE any
// content check.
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

func TestMentionsBotCanonicalUser(t *testing.T) {
	env := ingest.Envelope{MentionedJIDs: []string{"628111111111@lid", "628222222222@s.whatsapp.net"}}
	if !mentionsBot(env, "628111111111@s.whatsapp.net") {
		t.Fatal("lid mention of the bot must match its phone JID")
	}
	if mentionsBot(env, "628999999999@s.whatsapp.net") {
		t.Fatal("unrelated JID must not match")
	}
	if mentionsBot(env, "") {
		t.Fatal("empty bot JID must not match")
	}
}

// TestEvaluateGroupFeaturesAdminBypass proves an admin/owner never triggers a
// feature, even for a toxic message with a media-block on.
func TestEvaluateGroupFeaturesAdminBypass(t *testing.T) {
	feats := store.GroupFeatures{Antitoxic: true, AntiIMG: true}
	env := ingest.Envelope{RawText: "dasar tolol", Media: ingest.MediaInfo{Kind: ingest.MediaImage}}
	if v := EvaluateGroupFeatures(feats, env, true, false, ""); v.Action != groups.ActionNone {
		t.Fatalf("admin should bypass, got %+v", v)
	}
	if v := EvaluateGroupFeatures(feats, env, false, true, ""); v.Action != groups.ActionNone {
		t.Fatalf("owner should bypass, got %+v", v)
	}
	if v := EvaluateGroupFeatures(feats, env, false, false, ""); v.Action != groups.ActionDelete {
		t.Fatalf("non-admin toxic+image should delete, got %+v", v)
	}
}

// TestEvaluateGroupFeaturesAntitagall proves the bot-mention mapping feeds
// antitagall and that a command is exempt (v1 excludes commands).
func TestEvaluateGroupFeaturesAntitagall(t *testing.T) {
	feats := store.GroupFeatures{Antitagall: true}
	env := ingest.Envelope{
		RawText:       "oi @bot",
		MentionedJIDs: []string{"628999999999@s.whatsapp.net"},
	}
	if v := EvaluateGroupFeatures(feats, env, false, false, "628999999999@s.whatsapp.net"); v.Reason != "antitagall" {
		t.Fatalf("antitagall not fired: %+v", v)
	}
	env.Command = "menu" // a command must not count
	if v := EvaluateGroupFeatures(feats, env, false, false, "628999999999@s.whatsapp.net"); v.Action != groups.ActionNone {
		t.Fatalf("command should be exempt from antitagall: %+v", v)
	}
}

// TestEvaluateGroupFeaturesOnlyAdminAndMute proves the two whole-group gates
// map to ActionIgnore (drop, never delete).
func TestEvaluateGroupFeaturesOnlyAdminAndMute(t *testing.T) {
	env := ingest.Envelope{RawText: "hai"}
	if v := EvaluateGroupFeatures(store.GroupFeatures{OnlyAdmin: true}, env, false, false, ""); v.Action != groups.ActionIgnore {
		t.Fatalf("onlyadmin non-admin = %+v, want ignore", v)
	}
	if v := EvaluateGroupFeatures(store.GroupFeatures{Mute: true}, env, false, false, ""); v.Action != groups.ActionIgnore {
		t.Fatalf("mute = %+v, want ignore", v)
	}
}
