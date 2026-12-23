package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

type recordingGroupActions struct {
	bridgeGroupActions
	kicks int
}

func (r *recordingGroupActions) GroupKick(context.Context, string, string) error {
	r.kicks++
	return nil
}

type denyGroupAdmin struct{}

func (denyGroupAdmin) IsGroupAdmin(context.Context, string, string) (bool, bool, error) {
	return false, false, nil
}

func (denyGroupAdmin) IsCommandBanned(context.Context, string, string) (bool, error) {
	return false, nil
}

// confirmIDsFromMessage reads the two prefix+command button IDs (confirm,
// batal) from a captured native-flow prompt.
func confirmIDsFromMessage(t *testing.T, msg *waE2E.Message) (confirm, cancel string) {
	t.Helper()
	buttons := msg.GetInteractiveMessage().GetNativeFlowMessage().GetButtons()
	if len(buttons) != 2 {
		t.Fatalf("buttons=%d, want 2", len(buttons))
	}
	for i, b := range buttons {
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &p); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(p.ID, ".ai_confirm ") {
			t.Fatalf("button id=%q, want .ai_confirm <token>", p.ID)
		}
		if i == 0 {
			confirm = p.ID
		} else {
			cancel = p.ID
		}
	}
	return confirm, cancel
}

// TestAIParityConfirmRouteNotOnAILane pins the no-deadlock lane choice: the
// bulk reset barrier waits on the AI lane, so the click must not run there.
func TestAIParityConfirmRouteNotOnAILane(t *testing.T) {
	a, _ := e2eApp(t)
	if got := classifyLane(a.Router, ingest.Envelope{Command: "ai_confirm"}, false); got == laneAI {
		t.Fatal("ai_confirm must not run on the AI lane")
	}
}

type confirmGroupLister struct {
	commands.GroupLister
	info    commands.GroupDetail
	members []string
	err     error
}

func (l confirmGroupLister) GroupInfo(context.Context, string, string) (commands.GroupDetail, error) {
	return l.info, l.err
}

func (l confirmGroupLister) GroupMembers(context.Context, string) ([]string, error) {
	return l.members, l.err
}

func (confirmGroupLister) SendMentions(context.Context, string, string, string, string, []string) error {
	return nil
}

