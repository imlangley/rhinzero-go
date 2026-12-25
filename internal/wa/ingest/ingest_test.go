package ingest

import (
	"fmt"
	"testing"
	"time"

	waCommon "go.mau.fi/whatsmeow/proto/waCommon"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// ---- tiny pointer + assert helpers -----------------------------------------

func idOf(i int) string          { return "m" + string(rune('0'+i)) }
func chatStr(j types.JID) string { return j.String() }

func assertEqual[T comparable](t *testing.T, name string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func assertDeepEqual[T any](t *testing.T, name string, got, want T) {
	t.Helper()
	if !deepEqual(got, want) {
		t.Errorf("%s = %#v, want %#v", name, got, want)
	}
}

// deepEqual compares values without the testify dependency; falls back to
// fmt-based %#v comparison for struct trees used in these tests.
func deepEqual[T any](a, b T) bool {
	return fmt.Sprintf("%#v", any(a)) == fmt.Sprintf("%#v", any(b))
}

// ---- helpers ---------------------------------------------------------------

func groupJID() types.JID { return types.JID{User: "12025550123", Server: "g.us"} }

func userJID(n string) types.JID { return types.JID{User: n, Server: types.DefaultUserServer} }

func msgEvent(chat, sender types.JID, fromMe bool, msg *waE2E.Message) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender, IsGroup: chat.Server == "g.us", IsFromMe: fromMe},
			ID:            "TESTID1",
			PushName:      "tester",
			Timestamp:     time.Unix(1700000000, 0),
		},
		Message: msg,
	}
}

var defaultOpts = NormalizeOptions{Prefixes: []string{"."}}

// ---- unwrap.go -------------------------------------------------------------

func TestUnwrapMessageNestedEphemeralViewOnceV2Image(t *testing.T) {
	leaf := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Caption:    proto.String("cat pic"),
		Mimetype:   proto.String("image/jpeg"),
		FileLength: proto.Uint64(2048),
	}}
	wrapped := &waE2E.Message{
		EphemeralMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
			ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: leaf},
		}},
	}
	inner, kind := UnwrapMessage(wrapped)
	if inner != leaf {
		t.Errorf("inner = %v, want the ImageMessage leaf", inner)
	}
	assertEqual(t, "wrapperKind", kind, WrapperViewOnceV2)
	assertEqual(t, "media kind", DetectMediaKind(wrapped), MediaImage)

	info := MediaInfoOf(wrapped)
	assertEqual(t, "info kind", info.Kind, MediaImage)
	assertEqual(t, "mime", info.MimeType, "image/jpeg")
	assertEqual(t, "size", info.Size, uint64(2048))
}

func TestMediaInfoStickerSize(t *testing.T) {
	for animated, kind := range map[bool]MediaKind{false: MediaSticker, true: MediaAnimatedSticker} {
		info := MediaInfoOf(&waE2E.Message{StickerMessage: &waE2E.StickerMessage{
			FileLength: proto.Uint64(123456), IsAnimated: proto.Bool(animated),
		}})
		assertEqual(t, "kind", info.Kind, kind)
		assertEqual(t, "size", info.Size, uint64(123456))
	}
}

func TestUnwrapMessageDepthCap(t *testing.T) {
	// Crafted loop: a message that wraps itself. Must terminate.
	loop := &waE2E.Message{}
	loop.EphemeralMessage = &waE2E.FutureProofMessage{Message: loop}
	if inner, _ := UnwrapMessage(loop); inner == nil {
		t.Error("depth-capped unwrap returned nil")
	}
}

// TestNormalizeMixedWrappedLeafOnce proves a mixed wrapper chain within the
// depth cap is still peeled to the image leaf for media/caption while privacy
// flags come from the whole chain.
func TestNormalizeMixedWrappedLeafOnce(t *testing.T) {
	leaf := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Caption:    proto.String(".s"),
		Mimetype:   proto.String("image/jpeg"),
		FileLength: proto.Uint64(55),
	}}
	wrapped := &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
		DeviceSentMessage: &waE2E.DeviceSentMessage{Message: &waE2E.Message{
			ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: leaf},
		}},
	}}}
	env, decision, reason := Normalize(msgEvent(groupJID(), userJID("628111"), false, wrapped), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %v (%s), want next", decision, reason)
	}
	if !env.IsViewOnce || env.Raw != leaf || env.Command != "s" ||
		env.Media.Kind != MediaImage || env.Media.Size != 55 || env.Media.MimeType != "image/jpeg" {
		t.Fatalf("viewOnce=%v raw=%v cmd=%q media=%+v, want leaf image with .s caption",
			env.IsViewOnce, env.Raw == leaf, env.Command, env.Media)
	}
}

// TestNormalizeDeepChainPreservesRepeatedUnwrap pins the depth-cap contract:
// once UnwrapMessage stops at maxUnwrapDepth with wrappers remaining, Normalize
// must keep the old re-unwrap results for text/media/context instead of reading
// the still-wrapped capped message as a leaf.
func TestNormalizeDeepChainPreservesRepeatedUnwrap(t *testing.T) {
	leaf := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Caption:    proto.String(".sticker"),
		Mimetype:   proto.String("image/jpeg"),
		FileLength: proto.Uint64(77),
	}}
	wrap := func(msg *waE2E.Message, n int) *waE2E.Message {
		for i := 0; i < n; i++ {
			msg = &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: msg}}
		}
		return msg
	}
	// Exactly maxUnwrapDepth wrappers: reaches the leaf directly.
	env, decision, reason := Normalize(msgEvent(groupJID(), userJID("628111"), false, wrap(leaf, maxUnwrapDepth)), defaultOpts)
	if decision != DecisionNext || env.Raw != leaf || env.Media.Kind != MediaImage || env.RawText != ".sticker" {
		t.Fatalf("boundary: decision=%v reason=%s rawLeaf=%v media=%+v text=%q",
			decision, reason, env.Raw == leaf, env.Media, env.RawText)
	}
	// Beyond the cap: Raw stays at the capped wrapper, yet text/media still
	// resolve through the old repeated unwrap behavior.
	deep := wrap(leaf, maxUnwrapDepth+2)
	capped, _ := UnwrapMessage(deep)
	if capped == leaf {
		t.Fatal("fixture must exceed maxUnwrapDepth")
	}
	env, decision, reason = Normalize(msgEvent(groupJID(), userJID("628111"), false, deep), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("deep decision = %v (%s), want next", decision, reason)
	}
	if env.Raw != capped {
		t.Error("deep Raw should remain the depth-capped message")
	}
	if env.RawText != ".sticker" || env.Command != "sticker" {
		t.Errorf("deep text=%q command=%q, want .sticker/sticker", env.RawText, env.Command)
	}
	if env.Media.Kind != MediaImage || env.Media.Size != 77 || env.Media.MimeType != "image/jpeg" {
		t.Errorf("deep media = %+v, want image/jpeg 77", env.Media)
	}
}

