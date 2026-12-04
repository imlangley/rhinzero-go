package app

import (
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

const (
	reactionFixtureChat    = "6282223334444@s.whatsapp.net"
	reactionFixtureAuthor  = "6281111111111@s.whatsapp.net"
	reactionFixtureReactor = "6281999999999@s.whatsapp.net"
	reactionFixtureTime    = 1700000000
)

// reactionFixture remembers one target leaf, then normalizes a reaction on it.
// An empty text builds a caption-less image leaf, so resolveText-equivalent
// extraction sees no text.
func reactionFixture(t *testing.T, emoji, text string) (ingest.Envelope, *reactionTargetCache) {
	t.Helper()
	now := time.Unix(reactionFixtureTime, 0)
	chatJID, _ := types.ParseJID(reactionFixtureChat)
	authorJID, _ := types.ParseJID(reactionFixtureAuthor)
	leaf := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}
	if text != "" {
		leaf = &waE2E.Message{Conversation: proto.String(text)}
	}
	target := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chatJID, Sender: authorJID},
			ID:            "target-1",
			Timestamp:     now,
		},
		Message: leaf,
	}
	targetEnv, decision, reason := ingest.Normalize(target, ingest.NormalizeOptions{AllowFromMeCommands: true})
	if decision != ingest.DecisionNext {
		t.Fatalf("normalize target = %v (%s), want DecisionNext", decision, reason)
	}
	cache := newReactionTargetCache()
	cache.remember(targetEnv.ChatJID, reactionFixtureChat, targetEnv.MessageID, targetEnv.SenderJID, false, leaf, now)

	env, decision, reason := ingest.Normalize(reactionEvent("react-1", reactionFixtureChat, reactionFixtureReactor, "target-1", emoji), ingest.NormalizeOptions{})
	if decision != ingest.DecisionNext {
		t.Fatalf("normalize reaction = %v (%s), want DecisionNext", decision, reason)
	}
	return env, cache
}

func TestReactionRouteAdditionalEmoji(t *testing.T) {
	cases := []struct{ emoji, command string }{
		{"🌐", "translate"},
		{"🆔", "translate"},
		{"🦶", "kick"},
		{"🦵", "kick"},
		{"🦵🏻", "kick"},
		{"🦵🏼", "kick"},
		{"🦵🏽", "kick"},
		{"🦵🏾", "kick"},
		{"🦵🏿", "kick"},
		{"🦿", "kick"},
		{"🦶🏼", "kick"},
		{"🦶🏽", "kick"},
		{"🦶🏾", "kick"},
		{"🦶🏿", "kick"},
		{"🟥", "merahkan"},
		{"🟧", "orenkan"},
		{"🟨", "kuningkan"},
		{"🟩", "hijaukan"},
		{"🟦", "birukan"},
		{"🟪", "ungukan"},
		{"⬛", "hitamkan"},
		{"⬜", "putihkan"},
		{"🟫", "gelapkan"},
		{"🙂", ""},
	}
	for _, tc := range cases {
		cmd, args := reactionRoute(tc.emoji)
		if cmd != tc.command || args != "" {
			t.Errorf("%s: route = (%q, %q), want (%q, \"\")", tc.emoji, cmd, args, tc.command)
		}
	}
}

func TestPrepareReactionTranslate(t *testing.T) {
	env, cache := reactionFixture(t, "🌐", "hello world")
	got, ok := (&App{}).prepareReaction(env, cache, time.Unix(reactionFixtureTime, 0))
	if !ok {
		t.Fatal("translate reaction was dropped")
	}
	want := "Terjemahkan ke bahasa indonesia\n\nhello world"
	if got.Command != "rhin" || got.RawArgs != want {
		t.Fatalf("translate route = (%q, %q), want (%q, %q)", got.Command, got.RawArgs, "rhin", want)
	}
	if strings.Join(got.Args, " ") != "Terjemahkan ke bahasa indonesia hello world" {
		t.Fatalf("translate args = %q", got.Args)
	}
	if got.RawText != "hello world" || got.Quoted == nil || got.Quoted.Participant != reactionFixtureAuthor {
		t.Fatalf("translate provenance = (%q, %+v), want target text and author", got.RawText, got.Quoted)
	}

	env, cache = reactionFixture(t, "🌐", "")
	if _, ok := (&App{}).prepareReaction(env, cache, time.Unix(reactionFixtureTime, 0)); ok {
		t.Fatal("translate reaction with empty target text must be dropped (v1 !t early return)")
	}
}