// TestAIParityGroupConfirmFlow: a model group action sends exactly one Ya/Batal
// prompt and mutates nothing; only the clicker's Ya runs the guarded nested
// command once. Batal, replay and redelivery never mutate.
func TestAIParityGroupConfirmFlow(t *testing.T) {
	const (
		chat   = "120363021212121218@g.us"
		sender = "6282222222222@s.whatsapp.net"
		target = "6283333333333@s.whatsapp.net"
	)
	type flow struct {
		a           *App
		replies     *captureReply
		interactive *captureInteractive
		actions     *recordingGroupActions
		provider    *scriptedMemoryProvider
		lister      *confirmGroupLister
	}
	setup := func(t *testing.T, call ...string) flow {
		t.Helper()
		if len(call) == 0 {
			call = []string{"action_kick", `{"target":"6283333333333"}`}
		}
		a, replies := e2eApp(t)
		interactive := &captureInteractive{}
		actions := &recordingGroupActions{}
		lister := &confirmGroupLister{
			info:    commands.GroupDetail{JID: chat, IsUserAdmin: true, IsBotAdmin: true},
			members: []string{target},
		}
		deps := a.pending.cmdDeps
		deps.InteractiveSender = interactive
		deps.GroupsTransport = actions
		deps.GroupLister = lister
		a.pending.dispatcher.Groups = bridgeAdminInspector{}
		p := bridgeWireAction(t, a, bridgeActionCall(t, call[0], call[1]))
		return flow{a: a, replies: replies, interactive: interactive, actions: actions, provider: p, lister: lister}
	}
	t.Run("confirm runs once", func(t *testing.T) {
		f := setup(t)
		src := groupEvent("g-confirm-src", chat, sender, ".rhin kick dia")
		src.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(".rhin kick dia"),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{target}},
		}}
		bridgeDispatch(t, f.a, src)
		if len(f.provider.reqs) != 1 || !offeredTool(f.provider.reqs[0], "action_kick") {
			t.Fatal("kick action not offered")
		}
		if len(f.interactive.sent) != 1 || f.actions.kicks != 0 {
			t.Fatalf("offers=%d kicks=%d, want one offer and no mutation", len(f.interactive.sent), f.actions.kicks)
		}
		leasesAfterOffer := len(passiveLedger(t, f.a))
		confirm, _ := confirmIDsFromMessage(t, f.interactive.sent[0])
		if got := f.a.HandleInboundMessage(context.Background(), groupEvent("g-confirm-click", chat, sender, confirm)); got != dispatch.ResultOK {
			t.Fatalf("Ya click = %v", got)
		}
		if f.actions.kicks != 1 {
			t.Fatalf("kicks=%d, want exactly one", f.actions.kicks)
		}
		if got := len(passiveLedger(t, f.a)); got != leasesAfterOffer {
			t.Fatalf("confirmation click added a lease: %d -> %d", leasesAfterOffer, got)
		}
		// Same token, second tap: consumed, so no second execution.
		if got := f.a.HandleInboundMessage(context.Background(), groupEvent("g-confirm-click-2", chat, sender, confirm)); got != dispatch.ResultOK {
			t.Fatalf("replayed Ya click = %v", got)
		}
		if f.actions.kicks != 1 {
			t.Fatalf("replayed click kicked again: %d", f.actions.kicks)
		}
	})

	// The other group actions run through the same tap, with their own command
	// form: nothing is stored before Ya, and the stored result is the command's.
	for _, tc := range []struct {
		action, args, prompt string
		done                 func(t *testing.T, a *App) bool
	}{
		{"action_warn", `{"target":"6283333333333","reason":"spam"}`, "peringatan", func(t *testing.T, a *App) bool {
			n, err := a.Store.ManualWarnCount(context.Background(), chat, target)
			return err == nil && n == 1
		}},
		{"action_setwelcome", `{"event":"leave","text":"dadah @subject"}`, "perpisahan", func(t *testing.T, a *App) bool {
			g, err := a.Store.GetGroupSettings(context.Background(), chat)
			return err == nil && g.LeaveText == "dadah @subject"
		}},
		{"action_closetime", `{"action":"open","when":"05:00 senin"}`, "buka", func(t *testing.T, a *App) bool {
			s, err := a.Store.ListGroupSchedules(context.Background(), chat)
			return err == nil && len(s) == 1 && s[0].Action == "open" && s[0].Kind == "weekly"
		}},
		{"action_schedule", `{"op":"add","time":"22:00","action":"close","text":"tutup | ya"}`, "jadwal", func(t *testing.T, a *App) bool {
			s, err := a.Store.ListGroupSchedules(context.Background(), chat)
			return err == nil && len(s) == 1 && s[0].Action == "close" && s[0].TimeHHMM == "22:00" && s[0].Message == "tutup / ya"
		}},
	} {
		t.Run(tc.action, func(t *testing.T) {
			f := setup(t, tc.action, tc.args)
			src := groupEvent("g-src-"+tc.action, chat, sender, ".rhin tolong")
			src.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text:        proto.String(".rhin tolong"),
				ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{target}},
			}}
			bridgeDispatch(t, f.a, src)
			if len(f.interactive.sent) != 1 || tc.done(t, f.a) {
				t.Fatalf("offers=%d, want one offer and no change yet; replies=%q", len(f.interactive.sent), f.replies.texts)
			}
			if prompt := f.interactive.sent[0].String(); !strings.Contains(prompt, tc.prompt) {
				t.Fatalf("prompt %q does not name the action", prompt)
			}
			confirm, _ := confirmIDsFromMessage(t, f.interactive.sent[0])
			if got := f.a.HandleInboundMessage(context.Background(), groupEvent("g-tap-"+tc.action, chat, sender, confirm)); got != dispatch.ResultOK {
				t.Fatalf("Ya = %v", got)
			}
			if !tc.done(t, f.a) {
				t.Fatalf("Ya changed nothing; replies=%q", f.replies.texts)
			}
		})
	}

	t.Run("batal blocks sibling", func(t *testing.T) {
		f := setup(t)
		src := groupEvent("g-cancel-src", chat, sender, ".rhin kick dia")
		src.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(".rhin kick dia"),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{target}},
		}}
		bridgeDispatch(t, f.a, src)
		confirm, cancel := confirmIDsFromMessage(t, f.interactive.sent[0])
		if got := f.a.HandleInboundMessage(context.Background(), groupEvent("g-cancel-click", chat, sender, cancel)); got != dispatch.ResultOK {
			t.Fatalf("Batal click = %v", got)
		}
		if got := f.a.HandleInboundMessage(context.Background(), groupEvent("g-cancel-sibling", chat, sender, confirm)); got != dispatch.ResultOK {
			t.Fatalf("sibling click = %v", got)
		}
		if f.actions.kicks != 0 {
			t.Fatalf("cancel path kicked: %d", f.actions.kicks)
		}
	})

	t.Run("source redelivery does not re-offer", func(t *testing.T) {
		f := setup(t)
		src := groupEvent("g-redeliver-src", chat, sender, ".rhin kick dia")
		src.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(".rhin kick dia"),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{target}},
		}}
		bridgeDispatch(t, f.a, src)
		if got := f.a.HandleInboundMessage(context.Background(), src); got != dispatch.ResultDuplicate {
			t.Fatalf("redelivery = %v, want Duplicate", got)
		}
		if len(f.interactive.sent) != 1 || f.actions.kicks != 0 {
			t.Fatalf("redelivery offers=%d kicks=%d", len(f.interactive.sent), f.actions.kicks)
		}
	})

	t.Run("unmentioned target is no-work", func(t *testing.T) {
		f := setup(t)
		src := groupEvent("g-nomention-src", chat, sender, ".rhin kick dia")
		bridgeDispatch(t, f.a, src)
		if len(f.interactive.sent) != 0 || f.actions.kicks != 0 {
			t.Fatalf("untrusted target offered/kicked: offers=%d kicks=%d", len(f.interactive.sent), f.actions.kicks)
		}
		if !strings.Contains(strings.Join(f.replies.texts, " "), "Tag atau kutip") {
			t.Fatalf("hint=%q", f.replies.texts)
		}
	})

	t.Run("admin downgrade blocks Ya", func(t *testing.T) {
		f := setup(t)
		src := groupEvent("g-downgrade-src", chat, sender, ".rhin kick dia")
		src.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(".rhin kick dia"),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{target}},
		}}
		bridgeDispatch(t, f.a, src)
		confirm, _ := confirmIDsFromMessage(t, f.interactive.sent[0])
		// The click is re-guarded against live metadata, not the offer snapshot.
		f.a.pending.dispatcher.Groups = denyGroupAdmin{}
		if got := f.a.HandleInboundMessage(context.Background(), groupEvent("g-downgrade-click", chat, sender, confirm)); got != dispatch.ResultOK {
			t.Fatalf("downgraded click = %v", got)
		}
		if f.actions.kicks != 0 {
			t.Fatalf("downgraded sender kicked: %d", f.actions.kicks)
		}
		if len(f.replies.texts) != 1 {
			t.Fatalf("downgraded click replies=%q, want one guard bubble", f.replies.texts)
		}
	})

	t.Run("target no longer a member blocks Ya", func(t *testing.T) {
		f := setup(t)
		src := groupEvent("g-left-src", chat, sender, ".rhin kick dia")
		src.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(".rhin kick dia"),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{target}},
		}}
		bridgeDispatch(t, f.a, src)
		confirm, _ := confirmIDsFromMessage(t, f.interactive.sent[0])
		// The target was valid at offer time but left before the tap.
		f.lister.members = []string{"6284444444444@s.whatsapp.net"}
		if got := f.a.HandleInboundMessage(context.Background(), groupEvent("g-left-click", chat, sender, confirm)); got != dispatch.ResultOK {
			t.Fatalf("stale-target click = %v", got)
		}
		if f.actions.kicks != 0 {
			t.Fatalf("nonmember kicked: %d", f.actions.kicks)
		}
		if !strings.Contains(strings.Join(f.replies.texts, " "), "bukan anggota") {
			t.Fatalf("stale-target hint=%q", f.replies.texts)
		}
	})
}