// TestUnwrapAudioStickerMessage proves the modern sound-sticker wrapper (Message
// field 134) is peeled to the sticker leaf, so a quoted sound sticker still
// classifies as a sticker instead of an empty frame. WhatsApp Web/Android wrap
// a sticker carrying stickerMessage.audioMessage this way when sending.
func TestUnwrapAudioStickerMessage(t *testing.T) {
	leaf := &waE2E.Message{StickerMessage: &waE2E.StickerMessage{
		IsAnimated: proto.Bool(true),
		Audio: &waE2E.StickerMessage_AudioMessage{AudioMessage: &waE2E.AudioMessage{
			PTT:     proto.Bool(true),
			Seconds: proto.Uint32(2),
		}},
	}}
	wrapped := &waE2E.Message{
		AudioStickerMessage: &waE2E.FutureProofMessage{Message: leaf},
	}
	inner, kind := UnwrapMessage(wrapped)
	if inner != leaf {
		t.Fatalf("inner = %v, want the sticker leaf", inner)
	}
	assertEqual(t, "wrapperKind", kind, WrapperAudioSticker)
	assertEqual(t, "media kind", DetectMediaKind(wrapped), MediaAnimatedSticker)
	if !HasPrivateWrapper(&waE2E.Message{AudioStickerMessage: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: leaf}},
	}}) {
		t.Fatal("privacy scan must see through the sound-sticker wrapper")
	}
}

// TestNormalizeGroupStatusMention proves a group status ("status mention") frame
// unwraps to its leaf AND stays flagged, so the antitagsw feature can key on the
// exact v1 `groupStatusMentionMessage` type (utils.js:641).
func TestNormalizeGroupStatusMention(t *testing.T) {
	leaf := &waE2E.Message{Conversation: proto.String("cek status gua")}
	wrapped := &waE2E.Message{
		GroupStatusMentionMessage: &waE2E.FutureProofMessage{Message: leaf},
	}
	if _, kind := UnwrapMessage(wrapped); kind != WrapperGroupStatusMention {
		t.Fatalf("wrapper kind = %q, want %q", kind, WrapperGroupStatusMention)
	}
	env, decision, reason := Normalize(msgEvent(groupJID(), userJID("628111"), false, wrapped), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %v (%s), want DecisionNext", decision, reason)
	}
	if !env.IsGroupStatusMention {
		t.Fatal("status-mention frame must set IsGroupStatusMention")
	}
	// An ordinary group message must NOT be flagged.
	plain, _, _ := Normalize(msgEvent(groupJID(), userJID("628111"), false,
		&waE2E.Message{Conversation: proto.String("halo")}), defaultOpts)
	if plain.IsGroupStatusMention {
		t.Fatal("an ordinary message must not set IsGroupStatusMention")
	}
}

func TestDetectMediaKindTable(t *testing.T) {
	cases := []struct {
		name string
		msg  *waE2E.Message
		want MediaKind
	}{
		{"nil", nil, MediaNone},
		{"image", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}, MediaImage},
		{"video", &waE2E.Message{VideoMessage: &waE2E.VideoMessage{}}, MediaVideo},
		{"ptv", &waE2E.Message{PtvMessage: &waE2E.VideoMessage{}}, MediaVideo},
		{"gif", &waE2E.Message{VideoMessage: &waE2E.VideoMessage{GifPlayback: proto.Bool(true)}}, MediaGif},
		{"sticker", &waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}, MediaSticker},
		{"animated sticker", &waE2E.Message{StickerMessage: &waE2E.StickerMessage{IsAnimated: proto.Bool(true)}}, MediaAnimatedSticker},
		{"audio", &waE2E.Message{AudioMessage: &waE2E.AudioMessage{}}, MediaAudio},
		{"voice note", &waE2E.Message{AudioMessage: &waE2E.AudioMessage{PTT: proto.Bool(true)}}, MediaVoiceNote},
		{"document", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{}}, MediaDocument},
		{"contact", &waE2E.Message{ContactMessage: &waE2E.ContactMessage{}}, MediaContact},
		{"location", &waE2E.Message{LocationMessage: &waE2E.LocationMessage{}}, MediaLocation},
		{"text", &waE2E.Message{Conversation: proto.String("hi")}, MediaNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertEqual(t, tc.name, DetectMediaKind(tc.msg), tc.want)
		})
	}
}

func TestExtractTextTable(t *testing.T) {
	cases := []struct {
		name         string
		msg          *waE2E.Message
		text, button string
	}{
		{"conversation", &waE2E.Message{Conversation: proto.String("hello")}, "hello", ""},
		{"extended", &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("hey")}}, "hey", ""},
		{"image caption", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("look")}}, "look", ""},
		{"video caption", &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Caption: proto.String("vid")}}, "vid", ""},
		{"ptv caption", &waE2E.Message{PtvMessage: &waE2E.VideoMessage{Caption: proto.String("ptv")}}, "ptv", ""},
		{"doc caption", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Caption: proto.String("doc")}}, "doc", ""},
		{"button response", &waE2E.Message{ButtonsResponseMessage: &waE2E.ButtonsResponseMessage{SelectedButtonID: proto.String(".menu")}}, "", ".menu"},
		{"list response", &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{
			SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{SelectedRowID: proto.String(".set ephemeral on")},
		}}, "", ".set ephemeral on"},
		{"template button", &waE2E.Message{TemplateButtonReplyMessage: &waE2E.TemplateButtonReplyMessage{SelectedID: proto.String(".sticker")}}, "", ".sticker"},
		{"native flow", &waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
			InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
				NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
					ParamsJSON: proto.String(`{"id":".set ephemeral on"}`),
				},
			},
		}}, "", ".set ephemeral on"},
		{"native flow bad json", &waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
			InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
				NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
					ParamsJSON: proto.String(`{not json`),
				},
			},
		}}, "", ""},
		{"wrapped leaf", &waE2E.Message{
			EphemeralMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{Conversation: proto.String("deep")}},
		}, "deep", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text, button := ExtractText(tc.msg)
			assertEqual(t, "text", text, tc.text)
			assertEqual(t, "buttonOrListID", button, tc.button)
		})
	}
}

// ---- envelope.go -----------------------------------------------------------