func TestPrepareReactionBurikAndBlurStayDistinct(t *testing.T) {
	for _, tc := range []struct{ emoji, command string }{{"🧱", "burik"}, {"🌫", "blur"}} {
		env, cache := reactionFixture(t, tc.emoji, "")
		got, ok := (&App{}).prepareReaction(env, cache, time.Unix(reactionFixtureTime, 0))
		if !ok || got.Command != tc.command {
			t.Fatalf("%s resolved to %q, admitted=%v; want %q", tc.emoji, got.Command, ok, tc.command)
		}
		if got.Quoted == nil || got.Quoted.StanzaID != "target-1" || got.Quoted.Participant != reactionFixtureAuthor {
			t.Fatalf("%s lost its trusted target: %+v", tc.emoji, got.Quoted)
		}
	}
}

func TestPrepareReactionKickUsesReactor(t *testing.T) {
	for _, text := range []string{"target text", ""} {
		env, cache := reactionFixture(t, "🦵🏽", text)
		got, ok := (&App{}).prepareReaction(env, cache, time.Unix(reactionFixtureTime, 0))
		if !ok {
			t.Fatalf("kick reaction with text=%q was dropped", text)
		}
		if got.Command != "kick" {
			t.Fatalf("command = %q, want kick", got.Command)
		}
		if len(got.Args) != 1 || got.Args[0] != reactionFixtureReactor || got.RawArgs != reactionFixtureReactor {
			t.Fatalf("kick target = %q / %q, want reactor %s", got.Args, got.RawArgs, reactionFixtureReactor)
		}
		if got.Quoted == nil || got.Quoted.Participant != reactionFixtureAuthor {
			t.Fatalf("kick quote = %+v, want target author %s", got.Quoted, reactionFixtureAuthor)
		}
	}
}

// TestReactionTargetLeafRefusesUnwrappedPrivate is the privacy regression for
// the reaction-target cache: whatsmeow delivers evt.Message already unwrapped,
// so the old HasPrivateWrapper(evt.Message) check cached a private leaf. The
// guard must refuse view-once and ephemeral frames through the merged
// environment and the raw chain.
func TestReactionTargetLeafRefusesUnwrappedPrivate(t *testing.T) {
	chat, _ := types.ParseJID(reactionFixtureChat)
	sender, _ := types.ParseJID(reactionFixtureAuthor)
	event := func(leaf *waE2E.Message, raw *waE2E.Message, viewOnce, ephemeral bool) *events.Message {
		return &events.Message{
			Info: types.MessageInfo{
				MessageSource: types.MessageSource{Chat: chat, Sender: sender},
				ID:            "target-1",
			},
			Message:     leaf,
			RawMessage:  raw,
			IsViewOnce:  viewOnce,
			IsEphemeral: ephemeral,
		}
	}
	viewOnceWrap := func(m *waE2E.Message) *waE2E.Message {
		return &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: m}}
	}
	ephemeralWrap := func(m *waE2E.Message) *waE2E.Message {
		return &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: m}}
	}

	cases := []struct {
		name string
		evt  *events.Message
		want bool
	}{
		{"ordinary", event(&waE2E.Message{Conversation: proto.String("hi")}, nil, false, false), true},
		{"legacy wrapped view-once", event(viewOnceWrap(&waE2E.Message{Conversation: proto.String("hi")}), nil, false, false), false},
		{"unwrapped view-once", event(&waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}, viewOnceWrap(&waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}), true, false), false},
		{"unwrapped ephemeral", event(&waE2E.Message{Conversation: proto.String("hi")}, ephemeralWrap(&waE2E.Message{Conversation: proto.String("hi")}), false, true), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env, decision, reason := ingest.Normalize(tc.evt, ingest.NormalizeOptions{AllowFromMeCommands: true})
			if decision != ingest.DecisionNext {
				t.Fatalf("normalize = %d (%s), want next", decision, reason)
			}
			got := reactionTargetLeaf(env, tc.evt)
			if (got != nil) != tc.want {
				t.Fatalf("retainable = %v, want %v", got != nil, tc.want)
			}
		})
	}
}