// TestAIParityResetBarrierOrdering: in-flight and already queued AI work for a
// chat runs before the reset marker, so neither can refill history afterwards;
// a turn submitted after the marker runs against the fresh history.
func TestAIParityResetBarrierOrdering(t *testing.T) {
	ctx := context.Background()
	a, _ := e2eApp(t)
	a.mu.Lock()
	a.sched = newScheduler(ctx, a.Logger)
	a.mu.Unlock()
	defer a.sched.close(ctx)

	const chat = "6282223334444@s.whatsapp.net"
	if err := a.Store.AppendAIMessage(ctx, chat, "u", "user", "old", 1); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	a.sched.submit(laneAI, chat, func(context.Context) {
		close(started)
		<-release
		_ = a.Store.AppendAIMessage(ctx, chat, "u", "assistant", "in-flight", 1)
	}, func(context.Context) {})
	<-started
	// Queued before the barrier: must also run before the reset.
	a.sched.submit(laneAI, chat, func(context.Context) {
		_ = a.Store.AppendAIMessage(ctx, chat, "u", "assistant", "queued", 1)
	}, func(context.Context) {})

	result := make(chan error, 1)
	go func() { result <- a.runAIReset(ctx, chat) }()
	select {
	case err := <-result:
		t.Fatalf("reset finished before in-flight work: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	// Submitted after the barrier: this is new work and must run after reset.
	a.sched.submit(laneAI, chat, func(context.Context) {
		_ = a.Store.AppendAIMessage(ctx, chat, "u", "user", "fresh", 1)
	}, func(context.Context) {})
	close(release)
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("barrier: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("barrier never completed")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		msgs, err := a.Store.ListAIMessages(ctx, chat, 0)
		if err == nil && len(msgs) == 1 && msgs[0].Content == "fresh" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	msgs, _ := a.Store.ListAIMessages(ctx, chat, 0)
	t.Fatalf("post-reset history=%+v, want only fresh", msgs)
}

// TestAIParityResetBarrierSaturationAndCancel: a full AI queue is an honest
// admission error (nothing claimed); cancelling the caller returns at once and
// the marker never resets behind its back.
func TestAIParityResetBarrierSaturationAndCancel(t *testing.T) {
	ctx := context.Background()
	a, _ := e2eApp(t)
	a.mu.Lock()
	a.sched = newScheduler(ctx, a.Logger)
	a.mu.Unlock()
	defer a.sched.close(ctx)

	const chat = "6282223334444@s.whatsapp.net"
	if err := a.Store.AppendAIMessage(ctx, chat, "u", "user", "old", 1); err != nil {
		t.Fatal(err)
	}

	a.sched.mu.Lock()
	a.sched.aiQueued = schedAILimit
	a.sched.mu.Unlock()
	if err := a.runAIReset(ctx, chat); !errors.Is(err, commands.ErrAIResetQueueFull) {
		t.Fatalf("saturated barrier = %v, want ErrAIResetQueueFull", err)
	}
	a.sched.mu.Lock()
	a.sched.aiQueued = 0
	a.sched.mu.Unlock()

	started, release := make(chan struct{}), make(chan struct{})
	a.sched.submit(laneAI, chat, func(context.Context) {
		close(started)
		<-release
		_ = a.Store.AppendAIMessage(ctx, chat, "u", "assistant", "stale", 1)
	}, func(context.Context) {})
	<-started
	cctx, cancel := context.WithCancel(ctx)
	result := make(chan error, 1)
	go func() { result <- a.runAIReset(cctx, chat) }()
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled barrier = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled barrier did not return")
	}
	close(release)
	time.Sleep(100 * time.Millisecond)
	if n, _ := a.Store.CountAIMessages(ctx, chat); n == 0 {
		t.Fatal("cancelled marker reset behind the caller's back")
	}
}

// TestAIParityResetBarrierStoppedScheduler: a scheduler that stops before the
// marker runs reports failure and never deletes; the caller cannot hang.
func TestAIParityResetBarrierStoppedScheduler(t *testing.T) {
	ctx := context.Background()
	a, _ := e2eApp(t)
	a.mu.Lock()
	a.sched = newScheduler(ctx, a.Logger)
	a.mu.Unlock()

	const chat = "6282223334444@s.whatsapp.net"
	if err := a.Store.AppendAIMessage(ctx, chat, "u", "user", "old", 1); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	a.sched.submit(laneAI, chat, func(context.Context) {
		close(started)
		<-release
	}, func(context.Context) {})
	<-started
	result := make(chan error, 1)
	go func() { result <- a.runAIReset(ctx, chat) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		a.sched.mu.Lock()
		queued := a.sched.aiQueued
		a.sched.mu.Unlock()
		if queued >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("reset marker was not queued")
		}
		time.Sleep(10 * time.Millisecond)
	}
	closed := make(chan error, 1)
	go func() { closed <- a.sched.close(ctx) }()
	// Establish the stop before letting the blocked worker go: otherwise the
	// queued marker may legitimately run first and reset.
	select {
	case <-a.sched.ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("scheduler cancellation was not established")
	}
	close(release)
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("stopped scheduler reported a successful reset")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("barrier hung on a stopped scheduler")
	}
	if err := <-closed; err != nil {
		t.Fatalf("scheduler close: %v", err)
	}
	if n, _ := a.Store.CountAIMessages(ctx, chat); n == 0 {
		t.Fatal("dropped marker reset history anyway")
	}
}