func TestNormalizeTable(t *testing.T) {
	base := userJID("628123456789")
	other := userJID("628111111111")
	cases := []struct {
		name         string
		opts         NormalizeOptions
		chat         types.JID
		sender       types.JID
		fromMe       bool
		msg          *waE2E.Message
		wantDecision Decision
		wantReason   string
		wantCmd      string
		wantPrefix   string
		wantArgs     []string
	}{
		{
			name: "plain message passes through",
			chat: base, sender: base,
			msg:          &waE2E.Message{Conversation: proto.String("just chatting")},
			wantDecision: DecisionNext,
		},
		{
			name: "simple command",
			chat: base, sender: base,
			msg:          &waE2E.Message{Conversation: proto.String(".MENU all")},
			wantDecision: DecisionNext,
			wantCmd:      "menu", wantPrefix: ".", wantArgs: []string{"all"},
		},
		{
			name: "command with url args",
			chat: base, sender: base,
			msg:          &waE2E.Message{Conversation: proto.String(".yt https://youtu.be/dQw4w9WgXcQ nice")},
			wantDecision: DecisionNext,
			wantCmd:      "yt", wantPrefix: ".", wantArgs: []string{"https://youtu.be/dQw4w9WgXcQ", "nice"},
		},
		{
			name: "custom prefixes longest match",
			opts: NormalizeOptions{Prefixes: []string{".", "!!"}},
			chat: base, sender: base,
			msg:          &waE2E.Message{Conversation: proto.String("!!ping")},
			wantDecision: DecisionNext,
			wantCmd:      "ping", wantPrefix: "!!",
		},
		{
			name: "interactive native flow routes to set",
			chat: base, sender: base,
			msg: &waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
				InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
					NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
						ParamsJSON: proto.String(`{"id":".set ephemeral on"}`),
					},
				},
			}},
			wantDecision: DecisionNext,
			wantCmd:      "set", wantPrefix: ".", wantArgs: []string{"ephemeral", "on"},
		},
		{
			name: "status broadcast skipped",
			chat: types.JID{User: "status", Server: "broadcast"}, sender: other,
			msg:          &waE2E.Message{Conversation: proto.String(".menu")},
			wantDecision: DecisionSkip, wantReason: "broadcast",
		},
		{
			name: "group broadcast list skipped",
			chat: types.JID{User: "1234-5678", Server: "broadcast"}, sender: other,
			msg:          &waE2E.Message{Conversation: proto.String("hello")},
			wantDecision: DecisionSkip, wantReason: "broadcast",
		},
		{
			name: "newsletter skipped",
			chat: types.JID{User: "1234", Server: "newsletter"}, sender: other,
			msg:          &waE2E.Message{Conversation: proto.String("news")},
			wantDecision: DecisionSkip, wantReason: "newsletter",
		},
		{
			name: "protocol-only frame skipped",
			chat: base, sender: other,
			msg:          &waE2E.Message{SenderKeyDistributionMessage: &waE2E.SenderKeyDistributionMessage{}},
			wantDecision: DecisionSkip, wantReason: "protocol_only",
		},
		{
			name: "ephemeral setting sync skipped",
			chat: base, sender: other,
			msg: &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
				Type:                waE2E.ProtocolMessage_EPHEMERAL_SETTING.Enum(),
				EphemeralExpiration: proto.Uint32(604800),
			}},
			wantDecision: DecisionSkip, wantReason: "protocol_only",
		},
		{
			name: "loopback echo dropped",
			chat: base, sender: base, fromMe: true,
			msg:          &waE2E.Message{Conversation: proto.String("echo of myself")},
			wantDecision: DecisionSkip, wantReason: "from_me",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := tc.opts
			if len(opts.Prefixes) == 0 {
				opts.Prefixes = defaultOpts.Prefixes
			}
			env, decision, reason := Normalize(msgEvent(tc.chat, tc.sender, tc.fromMe, tc.msg), opts)
			assertEqual(t, "decision", decision, tc.wantDecision)
			assertEqual(t, "reason", reason, tc.wantReason)
			if tc.wantDecision != DecisionNext {
				return
			}
			assertEqual(t, "command", env.Command, tc.wantCmd)
			assertEqual(t, "prefix", env.Prefix, tc.wantPrefix)
			assertDeepEqual(t, "args", env.Args, tc.wantArgs)
			assertEqual(t, "messageID", env.MessageID, "TESTID1")
			assertEqual(t, "pushName", env.PushName, "tester")
		})
	}
}

func TestNormalizeEditedMessage(t *testing.T) {
	edited := &waE2E.Message{
		EditedMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
			ProtocolMessage: &waE2E.ProtocolMessage{
				Type:          waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(),
				EditedMessage: &waE2E.Message{Conversation: proto.String("now with fixes")},
			},
		}},
	}
	env, decision, reason := Normalize(msgEvent(userJID("628123456789"), userJID("628123456789"), false, edited), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	if !env.IsEdit || env.RawText != "now with fixes" {
		t.Errorf("IsEdit=%v RawText=%q, want edit with new text", env.IsEdit, env.RawText)
	}
}

func TestNormalizeEditedMessageViaProtocolFrame(t *testing.T) {
	// whatsmeow delivers edits wrapped in a top-level ProtocolMessage frame.
	proto := &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type:          waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(),
		Key:           &waCommon.MessageKey{ID: proto.String("ORIGINALID")},
		EditedMessage: &waE2E.Message{Conversation: proto.String("edited text")},
	}}
	env, decision, reason := Normalize(msgEvent(userJID("628123456789"), userJID("628123456789"), false, proto), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	if !env.IsEdit || env.MessageID != "ORIGINALID" || env.RawText != "edited text" {
		t.Errorf("IsEdit=%v MessageID=%q RawText=%q, want edited ORIGINALID", env.IsEdit, env.MessageID, env.RawText)
	}
}

