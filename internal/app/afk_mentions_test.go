// afk_mentions_test.go — AFK-back native mention delivery (v1
// interactive.js:983-991).
package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

func afkWiring(deps *commands.Deps) *pendingWiring { return &pendingWiring{cmdDeps: deps} }

// TestSendAFKBackNativeMention proves the returning sender is tagged natively
// with the same canonical userpart the text shows, plus the readable PushName.
func TestSendAFKBackNativeMention(t *testing.T) {
	lister := &matrixGroupLister{}
	a := &App{}
	env := ingest.Envelope{
		MessageID: "m1", ChatJID: "1203@g.us", IsGroup: true,
		SenderJID: "6287898081972@s.whatsapp.net", PushName: "Budi",
	}
	a.sendAFKBack(context.Background(), afkWiring(&commands.Deps{GroupLister: lister}), env, (11*60+49)*1000)

	if len(lister.sent) != 1 || len(lister.sent[0]) != 1 || lister.sent[0][0] != "6287898081972@s.whatsapp.net" {
		t.Fatalf("mentions = %v", lister.sent)
	}
	out := lister.texts[0]
	for _, want := range []string{"Budi (@6287898081972)", "11 mnt 49 dtk"} {
		if !strings.Contains(out, want) {
			t.Fatalf("afk-back text missing %q: %q", want, out)
		}
	}
}

// TestSendAFKBackUsesWireAddress proves a LID-addressed group tags the LID and
// never echoes the paired PN; a device suffix is stripped from a PN address.
func TestSendAFKBackUsesWireAddress(t *testing.T) {
	lister := &matrixGroupLister{}
	a := &App{}
	env := ingest.Envelope{
		MessageID: "m2", ChatJID: "1203@g.us", IsGroup: true,
		SenderJID: "6287898081972@s.whatsapp.net", SenderAddress: "abc123@lid",
	}
	a.sendAFKBack(context.Background(), afkWiring(&commands.Deps{GroupLister: lister}), env, 1000)
	if len(lister.sent) != 1 || lister.sent[0][0] != "abc123@lid" {
		t.Fatalf("lid mention = %v", lister.sent)
	}
	if !strings.Contains(lister.texts[0], "@abc123") || strings.Contains(lister.texts[0], "6287898081972") {
		t.Fatalf("LID notice leaked the paired PN: %q", lister.texts[0])
	}

	lister = &matrixGroupLister{}
	env.SenderAddress = "6287898081972:9@s.whatsapp.net"
	a.sendAFKBack(context.Background(), afkWiring(&commands.Deps{GroupLister: lister}), env, 1000)
	if len(lister.sent) != 1 || lister.sent[0][0] != "6287898081972@s.whatsapp.net" {
		t.Fatalf("device mention = %v", lister.sent)
	}
	if strings.Contains(lister.texts[0], ":9") {
		t.Fatalf("device suffix leaked: %q", lister.texts[0])
	}
}

// TestSendAFKBackPlainFallback proves a missing mention surface falls back to a
// readable name and never a fake @digits handle.
func TestSendAFKBackPlainFallback(t *testing.T) {
	media := &afkPlainMedia{}
	a := &App{}
	env := ingest.Envelope{
		MessageID: "m3", ChatJID: "1203@g.us", IsGroup: true,
		SenderJID: "6287898081972@s.whatsapp.net", PushName: "Budi",
	}
	a.sendAFKBack(context.Background(), afkWiring(&commands.Deps{Media: media}), env, 1000)
	if len(media.texts) != 1 {
		t.Fatalf("replies = %v", media.texts)
	}
	out := media.texts[0]
	if !strings.Contains(out, "Budi balik lagi") {
		t.Fatalf("plain fallback = %q", out)
	}
	if strings.Contains(out, "@") || strings.Contains(out, "6287898081972") {
		t.Fatalf("plain fallback leaked a handle/number: %q", out)
	}
}

// afkPlainMedia is the minimal Media + ReplyMessenger seam for the fallback.
type afkPlainMedia struct{ texts []string }

func (m *afkPlainMedia) SendSticker(context.Context, string, string, []byte) error { return nil }
func (m *afkPlainMedia) SendImage(context.Context, string, string, string, []byte) error {
	return nil
}
func (m *afkPlainMedia) SendVideo(context.Context, string, string, string, []byte) error {
	return nil
}
func (m *afkPlainMedia) SendAudio(context.Context, string, string, []byte, bool) error { return nil }
func (m *afkPlainMedia) ReplyText(_ context.Context, _, _, _, text string) error {
	m.texts = append(m.texts, text)
	return nil
}
func (m *afkPlainMedia) React(context.Context, string, string, string) error { return nil }
func (m *afkPlainMedia) RevokeMessage(context.Context, string, string, string) error {
	return nil
}
func (m *afkPlainMedia) Send(context.Context, string, *waE2E.Message) error { return nil }

type afkErrLister struct {
	calls int
	err   error
}

func (l *afkErrLister) ListGroups(context.Context) ([]commands.GroupSummary, error) {
	return nil, nil
}
func (l *afkErrLister) GroupInfo(context.Context, string, string) (commands.GroupDetail, error) {
	return commands.GroupDetail{}, nil
}
func (l *afkErrLister) GroupMembers(context.Context, string) ([]string, error) { return nil, nil }
func (l *afkErrLister) LeaveGroup(context.Context, string) error               { return nil }
func (l *afkErrLister) SendMentions(context.Context, string, string, string, string, []string) error {
	l.calls++
	return l.err
}

// TestSendAFKBackSendFailureIsNotReplayed proves a failed mention send is not
// retried through the plain reply path (no replay after an ambiguous send).
func TestSendAFKBackSendFailureIsNotReplayed(t *testing.T) {
	lister := &afkErrLister{err: errors.New("ambiguous send")}
	reply := &afkPlainMedia{}
	a := &App{}
	env := ingest.Envelope{MessageID: "m4", ChatJID: "1203@g.us", IsGroup: true, SenderJID: "6281@s.whatsapp.net"}
	a.sendAFKBack(context.Background(), afkWiring(&commands.Deps{GroupLister: lister, Media: reply}), env, 1000)
	if lister.calls != 1 {
		t.Fatalf("send calls = %d, want 1 (no retry)", lister.calls)
	}
	if len(reply.texts) != 0 {
		t.Fatalf("failure replayed as plain reply: %v", reply.texts)
	}
}