// TestAIParityResetBarrierCancelDuringReset: cancellation reaches the reset
// body itself (DB ctx), not just the queue wait.
func TestAIParityResetBarrierCancelDuringReset(t *testing.T) {
	ctx := context.Background()
	a, _ := e2eApp(t)
	a.mu.Lock()
	a.sched = newScheduler(ctx, a.Logger)
	a.mu.Unlock()
	defer a.sched.close(ctx)

	const chat = "6282223334444@s.whatsapp.net"
	started, observed := make(chan struct{}), make(chan error, 1)
	reset := func(rctx context.Context) error {
		close(started)
		<-rctx.Done()
		observed <- rctx.Err()
		return rctx.Err()
	}
	cctx, cancel := context.WithCancel(ctx)
	result := make(chan error, 1)
	go func() { result <- a.sched.runAIResetBarrier(cctx, chat, reset) }()
	<-started
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("barrier = %v, want canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("barrier did not return after cancel")
	}
	select {
	case err := <-observed:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("reset body = %v, want canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel never reached the reset body")
	}
}

type failingInteractive struct{ sends int }

func (f *failingInteractive) SendInteractive(context.Context, string, *waE2E.Message) error {
	f.sends++
	return errors.New("ambiguous send")
}

// TestAIParityResetOfferAmbiguousSendNoRetry: a failed/ambiguous offer send is
// not retried, so a redelivery can never produce a second confirmation.
func TestAIParityResetOfferAmbiguousSendNoRetry(t *testing.T) {
	ctx := context.Background()
	a, _ := e2eApp(t)
	const (
		chat   = "120363000000000088@g.us"
		sender = "6282222222222@s.whatsapp.net"
	)
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Owner = []string{sender}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fail := &failingInteractive{}
	a.pending.cmdDeps.InteractiveSender = fail
	evt := groupEvent("ambig-offer", chat, sender, ".resetaichat group_all")
	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultFailed {
		t.Fatalf("ambiguous offer = %v, want ResultFailed", got)
	}
	if fail.sends != 1 {
		t.Fatalf("sends=%d, want one attempt", fail.sends)
	}
	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if fail.sends != 1 {
		t.Fatalf("redelivery re-sent offer: %d", fail.sends)
	}
}