func TestNormalizeViewOnceFlagAndExpiration(t *testing.T) {
	wrapped := &waE2E.Message{
		ProtocolMessage: &waE2E.ProtocolMessage{EphemeralExpiration: proto.Uint32(86400)},
		ViewOnceMessageV2Extension: &waE2E.FutureProofMessage{Message: &waE2E.Message{
			ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/png")},
		}},
	}
	env, decision, reason := Normalize(msgEvent(userJID("628123456789"), userJID("628123456789"), false, wrapped), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	if !env.IsViewOnce || env.EphemeralExpiration != 86400 || env.Media.Kind != MediaImage {
		t.Errorf("IsViewOnce=%v expiration=%d media=%v, want view-once image with expiry",
			env.IsViewOnce, env.EphemeralExpiration, env.Media.Kind)
	}
}

// TestNormalizeWholeChainPrivacy proves the flags are read from EVERY wrapper
// level, not just the innermost one. The real gap is a NON-private wrapper
// nested INSIDE the private one (view-once -> device-sent -> leaf): the
// innermost-wrapper read loses the flag, so a nested wrapper could conceal it.
// A leaf ContextInfo.Expiration must also survive flattening.
func TestNormalizeWholeChainPrivacy(t *testing.T) {
	viewOnce := func(inner *waE2E.Message) *waE2E.Message {
		return &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: inner}}
	}
	ephemeral := func(inner *waE2E.Message) *waE2E.Message {
		return &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: inner}}
	}
	deviceSent := func(inner *waE2E.Message) *waE2E.Message {
		return &waE2E.Message{DeviceSentMessage: &waE2E.DeviceSentMessage{Message: inner}}
	}
	docWithCaption := func(inner *waE2E.Message) *waE2E.Message {
		return &waE2E.Message{DocumentWithCaptionMessage: &waE2E.FutureProofMessage{Message: inner}}
	}
	leaf := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg")}}
	chat, sender := userJID("628123456789"), userJID("628111111111")

	// view-once OUTER, device/document INNER: the innermost wrapper is the
	// non-private one, so only a whole-chain scan keeps the flag.
	t.Run("view-once outer, device inner", func(t *testing.T) {
		env, _, reason := Normalize(msgEvent(chat, sender, false, viewOnce(deviceSent(leaf))), defaultOpts)
		if !env.IsViewOnce {
			t.Fatalf("view-once->device must set IsViewOnce (reason=%s)", reason)
		}
	})
	t.Run("view-once outer, document inner", func(t *testing.T) {
		env, _, reason := Normalize(msgEvent(chat, sender, false, viewOnce(docWithCaption(leaf))), defaultOpts)
		if !env.IsViewOnce {
			t.Fatalf("view-once->document must set IsViewOnce (reason=%s)", reason)
		}
	})
	t.Run("ephemeral expiration survives nesting", func(t *testing.T) {
		// A real disappearing frame carries ContextInfo.Expiration on the leaf;
		// nested under ephemeral + device wrappers it must still survive.
		withExp := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String("halo"),
			ContextInfo: &waE2E.ContextInfo{Expiration: proto.Uint32(86400)},
		}}
		env, _, reason := Normalize(msgEvent(chat, sender, false, ephemeral(deviceSent(withExp))), defaultOpts)
		if env.EphemeralExpiration != 86400 {
			t.Fatalf("nested ephemeral expiration = %d, want 86400 (reason=%s)", env.EphemeralExpiration, reason)
		}
	})
	t.Run("private wrapper inner too", func(t *testing.T) {
		env, _, reason := Normalize(msgEvent(chat, sender, false, deviceSent(viewOnce(leaf))), defaultOpts)
		if !env.IsViewOnce {
			t.Fatalf("device->view-once must set IsViewOnce (reason=%s)", reason)
		}
	})
	t.Run("leaf ContextInfo.Expiration survives", func(t *testing.T) {
		withExp := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String("halo"),
			ContextInfo: &waE2E.ContextInfo{Expiration: proto.Uint32(604800)},
		}}
		env, _, reason := Normalize(msgEvent(chat, sender, false, docWithCaption(withExp)), defaultOpts)
		if env.EphemeralExpiration != 604800 {
			t.Fatalf("leaf ContextInfo.Expiration = %d, want 604800 (reason=%s)", env.EphemeralExpiration, reason)
		}
		if env.IsViewOnce {
			t.Fatal("an expiration-only frame must not be flagged view-once")
		}
	})
	// ChainPrivacyFlags is the authoritative direct surface.
	if p := ChainPrivacyFlags(viewOnce(deviceSent(leaf))); !p.ViewOnce || p.Expiration != 0 {
		t.Errorf("ChainPrivacyFlags view-once->device = %+v, want ViewOnce", p)
	}
	if p := ChainPrivacyFlags(deviceSent(ephemeral(leaf))); !p.Ephemeral {
		t.Errorf("ChainPrivacyFlags ephemeral->device = %+v, want Ephemeral", p)
	}
}

func TestNormalizeSelfCommandD(t *testing.T) {
	chat, self := userJID("628123456789"), userJID("628000000000")
	selfOpts := NormalizeOptions{Prefixes: []string{"."}, AllowFromMeCommands: true}

	// Self-command .d allowed: NEXT.
	env, decision, reason := Normalize(msgEvent(chat, self, true, &waE2E.Message{Conversation: proto.String(".d")}), selfOpts)
	if decision != DecisionNext {
		t.Fatalf("self command decision = %d (%s), want next", decision, reason)
	}
	if env.Command != "d" || !env.IsFromMe {
		t.Errorf("command=%q IsFromMe=%v, want d + from-me", env.Command, env.IsFromMe)
	}

	// Self-command not allowed: SKIP.
	_, decision, reason = Normalize(msgEvent(chat, self, true, &waE2E.Message{Conversation: proto.String(".d")}), defaultOpts)
	if decision != DecisionSkip {
		t.Errorf("disallowed self command decision = %d (%s), want skip", decision, reason)
	}

	// Self message without command: SKIP even when allowed.
	_, decision, reason = Normalize(msgEvent(chat, self, true, &waE2E.Message{Conversation: proto.String("hello self")}), selfOpts)
	if decision != DecisionSkip {
		t.Errorf("self non-command decision = %d (%s), want skip", decision, reason)
	}
}

func TestNormalizeQuotedImageForSticker(t *testing.T) {
	sender := userJID("628123456789")
	quoted := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Mimetype:   proto.String("image/jpeg"),
		FileLength: proto.Uint64(4096),
	}}
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String(".s"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:      proto.String("QUOTED1"),
			Participant:   proto.String(sender.String()),
			QuotedMessage: quoted,
		},
	}}
	env, decision, reason := Normalize(msgEvent(groupJID(), sender, false, msg), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	if env.Quoted == nil {
		t.Fatal("quoted = nil, want quoted image")
	}
	if env.Quoted.StanzaID != "QUOTED1" || env.Quoted.Participant != sender.String() {
		t.Errorf("stanzaID=%q participant=%q, want QUOTED1 + %s", env.Quoted.StanzaID, env.Quoted.Participant, sender)
	}
	if env.Quoted.RawQuoted != quoted {
		t.Error("RawQuoted should be the original quoted message pointer")
	}
	if env.Quoted.Media.Kind != MediaImage || env.Quoted.Media.Size != 4096 {
		t.Errorf("quoted media = %+v, want image 4096 bytes", env.Quoted.Media)
	}
	if env.Command != "s" {
		t.Errorf("command = %q, want s", env.Command)
	}
}

