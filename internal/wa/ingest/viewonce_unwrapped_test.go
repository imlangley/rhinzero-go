package ingest

import (
	"testing"
	"time"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestNormalizeDirectViewOnceLeaves(t *testing.T) {
	for name, leaf := range map[string]*waE2E.Message{
		"image": {ImageMessage: &waE2E.ImageMessage{ViewOnce: proto.Bool(true)}},
		"video": {VideoMessage: &waE2E.VideoMessage{ViewOnce: proto.Bool(true)}},
		"ptv":   {PtvMessage: &waE2E.VideoMessage{ViewOnce: proto.Bool(true)}},
		"audio": {AudioMessage: &waE2E.AudioMessage{ViewOnce: proto.Bool(true)}},
	} {
		t.Run(name, func(t *testing.T) {
			env, decision, reason := Normalize(unwrappedEvent(userJID("628123456789"),
				userJID("628111111111"), leaf, nil, false, false), defaultOpts)
			if decision != DecisionNext || !env.IsViewOnce || !ChainPrivacyFlags(leaf).ViewOnce {
				t.Fatalf("decision=%v reason=%q viewOnce=%v, want private media", decision, reason, env.IsViewOnce)
			}
			if !HasPrivateWrapper(leaf) || !HasPrivateWrapper(&waE2E.Message{
				ExtendedTextMessage: &waE2E.ExtendedTextMessage{ContextInfo: &waE2E.ContextInfo{QuotedMessage: leaf}},
			}) {
				t.Fatal("direct view-once leaf lost privacy in current or quoted content")
			}
		})
	}
}

// unwrappedEvent builds the REAL whatsmeow shape: evt.Message is the leaf the
// library already unwrapped, evt.RawMessage still holds the wrapper chain, and
// the IsViewOnce/IsEphemeral booleans carry the library's own verdict. The
// older tests set Message to the wrapped tree, which hid the live gap.
func unwrappedEvent(chat, sender types.JID, leaf, raw *waE2E.Message, viewOnce, ephemeral bool) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender, IsGroup: chat.Server == "g.us"},
			ID:            "UNWRAPPED1",
			PushName:      "tester",
			Timestamp:     time.Unix(1700000000, 0),
		},
		Message:     leaf,
		RawMessage:  raw,
		IsViewOnce:  viewOnce,
		IsEphemeral: ephemeral,
	}
}

// TestNormalizeUnwrappedViewOnceCaption proves the live defect is closed: for a
// frame whatsmeow already unwrapped, the view-once provenance is recovered from
// RawMessage/flags while the real caption and content stay on Message, so a
// usable view-once image/video with a `.s` caption still routes to the maker.
func TestNormalizeUnwrappedViewOnceCaption(t *testing.T) {
	leaf := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Caption:    proto.String(".s"),
		Mimetype:   proto.String("image/jpeg"),
		DirectPath: proto.String("/v1/media/vo-image"),
	}}
	raw := &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: leaf}}
	env, decision, reason := Normalize(
		unwrappedEvent(userJID("628123456789"), userJID("628111111111"), leaf, raw, true, false), defaultOpts)
	if decision != DecisionNext || reason != "" {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	if !env.IsViewOnce {
		t.Fatal("IsViewOnce = false, want true from RawMessage/flag on an already-unwrapped frame")
	}
	if env.Command != "s" || env.RawText != ".s" {
		t.Fatalf("command=%q text=%q, want s + the real caption preserved", env.Command, env.RawText)
	}
	if env.Media.Kind != MediaImage {
		t.Fatalf("Media.Kind = %v, want image", env.Media.Kind)
	}
	if env.Raw.GetImageMessage() == nil || env.Raw.GetImageMessage().GetDirectPath() == "" {
		t.Fatalf("Raw = %v, want the downloadable image leaf, not the wrapper", env.Raw)
	}
}

// TestNormalizeUnwrappedViewOncePTV proves a view-once PTV (video) frame keeps
// its video leaf and its privacy flag at the same time.
func TestNormalizeUnwrappedViewOncePTV(t *testing.T) {
	leaf := &waE2E.Message{PtvMessage: &waE2E.VideoMessage{
		Mimetype:   proto.String("video/mp4"),
		DirectPath: proto.String("/v1/media/vo-ptv"),
	}}
	raw := &waE2E.Message{ViewOnceMessageV2Extension: &waE2E.FutureProofMessage{Message: leaf}}
	env, decision, reason := Normalize(
		unwrappedEvent(userJID("628123456789"), userJID("628111111111"), leaf, raw, true, false), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	if !env.IsViewOnce || env.Media.Kind != MediaVideo {
		t.Fatalf("IsViewOnce=%v media=%v, want view-once video", env.IsViewOnce, env.Media.Kind)
	}
}

// TestNormalizeUnwrappedEphemeralExpiration proves the disappearing timer is
// recovered from RawMessage even though Message no longer carries the wrapper.
func TestNormalizeUnwrappedEphemeralExpiration(t *testing.T) {
	leaf := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("halo"),
		ContextInfo: &waE2E.ContextInfo{Expiration: proto.Uint32(86400)},
	}}
	raw := &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: leaf}}
	env, decision, reason := Normalize(
		unwrappedEvent(userJID("628123456789"), userJID("628111111111"), leaf, raw, false, true), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	if env.IsViewOnce {
		t.Fatal("an ephemeral frame must not be flagged view-once")
	}
	if env.EphemeralExpiration != 86400 {
		t.Fatalf("EphemeralExpiration = %d, want 86400 from the unwrapped chain", env.EphemeralExpiration)
	}
}

// TestNormalizeUnwrappedOrdinaryStaysNonPrivate guards against over-flagging: a
// plain unwrapped message with no RawMessage and no flags stays non-private.
func TestNormalizeUnwrappedOrdinaryStaysNonPrivate(t *testing.T) {
	leaf := &waE2E.Message{Conversation: proto.String("halo")}
	env, decision, reason := Normalize(
		unwrappedEvent(userJID("628123456789"), userJID("628111111111"), leaf, nil, false, false), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	if env.IsViewOnce || env.EphemeralExpiration != 0 {
		t.Fatalf("IsViewOnce=%v expiration=%d, want an ordinary frame", env.IsViewOnce, env.EphemeralExpiration)
	}
}