type chanInteractive struct{ ch chan *waE2E.Message }

func (c chanInteractive) SendInteractive(_ context.Context, _ string, msg *waE2E.Message) error {
	c.ch <- msg
	return nil
}

// TestAIParityBulkResetClickSameChatNoDeadlock drives the real click path while
// the same chat has an in-flight AI job. The click handler must wait off that
// chat's AI lane (no self-deadlock), then reset after the job's write.
func TestAIParityBulkResetClickSameChatNoDeadlock(t *testing.T) {
	ctx := context.Background()
	a, _ := e2eApp(t)
	a.mu.Lock()
	a.sched = newScheduler(ctx, a.Logger)
	a.mu.Unlock()
	defer a.sched.close(ctx)

	const (
		chat   = "120363000000000077@g.us"
		sender = "6282222222222@s.whatsapp.net"
	)
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Owner = []string{sender}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	offers := make(chan *waE2E.Message, 4)
	reply := &waitingReply{got: make(chan string, 4)}
	a.pending.cmdDeps.InteractiveSender = chanInteractive{ch: offers}
	a.pending.cmdDeps.RunAIReset = a.runAIReset
	a.Dispatcher.Reply = reply
	if err := a.Store.AppendAIMessage(ctx, chat, "u", "user", "old", 1); err != nil {
		t.Fatal(err)
	}

	if got := a.HandleInboundMessage(ctx, groupEvent("bulk-offer", chat, sender, ".resetaichat group_all")); got != dispatch.ResultOK {
		t.Fatalf("offer admit = %v", got)
	}
	var offer *waE2E.Message
	select {
	case offer = <-offers:
	case <-time.After(3 * time.Second):
		t.Fatal("bulk reset offer never sent")
	}
	confirm, _ := confirmIDsFromMessage(t, offer)

	started, release := make(chan struct{}), make(chan struct{})
	a.sched.submit(laneAI, chat, func(context.Context) {
		close(started)
		<-release
		_ = a.Store.AppendAIMessage(ctx, chat, "u", "assistant", "stale", 1)
	}, func(context.Context) {})
	<-started
	if got := a.HandleInboundMessage(ctx, groupEvent("bulk-click", chat, sender, confirm)); got != dispatch.ResultOK {
		t.Fatalf("click admit = %v", got)
	}
	select {
	case text := <-reply.got:
		t.Fatalf("reset overtook in-flight work: %q", text)
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	select {
	case text := <-reply.got:
		if !strings.Contains(text, "direset") {
			t.Fatalf("status=%q", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("click deadlocked on its own chat's AI lane")
	}
	if n, _ := a.Store.CountAIMessages(ctx, chat); n != 0 {
		t.Fatalf("history refilled after reset: %d", n)
	}
}