func TestNormalizeQuotedViewOnceVideoForSticker(t *testing.T) {
	sender := userJID("628123456789")
	quoted := &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			Mimetype:   proto.String("video/mp4"),
			FileLength: proto.Uint64(8192),
		}},
	}}
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String(".s"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:      proto.String("QUOTED2"),
			Participant:   proto.String(sender.String()),
			QuotedMessage: quoted,
		},
	}}
	env, decision, reason := Normalize(msgEvent(groupJID(), sender, false, msg), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	if env.IsViewOnce {
		t.Error("current frame must not inherit the quoted view-once flag")
	}
	if env.Quoted == nil {
		t.Fatal("quoted = nil, want quoted view-once video")
	}
	if env.Quoted.RawQuoted != quoted {
		t.Error("RawQuoted should preserve the view-once wrapper for the downloader")
	}
	if env.Quoted.Media.Kind != MediaVideo || env.Quoted.Media.Size != 8192 {
		t.Errorf("quoted media = %+v, want video 8192 bytes", env.Quoted.Media)
	}
	if env.Command != "s" {
		t.Errorf("command = %q, want s", env.Command)
	}
}

func TestNormalizeReaction(t *testing.T) {
	sender := userJID("628123456789")
	msg := &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
		Text: proto.String("👍"),
		Key:  &waCommon.MessageKey{ID: proto.String("TARGET1"), RemoteJID: proto.String(chatStr(groupJID()))},
	}}
	env, decision, reason := Normalize(msgEvent(groupJID(), sender, false, msg), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	if env.Kind != KindReaction || env.ReactionEmoji != "👍" || env.ReactionTargetID != "TARGET1" {
		t.Errorf("kind=%d emoji=%q target=%q, want reaction 👍 on TARGET1", env.Kind, env.ReactionEmoji, env.ReactionTargetID)
	}
}

func TestNormalizeURLExtraction(t *testing.T) {
	sender := userJID("628123456789")
	text := "watch this https://youtu.be/dQw4w9WgXcQ?si=x_(trailer) and https://example.com, ok?"
	env, decision, reason := Normalize(msgEvent(groupJID(), sender, false, &waE2E.Message{Conversation: proto.String(text)}), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	want := []string{"https://youtu.be/dQw4w9WgXcQ?si=x_(trailer", "https://example.com"}
	assertDeepEqual(t, "urls", env.URLs, want)
}

func TestNormalizeMentions(t *testing.T) {
	sender := userJID("628123456789")
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("hi @628111"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"628111111111@s.whatsapp.net"}},
	}}
	env, decision, reason := Normalize(msgEvent(groupJID(), sender, false, msg), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	assertDeepEqual(t, "mentions", env.MentionedJIDs, []string{"628111111111@s.whatsapp.net"})
}

func TestNormalizeNilAndEmpty(t *testing.T) {
	if _, decision, _ := Normalize(nil, defaultOpts); decision != DecisionError {
		t.Errorf("nil event decision = %d, want error", decision)
	}
	if _, decision, _ := Normalize(msgEvent(userJID("628123456789"), userJID("628123456789"), false, nil), defaultOpts); decision != DecisionError {
		t.Errorf("nil message decision = %d, want error", decision)
	}
	_, decision, reason := Normalize(msgEvent(userJID("628123456789"), userJID("628123456789"), false, &waE2E.Message{}), defaultOpts)
	if decision != DecisionSkip || reason != "empty_frame" {
		t.Errorf("empty frame = %d/%s, want skip/empty_frame", decision, reason)
	}
}

