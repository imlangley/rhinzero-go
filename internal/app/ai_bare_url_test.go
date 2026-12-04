package app

import (
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// TestAIParityBareURLTrustedAndReaction proves a bare downloader link in the
// current or quoted bubble reaches the trusted source list and reaction
// routing, not only explicit http(s) URLs. A removed platform (Twitch) stays
// extractable but must not route to a downloader.
func TestAIParityBareURLTrustedAndReaction(t *testing.T) {
	env := ingest.Envelope{
		URLs:   []string{"https://youtu.be/current"},
		Quoted: &ingest.QuotedMessage{Text: "lihat https://twitch.tv/quoted dan example.com/path"},
	}
	got := trustedSourceURLs(env)
	want := []string{"https://youtu.be/current", "https://twitch.tv/quoted", "https://example.com/path"}
	if len(got) != len(want) {
		t.Fatalf("trusted URLs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("trusted[%d] = %q, want %q", i, got[i], want[i])
		}
	}

	for _, raw := range got[:1] {
		cmd, ok := reactionDownloadRoute(raw)
		if !ok || cmd == "" {
			t.Fatalf("reactionDownloadRoute(%q) = %q,%v", raw, cmd, ok)
		}
	}
	// Twitch support was removed: the URL is still extracted generically, but
	// the reaction must not route it to a downloader.
	if cmd, ok := reactionDownloadRoute(got[1]); ok || cmd != "" {
		t.Fatalf("removed platform routed: %q -> %q,%v", got[1], cmd, ok)
	}
}

func TestAIParityBareURLRuntimeOffered(t *testing.T) {
	fx := matrixFixtures(t)
	for _, quoted := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "quote"}[quoted], func(t *testing.T) {
			a, _, media, runner := matrixDownloadApp(t, fx)
			p := bridgeWireAction(t, a, bridgeActionCall(t, "action_yt", `{"url":"https://youtu.be/AbC"}`))
			event := dmEvent("bare-runtime", passiveChat, passiveUser, ".rhin download youtu.be/AbC")
			if quoted {
				event.Message = passiveQuoted(".rhin download", &waE2E.Message{Conversation: proto.String("youtu.be/AbC")})
			}
			bridgeDispatch(t, a, event)
			if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_yt") || runner.count() != 1 || media.countKind("video") != 1 {
				t.Fatal("bare URL did not reach offered action and real download queue")
			}
		})
	}
}

func TestAIParityBareURLReactionSkipsPseudoHosts(t *testing.T) {
	env := ingest.Envelope{
		Quoted: &ingest.QuotedMessage{Text: "user@example.com 192.168.1.1/admin localhost/a server.local/b"},
	}
	if got := trustedSourceURLs(env); len(got) != 0 {
		t.Fatalf("pseudo hosts trusted: %v", got)
	}
}
