package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"github.com/imlangley/rhinzero-go/internal/store"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func stickerEvent(id, chat, sender string, group bool, ci *waE2E.ContextInfo) *events.Message {
	var evt *events.Message
	if group {
		evt = groupEvent(id, chat, sender, "")
	} else {
		evt = dmEvent(id, chat, sender, "")
	}
	evt.Message = &waE2E.Message{StickerMessage: &waE2E.StickerMessage{ContextInfo: ci}}
	return evt
}

func quotedCtx(participant string) *waE2E.ContextInfo {
	return &waE2E.ContextInfo{
		StanzaID:      proto.String("bot-sticker"),
		Participant:   proto.String(participant),
		QuotedMessage: &waE2E.Message{Conversation: proto.String("bot")},
	}
}

// stickerApp boots the headless app with a bot identity and a per-chat pack
// cache seam, returning the recording no-recapture sender.
func stickerApp(t *testing.T) (*App, *followUpSenderFake, *followUpStoreFake) {
	t.Helper()
	a, _ := moderationTestApp(t)
	a.pending.cmdDeps.BotJID = "628123456789@s.whatsapp.net"
	a.pending.botLID = "998877@lid"
	store := &followUpStoreFake{
		candidates: []pack.FollowUpCandidate{{Hash: "hash"}},
		sticker:    []byte("webp"),
	}
	a.followUp.store = store
	sender := &followUpSenderFake{}
	a.Dispatcher.Reply = sender
	return a, sender, store
}

func TestStickerReplyDMSendsOneQuotedStickerAndDedupe(t *testing.T) {
	a, sender, store := stickerApp(t)
	ctx := context.Background()
	chat := "6282223334444@s.whatsapp.net"
	senderJID := "6281111111111@s.whatsapp.net"
	evt := stickerEvent("sticker-dm", chat, senderJID, false, nil)

	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultOK {
		t.Fatalf("sticker DM result = %v, want OK", got)
	}
	calls := sender.snapshot()
	if len(calls) != 1 || calls[0].kind != "sticker" {
		t.Fatalf("calls = %+v, want one sticker send", calls)
	}
	if calls[0].chat != chat || calls[0].quote != "sticker-dm" || string(calls[0].webp) != "webp" {
		t.Fatalf("send = %+v", calls[0])
	}
	quoted, ok := sender.replyEnvelope()
	if !ok || quoted.ChatJID != chat || quoted.MessageID != "sticker-dm" || quoted.SenderJID != senderJID {
		t.Fatalf("sticker reply quote envelope = %+v ok=%v", quoted, ok)
	}
	for _, c := range store.chatCalls() {
		if c != chat {
			t.Fatalf("store scope = %q, want current chat only", c)
		}
	}
	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if len(sender.snapshot()) != 1 {
		t.Fatal("redelivery sent a second sticker")
	}
}

// busyStickerReply records sticker sends (embedded fake) and signals each text
// so the saturated path can be awaited without polling.
type busyStickerReply struct {
	followUpSenderFake
	texts chan string
}

func (r *busyStickerReply) ReplyText(_ context.Context, _, _, _, text string) error {
	select {
	case r.texts <- text:
	default:
	}
	return nil
}

// TestStickerReplySaturatedOrdinaryBusyNoEffect proves the passive sticker frame
// can never block the serial WA stream: with the media lane full it gets ONE
// bounded busy reply, sends no cached sticker and takes no credit lease; a
// redelivery is terminal and a later control command still runs.
func TestStickerReplySendsSoundWhenTheStickerHasOne(t *testing.T) {
	a, sender, store := stickerApp(t)
	store.candidates = []pack.FollowUpCandidate{{Hash: "hash", SoundKey: "key"}}
	store.soundWebP = []byte("sound-webp")
	store.sound = pack.SoundSticker{Audio: []byte("opus"), DurationMS: 1200, Waveform: make([]byte, 64)}
	evt := stickerEvent("sticker-sound", "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net", false, nil)
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
		t.Fatalf("result = %v, want OK", got)
	}
	if calls := sender.snapshot(); len(calls) != 1 || calls[0].kind != "sound" {
		t.Fatalf("sends = %+v, want one sound sticker", calls)
	}
}