func TestNormalizeSenderLID(t *testing.T) {
	chat := groupJID()
	sender := types.JID{User: "987654321", Server: "lid"}
	alt := userJID("628123456789")
	env, decision, reason := Normalize(msgEvent(chat, sender, false, &waE2E.Message{Conversation: proto.String("hi")}), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	// The LID form is preserved in SenderLID; SenderJID now equals the LID
	// string only when no phone JID is present in the event.
	if env.SenderLID != sender.String() || env.SenderJID != sender.String() {
		t.Errorf("lid=%q jid=%q, want both %s (no phone in event)", env.SenderLID, env.SenderJID, sender)
	}

	env, _, _ = Normalize(msgEvent(chat, alt, false, &waE2E.Message{Conversation: proto.String("hi")}), defaultOpts)
	if env.SenderJID != alt.String() {
		t.Errorf("jid = %q, want %q", env.SenderJID, alt)
	}
}

// TestNormalizeSenderAddressKeepsWireForm proves SenderAddress keeps the
// addressed wire sender (LID in a LID-addressed group, device stripped) while
// SenderJID stays the canonical phone form outbound quotes must not echo.
func TestNormalizeSenderAddressKeepsWireForm(t *testing.T) {
	chat := groupJID()
	lid := types.JID{User: "30168034869324", Server: "lid"}
	phone := userJID("628515911924")
	evt := msgEvent(chat, lid, false, &waE2E.Message{Conversation: proto.String("hi")})
	evt.Info.SenderAlt = phone
	evt.Info.AddressingMode = types.AddressingModeLID
	env, decision, reason := Normalize(evt, defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	assertEqual(t, "SenderJID", env.SenderJID, phone.String())
	assertEqual(t, "SenderAddress", env.SenderAddress, lid.String())

	// PN-addressed group: the wire form and the canonical form agree.
	env, _, _ = Normalize(msgEvent(chat, phone, false, &waE2E.Message{Conversation: proto.String("hi")}), defaultOpts)
	assertEqual(t, "pn SenderAddress", env.SenderAddress, phone.String())

	// A device suffix never reaches the quote participant.
	device := types.JID{User: phone.User, Server: types.DefaultUserServer, Device: 7}
	env, _, _ = Normalize(msgEvent(chat, device, false, &waE2E.Message{Conversation: proto.String("hi")}), defaultOpts)
	assertEqual(t, "non-AD SenderAddress", env.SenderAddress, phone.String())
}

func TestNormalizeLIDSenderDMCanonicalizesChat(t *testing.T) {
	lid := types.JID{User: "30168034869324", Server: "lid"}
	phone := userJID("628515911924")
	dm := types.JID{User: "30168034869324", Server: "lid"}
	evt := msgEvent(dm, lid, false, &waE2E.Message{Conversation: proto.String("hai")})
	evt.Info.AddressingMode = types.AddressingModeLID
	evt.Info.SenderAlt = phone
	env, decision, reason := Normalize(evt, defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	if env.SenderJID != phone.String() {
		t.Errorf("SenderJID = %q, want %q", env.SenderJID, phone.String())
	}
	if env.SenderLID != lid.String() {
		t.Errorf("SenderLID = %q, want %q", env.SenderLID, lid.String())
	}
	if env.ChatJID != phone.String() {
		t.Errorf("ChatJID = %q, want %q (DM canonicalizes to phone)", env.ChatJID, phone.String())
	}
}

func TestNormalizeLIDSenderDMNoPhoneFallback(t *testing.T) {
	lid := types.JID{User: "30168034869324", Server: "lid"}
	evt := msgEvent(lid, lid, false, &waE2E.Message{Conversation: proto.String("hai")})
	env, _, _ := Normalize(evt, defaultOpts)
	if env.SenderJID != lid.String() {
		t.Errorf("SenderJID = %q, want LID fallback %q", env.SenderJID, lid.String())
	}
	if env.ChatJID != lid.String() {
		t.Errorf("ChatJID = %q, want LID fallback %q", env.ChatJID, lid.String())
	}
}

func TestNormalizeLIDSenderGroupChatUnchanged(t *testing.T) {
	lid := types.JID{User: "30168034869324", Server: "lid"}
	phone := userJID("628515911924")
	evt := msgEvent(groupJID(), lid, false, &waE2E.Message{Conversation: proto.String("halo")})
	evt.Info.AddressingMode = types.AddressingModeLID
	evt.Info.SenderAlt = phone
	env, _, _ := Normalize(evt, defaultOpts)
	if env.SenderJID != phone.String() {
		t.Errorf("SenderJID = %q, want %q", env.SenderJID, phone.String())
	}
	if env.ChatJID != groupJID().String() {
		t.Errorf("ChatJID = %q, want group id %q unchanged", env.ChatJID, groupJID().String())
	}
}

// ---- altForParticipant: LID is opaque, resolution is stanza-pairing only ----

// A crafted LID whose digit tail equals another user's phone must NOT resolve.
// The old code sliced the last 12 digits out of the LID user half and compared
// them to the phone JID — LIDs are opaque, so that derivation was bogus.
func TestAltForParticipantRejectsCraftedLIDSuffix(t *testing.T) {
	owner := userJID("628999999999")
	info := types.MessageInfo{MessageSource: types.MessageSource{
		Sender:    types.JID{User: "30168034869324", Server: types.HiddenUserServer},
		SenderAlt: owner,
	}}
	// LID tail "28999999999" ≠ owner (628999999999) but is a plausible
	// collision; it must not map to the sender's phone.
	for _, crafted := range []string{
		"301680348628999999999@lid", // suffix embeds another phone's tail
		"3016803486 28999@s.lid",
	} {
		if got := altForParticipant(crafted, info); got != "" {
			t.Errorf("crafted LID %q resolved to %q, want raw (no mapping)", crafted, got)
		}
	}
}

func TestAltForParticipantResolvesRealPair(t *testing.T) {
	lid := types.JID{User: "30168034869324", Server: types.HiddenUserServer}
	phone := userJID("628515911924")

	// Quoted participant IS the stanza sender: Sender(LID)+SenderAlt(PN).
	info := types.MessageInfo{MessageSource: types.MessageSource{Sender: lid, SenderAlt: phone}}
	if got := altForParticipant(lid.String(), info); got != phone.String() {
		t.Errorf("sender pair: got %q, want %q", got, phone.String())
	}
	// Device suffix on the participant (e.g. :12) still matches, device-stripped.
	lidDevice := types.JID{User: lid.User, Server: lid.Server, Device: 12}
	if got := altForParticipant(lidDevice.String(), info); got != phone.String() {
		t.Errorf("device variant: got %q, want %q", got, phone.String())
	}

	// Bot's own frame: Chat is the peer LID, RecipientAlt its phone.
	own := types.MessageInfo{MessageSource: types.MessageSource{
		Chat: lid, RecipientAlt: phone, IsFromMe: true,
	}}
	if got := altForParticipant(lid.String(), own); got != phone.String() {
		t.Errorf("own chat pair: got %q, want %q", got, phone.String())
	}

	// Phone-form participant needs no resolution.
	if got := altForParticipant(phone.String(), info); got != "" {
		t.Errorf("phone participant: got %q, want empty", got)
	}
	// Unknown member: no pairing in the stanza → raw.
	other := types.JID{User: "99887766554433", Server: types.HiddenUserServer}
	if got := altForParticipant(other.String(), info); got != "" {
		t.Errorf("unknown member: got %q, want empty", got)
	}
	// SenderAlt without a phone side must not fabricate one.
	altless := types.MessageInfo{MessageSource: types.MessageSource{Sender: lid}}
	if got := altForParticipant(lid.String(), altless); got != "" {
		t.Errorf("no phone side: got %q, want empty", got)
	}
}

// Quoted LID participants that match the sender resolve end-to-end through
// Normalize; unknown ones stay raw in Quoted.Participant.
func TestNormalizeQuotedParticipantAlt(t *testing.T) {
	lid := types.JID{User: "30168034869324", Server: types.HiddenUserServer}
	phone := userJID("628515911924")
	quoted := &waE2E.Message{Conversation: proto.String("old text")}
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String(".kick"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:      proto.String("Q1"),
			Participant:   proto.String(lid.String()),
			QuotedMessage: quoted,
		},
	}}
	evt := msgEvent(groupJID(), lid, false, msg)
	evt.Info.SenderAlt = phone
	env, decision, _ := Normalize(evt, defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d, want next", decision)
	}
	if env.QuotedParticipantAlt != phone.String() {
		t.Errorf("QuotedParticipantAlt = %q, want %q", env.QuotedParticipantAlt, phone.String())
	}

	// Unknown group member quoting: alt stays empty, raw participant kept.
	other := types.JID{User: "99887766554433", Server: types.HiddenUserServer}
	msg2 := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String(".kick"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:      proto.String("Q2"),
			Participant:   proto.String(other.String()),
			QuotedMessage: quoted,
		},
	}}
	env2, _, _ := Normalize(msgEvent(groupJID(), lid, false, msg2), defaultOpts)
	if env2.QuotedParticipantAlt != "" {
		t.Errorf("unknown member alt = %q, want empty", env2.QuotedParticipantAlt)
	}
	if env2.Quoted == nil || env2.Quoted.Participant != other.String() {
		t.Errorf("raw participant lost: %+v", env2.Quoted)
	}
}

// ---- dedupe.go -------------------------------------------------------------

func TestDeduperJournal(t *testing.T) {
	now := time.Unix(1700000000, 0)
	d := NewDeduper(0, 0, 0)

	assertEqual(t, "first", d.Acquire("chat1", "m1", now), AcquireProcess)
	assertEqual(t, "in-flight dup", d.Acquire("chat1", "m1", now.Add(time.Second)), AcquireDuplicate)
	d.Mark("chat1", "m1", OutcomeSucceeded, now.Add(2*time.Second))
	assertEqual(t, "succeeded dup", d.Acquire("chat1", "m1", now.Add(3*time.Second)), AcquireDuplicate)

	// Failed once -> exactly one retry, then locked out.
	assertEqual(t, "second msg first", d.Acquire("chat1", "m2", now), AcquireProcess)
	d.Mark("chat1", "m2", OutcomeFailedRetryOnce, now.Add(time.Second))
	assertEqual(t, "retry granted", d.Acquire("chat1", "m2", now.Add(2*time.Second)), AcquireRetry)
	assertEqual(t, "retry in flight", d.Acquire("chat1", "m2", now.Add(3*time.Second)), AcquireDuplicate)
	d.Mark("chat1", "m2", OutcomeFailedRetryOnce, now.Add(4*time.Second))
	assertEqual(t, "poison locked out", d.Acquire("chat1", "m2", now.Add(5*time.Second)), AcquireDuplicate)
}

