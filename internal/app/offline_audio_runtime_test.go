package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func audioDMEvent(id, chat, sender string, seconds uint32) *events.Message {
	chatJID, _ := types.ParseJID(chat)
	senderJID, _ := types.ParseJID(sender)
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID, IsFromMe: false},
			ID:            id,
			PushName:      "tester",
			Timestamp:     time.Unix(1700000000, 0),
		},
		Message: &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
			Mimetype:   proto.String("audio/ogg; codecs=opus"),
			PTT:        proto.Bool(true),
			Seconds:    proto.Uint32(seconds),
			FileLength: proto.Uint64(16),
		}},
	}
}

func wireOfflineAudio(t *testing.T, a *App, data []byte, transcriber func(context.Context, ingest.Envelope, []byte) (string, error)) {
	t.Helper()
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.pending.transcribeAudio = transcriber
	a.mu.Unlock()
	if deps == nil {
		t.Fatal("runtime did not wire command deps")
	}
	deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return data, "audio/ogg; codecs=opus", nil
	}
}

func offlineUserTexts(p *offlineCaptureProvider) string {
	var out strings.Builder
	for _, req := range p.reqs {
		for _, msg := range req.Messages {
			if msg.Role == ai.RoleUser {
				out.WriteString(msg.Text)
			}
		}
	}
	return out.String()
}

// TestOfflineVoiceNoteTranscriptReachesAI proves the runtime path transcribes
// the voice note before the offline AI turn, with the transcript as prompt text.
func TestOfflineVoiceNoteTranscriptReachesAI(t *testing.T) {
	a, replies := e2eApp(t)
	p := &offlineCaptureProvider{reply: "siap, gua tangkep"}
	wireOfflineProvider(t, a, p)
	seedOffline(t, a, 10)

	payload := []byte("OggS-fake-audio")
	wireOfflineAudio(t, a, payload, func(_ context.Context, _ ingest.Envelope, data []byte) (string, error) {
		if string(data) != string(payload) {
			t.Errorf("transcriber data = %q, want voice note bytes", data)
		}
		return "tolong ringkas rekaman ini", nil
	})
	chat, sender := "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net"
	if got := a.HandleInboundMessage(context.Background(), audioDMEvent("OFF-AUDIO-OK", chat, sender, 2)); got != dispatch.ResultOK {
		t.Fatalf("offline voice note dispatch = %v, want OK", got)
	}
	if len(p.reqs) != 1 || !strings.Contains(offlineUserTexts(p), "tolong ringkas rekaman ini") {
		t.Fatalf("offline provider requests = %d, text = %q", len(p.reqs), offlineUserTexts(p))
	}
	if len(replies.texts) != 1 || replies.texts[0] != p.reply {
		t.Fatalf("offline replies = %q, want %q", replies.texts, p.reply)
	}
}

// TestOfflineVoiceNoteBadAudioIsUsage proves a real helper rejection reaches
// the shared usage path: one hint, full refund, no AI turn.
func TestOfflineVoiceNoteBadAudioIsUsage(t *testing.T) {
	a, replies := e2eApp(t)
	p := &offlineCaptureProvider{reply: "must not be sent"}
	wireOfflineProvider(t, a, p)
	seedOffline(t, a, 10)

	wireOfflineAudio(t, a, []byte("plain text"), func(ctx context.Context, env ingest.Envelope, data []byte) (string, error) {
		a.mu.Lock()
		deps := a.pending.cmdDeps
		a.mu.Unlock()
		return commands.TranscribeOfflineAudio(ctx, deps, env, data)
	})
	chat, sender := "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net"
	if got := a.HandleInboundMessage(context.Background(), audioDMEvent("OFF-AUDIO-BAD", chat, sender, 2)); got != dispatch.ResultOK {
		t.Fatalf("bad offline audio dispatch = %v, want OK (usage)", got)
	}
	if len(p.reqs) != 0 || len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "belum bisa denger") {
		t.Fatalf("provider=%d replies=%q, want 0 and one transcribe hint", len(p.reqs), replies.texts)
	}
	var refunded, committed int
	if err := a.Store.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE status = 'refunded' AND refunded = 1`).Scan(&refunded); err != nil {
		t.Fatalf("refund query: %v", err)
	}
	if err := a.Store.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE status = 'committed'`).Scan(&committed); err != nil {
		t.Fatalf("commit query: %v", err)
	}
	if refunded != 1 || committed != 0 {
		t.Fatalf("refunded/committed = %d/%d, want 1/0", refunded, committed)
	}
}

// TestOfflineVoiceNoteProviderFailureRetainsContract proves a real provider
// error never reaches AI: the lease is refunded and the frame fails loudly.
func TestOfflineVoiceNoteProviderFailureRetainsContract(t *testing.T) {
	a, _ := e2eApp(t)
	p := &offlineCaptureProvider{reply: "must not be sent"}
	wireOfflineProvider(t, a, p)
	seedOffline(t, a, 10)

	wireOfflineAudio(t, a, []byte("OggS-fake"), func(context.Context, ingest.Envelope, []byte) (string, error) {
		return "", errors.New("provider down")
	})
	chat, sender := "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net"
	if got := a.HandleInboundMessage(context.Background(), audioDMEvent("OFF-AUDIO-FAIL", chat, sender, 2)); got != dispatch.ResultFailed {
		t.Fatalf("failed offline audio dispatch = %v, want Failed", got)
	}
	if len(p.reqs) != 0 {
		t.Fatalf("provider calls = %d, want 0", len(p.reqs))
	}
	var refunded int
	if err := a.Store.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE status = 'refunded' AND refunded = 1`).Scan(&refunded); err != nil {
		t.Fatalf("refund query: %v", err)
	}
	if refunded != 1 {
		t.Fatalf("refunded = %d, want 1", refunded)
	}
}