func TestStickerReplySaturatedOrdinaryBusyNoEffect(t *testing.T) {
	a, _, _ := stickerApp(t)
	reply := &busyStickerReply{texts: make(chan string, 8)}
	a.Dispatcher.Reply = reply
	a.mu.Lock()
	a.sched = newScheduler(context.Background(), a.Logger)
	a.mu.Unlock()

	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{}, schedOrdinaryWorkers)
	block := func(context.Context) { started <- struct{}{}; <-release }
	for i := 0; i < schedOrdinaryWorkers; i++ {
		a.sched.enqueue(a.sched.ordinary, block)
	}
	for i := 0; i < schedOrdinaryWorkers; i++ {
		<-started
	}
	for i := 0; i < schedOrdinaryCap; i++ {
		a.sched.enqueue(a.sched.ordinary, func(context.Context) {})
	}

	chat := "6282223334444@s.whatsapp.net"
	senderJID := "6281111111111@s.whatsapp.net"
	if _, err := a.Store.GetOrCreateProfile(context.Background(), senderJID, "Tester"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	evt := stickerEvent("sticker-busy", chat, senderJID, false, nil)
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
		t.Fatalf("admit = %v, want OK", got)
	}
	select {
	case text := <-reply.texts:
		if !strings.Contains(text, "lagi ramai") {
			t.Fatalf("saturated sticker reply = %q, want the busy notice", text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("saturated sticker frame produced no busy reply")
	}
	if sends := reply.snapshot(); len(sends) != 0 {
		t.Fatalf("saturated sticker frame sent %+v, want none", sends)
	}
	if rows := passiveLedger(t, a); len(rows) != 0 {
		t.Fatalf("saturated sticker frame took %d credit leases", len(rows))
	}

	// Redelivery is terminal: no second reply and no sticker.
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if n := passiveCommandCount(t, a, senderJID); n != 0 {
		t.Fatalf("saturated sticker frame counted %d commands", n)
	}

	// Control stays responsive while the ordinary lane is still full.
	if got := a.HandleInboundMessage(context.Background(), dmEvent("menu-after-sticker", chat, senderJID, ".menu")); got != dispatch.ResultOK {
		t.Fatalf(".menu admit = %v, want OK", got)
	}
	select {
	case text := <-reply.texts:
		if strings.Contains(text, "lagi ramai") {
			t.Fatalf("control .menu got the busy notice: %q", text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal(".menu never replied while the ordinary lane stayed full")
	}
	if sends := reply.snapshot(); len(sends) != 0 {
		t.Fatalf("sticker sends after busy/control = %+v", sends)
	}
	if rows := passiveLedger(t, a); len(rows) != 0 {
		t.Fatalf("credit leases after busy/control = %d", len(rows))
	}
}

func TestStickerReplyGroupOwnBotIdentity(t *testing.T) {
	for _, tc := range []struct {
		name string
		ci   *waE2E.ContextInfo
	}{
		{"own PN device", quotedCtx("628123456789:12@s.whatsapp.net")},
		{"own PN alt", quotedCtx("628123456789@s.whatsapp.net")},
		{"own LID", quotedCtx("998877@lid")},
		{"own mention", &waE2E.ContextInfo{MentionedJID: []string{"628123456789@s.whatsapp.net"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, sender, _ := stickerApp(t)
			chat := "6282223334444@g.us"
			evt := stickerEvent("sticker-"+tc.name, chat, "6281111111111@s.whatsapp.net", true, tc.ci)
			if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
				t.Fatalf("result = %v, want OK", got)
			}
			if len(sender.snapshot()) != 1 {
				t.Fatalf("sends = %+v, want one", sender.snapshot())
			}
		})
	}
}

func TestStickerReplyGroupRejectsUnverifiedIdentity(t *testing.T) {
	for _, tc := range []struct {
		name   string
		botJID string
		botLID string
		ci     *waE2E.ContextInfo
	}{
		{"lid digit spoof", "628123456789@s.whatsapp.net", "998877@lid", quotedCtx("998877@s.whatsapp.net")},
		{"stranger quote", "628123456789@s.whatsapp.net", "998877@lid", quotedCtx("628999999999@s.whatsapp.net")},
		{"no bot identity", "", "", quotedCtx("628123456789@s.whatsapp.net")},
		{"stranger mention", "628123456789@s.whatsapp.net", "998877@lid", &waE2E.ContextInfo{MentionedJID: []string{"628999999999@s.whatsapp.net"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, sender, _ := stickerApp(t)
			a.pending.cmdDeps.BotJID = tc.botJID
			a.pending.botLID = tc.botLID
			evt := stickerEvent("sticker-"+tc.name, "6282223334444@g.us", "6281111111111@s.whatsapp.net", true, tc.ci)
			if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
				t.Fatalf("result = %v, want OK", got)
			}
			if len(sender.snapshot()) != 0 {
				t.Fatalf("unverified identity sent %+v", sender.snapshot())
			}
		})
	}
}

func TestStickerReplyRejectsNonStickerAndFromMe(t *testing.T) {
	a, sender, _ := stickerApp(t)
	chat := "6282223334444@s.whatsapp.net"
	senderJID := "6281111111111@s.whatsapp.net"

	a.HandleInboundMessage(context.Background(), dmEvent("not-sticker", chat, senderJID, "halo"))
	self := stickerEvent("from-me", chat, "628123456789@s.whatsapp.net", false, nil)
	self.Info.IsFromMe = true
	a.HandleInboundMessage(context.Background(), self)
	if len(sender.snapshot()) != 0 {
		t.Fatalf("ineligible frames sent %+v", sender.snapshot())
	}
}

func TestStickerReplySuppressesAutoAI(t *testing.T) {
	a, _, _ := stickerApp(t)
	reply := &stickerReplyCapture{}
	a.Dispatcher.Reply = reply
	if err := a.ConfigMgr.Update(func(c *config.FileConfig) error {
		c.Cfg.AIInteractive.Private = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	evt := stickerEvent("sticker-ai", "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net", false, nil)
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
		t.Fatalf("result = %v, want OK", got)
	}
	if len(reply.followUpSenderFake.snapshot()) != 1 {
		t.Fatalf("sticker sends = %+v, want one (auto-AI must not win)", reply.followUpSenderFake.snapshot())
	}
	if texts := reply.snapshot(); len(texts) != 0 {
		t.Fatalf("AI reply leaked for a sticker frame: %v", texts)
	}
}

type stickerReplyCapture struct {
	followUpSenderFake
	capMu sync.Mutex
	texts []string
}

func (c *stickerReplyCapture) ReplyText(_ context.Context, _, _, _, text string) error {
	c.capMu.Lock()
	defer c.capMu.Unlock()
	c.texts = append(c.texts, text)
	return nil
}

func (c *stickerReplyCapture) snapshot() []string {
	c.capMu.Lock()
	defer c.capMu.Unlock()
	return append([]string(nil), c.texts...)
}

func TestStickerReplyNoCandidateAndBlockedGates(t *testing.T) {
	t.Run("no candidate is silent", func(t *testing.T) {
		a, sender, store := stickerApp(t)
		store.candidates = nil
		evt := stickerEvent("sticker-none", "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net", false, nil)
		if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
			t.Fatalf("result = %v, want OK", got)
		}
		if len(sender.snapshot()) != 0 {
			t.Fatal("sent without a cached candidate")
		}
	})
	t.Run("private mode blocks", func(t *testing.T) {
		a, sender, _ := stickerApp(t)
		a.Dispatcher.Config = func() bool { return false }
		evt := stickerEvent("sticker-private", "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net", false, nil)
		a.HandleInboundMessage(context.Background(), evt)
		if len(sender.snapshot()) != 0 {
			t.Fatal("private mode bypassed")
		}
	})
	t.Run("group mute blocks", func(t *testing.T) {
		a, sender, _ := stickerApp(t)
		chat := "6282223334444@g.us"
		if err := a.Store.SetGroupFeature(context.Background(), chat, func(f *store.GroupFeatures) { f.Mute = true }); err != nil {
			t.Fatal(err)
		}
		evt := stickerEvent("sticker-mute", chat, "6281111111111@s.whatsapp.net", true, quotedCtx("628123456789@s.whatsapp.net"))
		a.HandleInboundMessage(context.Background(), evt)
		if len(sender.snapshot()) != 0 {
			t.Fatal("group mute bypassed")
		}
	})
}

func TestStickerReplyScheduledLaneJoins(t *testing.T) {
	a, sender, _ := stickerApp(t)
	sched := newScheduler(context.Background(), discardLogger())
	a.sched = sched
	evt := stickerEvent("sticker-sched", "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net", false, nil)
	if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
		t.Fatalf("admission result = %v, want OK", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(sender.snapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(sender.snapshot()) != 1 {
		t.Fatalf("scheduled sends = %+v, want one", sender.snapshot())
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := sched.close(closeCtx); err != nil {
		t.Fatalf("scheduler close: %v", err)
	}
}

func TestStickerReplyCancellationAndRetrySemantics(t *testing.T) {
	t.Run("cancelled before send", func(t *testing.T) {
		a, sender, _ := stickerApp(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		evt := stickerEvent("sticker-cancel", "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net", false, nil)
		if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultFailed {
			t.Fatalf("result = %v, want Failed", got)
		}
		if len(sender.snapshot()) != 0 {
			t.Fatal("sent after cancellation")
		}
	})
	t.Run("pre-send failure retries once", func(t *testing.T) {
		a, sender, store := stickerApp(t)
		store.candidateErr = errors.New("cache read failed")
		evt := stickerEvent("sticker-retry", "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net", false, nil)
		ctx := context.Background()
		if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultFailed {
			t.Fatalf("first result = %v, want Failed", got)
		}
		if len(sender.snapshot()) != 0 {
			t.Fatal("sent on a pre-send failure")
		}
		store.candidateErr = nil
		if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultOK {
			t.Fatalf("retry result = %v, want OK", got)
		}
		if len(sender.snapshot()) != 1 {
			t.Fatalf("retry sends = %d, want 1", len(sender.snapshot()))
		}
	})
	t.Run("ambiguous send error is terminal", func(t *testing.T) {
		a, sender, _ := stickerApp(t)
		sender.stickerErr = errors.New("socket closed")
		evt := stickerEvent("sticker-ambiguous", "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net", false, nil)
		ctx := context.Background()
		if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultOK {
			t.Fatalf("result = %v, want OK", got)
		}
		if len(sender.snapshot()) != 1 {
			t.Fatalf("attempts = %d, want 1", len(sender.snapshot()))
		}
		if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultDuplicate {
			t.Fatalf("redelivery = %v, want Duplicate (no replay)", got)
		}
		if len(sender.snapshot()) != 1 {
			t.Fatal("ambiguous send error replayed")
		}
	})
}