func TestDeduperMissingIDDispatchesOnce(t *testing.T) {
	now := time.Unix(1700000000, 0)
	d := NewDeduper(0, 0, 0)
	assertEqual(t, "no-id 1", d.Acquire("chat1", "", now), AcquireProcess)
	assertEqual(t, "no-id 2", d.Acquire("chat1", "", now), AcquireProcess)
}

func TestDeduperBoundedEviction(t *testing.T) {
	now := time.Unix(1700000000, 0)
	d := NewDeduper(3, 0, 0)
	for i := 0; i < 3; i++ {
		assertEqual(t, "fill "+idOf(i), d.Acquire("chat1", idOf(i), now), AcquireProcess)
	}
	assertEqual(t, "m0 within window", d.Acquire("chat1", idOf(0), now), AcquireDuplicate)
	assertEqual(t, "m3 overflow", d.Acquire("chat1", "m3", now), AcquireProcess)
	assertEqual(t, "m0 after eviction", d.Acquire("chat1", idOf(0), now), AcquireProcess)
}

func TestDeduperMaxChatsEviction(t *testing.T) {
	now := time.Unix(1700000000, 0)
	d := NewDeduper(2, 2, 0)
	d.Acquire("chat-a", "m1", now)
	d.Acquire("chat-b", "m1", now)
	d.Acquire("chat-c", "m1", now) // evicts least-recently-accessed chat-a
	if len(d.chats) != 2 {
		t.Errorf("chats = %d, want 2", len(d.chats))
	}
	assertEqual(t, "evicted chat fresh", d.Acquire("chat-a", "m1", now.Add(time.Second)), AcquireProcess)
}

func TestDeduperPruneExpiresEntries(t *testing.T) {
	now := time.Unix(1700000000, 0)
	d := NewDeduper(0, 0, time.Minute)
	assertEqual(t, "pre-prune", d.Acquire("chat1", "m1", now), AcquireProcess)
	assertEqual(t, "second message", d.Acquire("chat1", "m2", now), AcquireProcess)
	d.Mark("chat1", "m1", OutcomeSucceeded, now)
	d.Prune(now.Add(90 * time.Second))
	if c := d.chats["chat1"]; c == nil || len(c.entries) != 1 || len(c.order) != 1 || c.order[0] != "m2" {
		t.Fatalf("prune must drop the finished message from both lists and keep the running one: %+v", c)
	}
	assertEqual(t, "running message redelivered", d.Acquire("chat1", "m2", now.Add(90*time.Second)), AcquireDuplicate)
	d.Prune(now.Add(5 * time.Minute))
	if len(d.chats) != 0 {
		t.Errorf("chats after prune = %d, want 0", len(d.chats))
	}
	assertEqual(t, "post-prune redelivery", d.Acquire("chat1", "m1", now.Add(6*time.Minute)), AcquireProcess)
}

func TestDeduperConcurrentAcquire(t *testing.T) {
	d := NewDeduper(0, 0, 0)
	now := time.Now()
	done := make(chan AcquireResult, 32)
	for i := 0; i < 32; i++ {
		go func() { done <- d.Acquire("chat1", "race", now) }()
	}
	processes := 0
	for i := 0; i < 32; i++ {
		if r := <-done; r != AcquireDuplicate {
			processes++
		}
	}
	if processes > 2 {
		t.Errorf("processes = %d, want at most first delivery + one retry", processes)
	}
}

// ---- benchmark -------------------------------------------------------------

func BenchmarkNormalize(b *testing.B) {
	evt := msgEvent(groupJID(), userJID("628123456789"), false, &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String(".yt https://www.youtube.com/watch?v=dQw4w9WgXcQ a very long argument list to exercise real command parsing 1234567890"),
		},
	})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		env, decision, _ := Normalize(evt, defaultOpts)
		if decision != DecisionNext || env.Command != "yt" {
			b.Fatalf("unexpected normalize result: %d %q", decision, env.Command)
		}
	}
}

// BenchmarkNormalize stays here so -race still compiles it; the 5µs budget
// assertion lives in performance_test.go (//go:build !race) because race
// instrumentation inflates it ~12x.
// ---- revoke / antidelete (v1 utils.js:294,610-616) -------------------------

// TestNormalizeRevoke proves a member protocol REVOKE frame is classified as
// KindRevoke with the deleted message id, while the bot's own revoke is skipped.
func TestNormalizeRevoke(t *testing.T) {
	revoke := func(target string, fromMe bool) *waE2E.Message {
		return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
			Type: waE2E.ProtocolMessage_REVOKE.Enum(),
			Key:  &waCommon.MessageKey{ID: proto.String(target), RemoteJID: proto.String("12025550123@g.us")},
		}}
	}
	env, decision, reason := Normalize(msgEvent(groupJID(), userJID("628222"), false, revoke("ABC123", false)), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("revoke decision = %v (%s), want DecisionNext", decision, reason)
	}
	if env.Kind != KindRevoke || env.RevokeTargetID != "ABC123" {
		t.Fatalf("revoke env = kind %v target %q", env.Kind, env.RevokeTargetID)
	}
	// The bot's own revoke is skipped (v1 !is.me).
	if _, decision, _ := Normalize(msgEvent(groupJID(), userJID("628222"), true, revoke("ABC123", true)), defaultOpts); decision != DecisionSkip {
		t.Fatalf("from-me revoke decision = %v, want DecisionSkip", decision)
	}
}

// TestPreparePrivacyHelpers exercises HasPrivateWrapper / CloneAllowedLeaf: the
// antidelete privacy gate (view-once ANY wrapper incl. a quote; ephemeral).
func TestPreparePrivacyHelpers(t *testing.T) {
	img := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}
	vo := &waE2E.Message{ViewOnceMessage: &waE2E.FutureProofMessage{Message: img}}
	if !HasPrivateWrapper(vo) {
		t.Fatal("view-once wrapper must be detected")
	}
	eph := &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{Conversation: proto.String("x")}}}
	if !HasPrivateWrapper(eph) {
		t.Fatal("ephemeral wrapper must be detected")
	}
	// A view-once QUOTE disqualifies the frame too.
	quoted := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("halo"),
		ContextInfo: &waE2E.ContextInfo{QuotedMessage: vo},
	}}
	if !HasPrivateWrapper(quoted) {
		t.Fatal("a view-once quote must be detected")
	}
	plain := &waE2E.Message{Conversation: proto.String("halo")}
	if HasPrivateWrapper(plain) {
		t.Fatal("a plain conversation must not be private-wrapped")
	}
	// CloneAllowedLeaf: allowed leaf cloned, quote stripped; unsupported -> nil.
	withCtx := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("halo"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"a@s"}},
	}}
	got := CloneAllowedLeaf(withCtx)
	if got == nil || got.GetExtendedTextMessage().GetContextInfo() != nil {
		t.Fatalf("allowed leaf clone = %+v", got)
	}
	if withCtx.GetExtendedTextMessage().GetContextInfo() == nil {
		t.Fatal("the original frame must not be mutated")
	}
	if CloneAllowedLeaf(&waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{}}) != nil {
		t.Fatal("unsupported leaf must clone to nil")
	}
	if CloneAllowedLeaf(&waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}) == nil {
		t.Fatal("sticker leaf should be allowed")
	}
	if CloneAllowedLeaf(vo) == nil {
		t.Fatal("CloneAllowedLeaf itself does not judge privacy; the caller gates view-once")
	}
}

// ---- prefix contract: nil vs explicit-empty (v1 utils.js:10-17,240-264) ----

// TestPrefixNilVsEmptyContract proves the no-prefix contract: a nil Prefixes
// list defaults to ".", while an EXPLICIT empty list is no-prefix mode where
// only a KnownCommand promotes the first token. An unknown plain word stays
// prose (empty Command) so it cannot become a ghost command.
func TestPrefixNilVsEmptyContract(t *testing.T) {
	base := userJID("628123456789")

	// nil => default "."
	env, decision, _ := Normalize(msgEvent(base, base, false, &waE2E.Message{Conversation: proto.String(".menu")}),
		NormalizeOptions{})
	if decision != DecisionNext || env.Command != "menu" || env.Prefix != "." {
		t.Fatalf("nil prefixes: cmd=%q prefix=%q decision=%v, want menu/.", env.Command, env.Prefix, decision)
	}

	// explicit empty, no KnownCommand: nothing is a command.
	env, decision, _ = Normalize(msgEvent(base, base, false, &waE2E.Message{Conversation: proto.String("menu")}),
		NormalizeOptions{Prefixes: []string{}})
	if decision != DecisionNext || env.Command != "" || env.Prefix != "" {
		t.Fatalf("empty prefixes bare word: cmd=%q, want empty prose", env.Command)
	}

	// explicit empty + KnownCommand: known first token becomes a command.
	known := func(tok string) bool { return tok == "menu" || tok == "yt" }
	env, _, _ = Normalize(msgEvent(base, base, false, &waE2E.Message{Conversation: proto.String("MENU all")}),
		NormalizeOptions{Prefixes: []string{}, KnownCommand: known})
	if env.Command != "menu" || env.Prefix != "" || env.RawArgs != "all" {
		t.Fatalf("known no-prefix: cmd=%q prefix=%q args=%q, want menu//all", env.Command, env.Prefix, env.RawArgs)
	}
	// The recognized token is lowercased and the rest is argv-trimmed.
	if len(env.Args) != 1 || env.Args[0] != "all" {
		t.Fatalf("no-prefix args = %v, want [all]", env.Args)
	}

	// explicit empty + unknown plain word: stays prose (AI lane), not a ghost.
	env, _, _ = Normalize(msgEvent(base, base, false, &waE2E.Message{Conversation: proto.String("halo apa kabar")}),
		NormalizeOptions{Prefixes: []string{}, KnownCommand: known})
	if env.Command != "" || env.Prefix != "" {
		t.Fatalf("unknown bare word must stay prose, got cmd=%q", env.Command)
	}
}

// TestPrefixFromMeNoPrefixRequiresKnown proves a from-me self-command only runs
// in no-prefix mode when the token is known; an unknown bare word is skipped
// (never a from_me ghost command).
func TestPrefixFromMeNoPrefixRequiresKnown(t *testing.T) {
	base := userJID("628123456789")
	known := func(tok string) bool { return tok == "d" }
	opts := NormalizeOptions{Prefixes: []string{}, KnownCommand: known, AllowFromMeCommands: true}

	env, decision, _ := Normalize(msgEvent(base, base, true, &waE2E.Message{Conversation: proto.String("d")}), opts)
	if decision != DecisionNext || env.Command != "d" {
		t.Fatalf("from-me known no-prefix: cmd=%q decision=%v, want d/next", env.Command, decision)
	}
	if _, decision, reason := Normalize(msgEvent(base, base, true, &waE2E.Message{Conversation: proto.String("halo")}), opts); decision != DecisionSkip || reason != "from_me" {
		t.Fatalf("from-me unknown no-prefix = (%v,%s), want skip/from_me", decision, reason)
	}
}

// TestNormalizeStatusReplyKeepsRemoteJID proves a reply to a WhatsApp status
// (no quoted leaf, remoteJid=status@broadcast) keeps its identity so the AI turn
// can resolve the bot-posted status content by stanza id.
func TestNormalizeStatusReplyKeepsRemoteJID(t *testing.T) {
	sender := userJID("628123456789")
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("apa ini jir"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:  proto.String("3EB0AC2D6635F4F8CDA44B"),
			RemoteJID: proto.String("status@broadcast"),
		},
	}}
	env, decision, reason := Normalize(msgEvent(sender, sender, false, msg), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s), want next", decision, reason)
	}
	if env.Quoted == nil {
		t.Fatal("quoted = nil, want the status reply identity")
	}
	if env.Quoted.RemoteJID != StatusBroadcastJID {
		t.Errorf("RemoteJID = %q, want %q", env.Quoted.RemoteJID, StatusBroadcastJID)
	}
	if env.Quoted.StanzaID != "3EB0AC2D6635F4F8CDA44B" {
		t.Errorf("StanzaID = %q, want the status id", env.Quoted.StanzaID)
	}
	if env.Quoted.Text != "" || env.Quoted.Media.Kind != MediaNone {
		t.Errorf("quoted text=%q media=%v, want an empty, media-less status reply",
			env.Quoted.Text, env.Quoted.Media.Kind)
	}
}

// A message typed on a linked device carries that device's number, but the
// chat is still the same person.
func TestPrivateChatIgnoresTheSendersDevice(t *testing.T) {
	phone := types.JID{User: "6281200000001", Device: 62, Server: types.DefaultUserServer}
	lid := types.JID{User: "99", Device: 62, Server: types.HiddenUserServer}
	info := types.MessageInfo{MessageSource: types.MessageSource{Chat: lid.ToNonAD(), Sender: lid, SenderAlt: phone}}
	if got := canonicalChatJID(info, phone); got != "6281200000001@s.whatsapp.net" {
		t.Fatalf("chat = %q", got)
	}
}
