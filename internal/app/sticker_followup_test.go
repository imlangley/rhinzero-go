package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

type followUpRNG struct {
	mu     sync.Mutex
	values []float64
}

func (r *followUpRNG) next() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.values) == 0 {
		return 0
	}
	v := r.values[0]
	r.values = r.values[1:]
	return v
}

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func followUpApp(at time.Time, values ...float64) *App {
	rng := &followUpRNG{values: values}
	return &App{
		Logger: discardLogger(),
		followUp: stickerFollowUp{
			now:  func() time.Time { return at },
			rng:  rng.next,
			wait: func(context.Context, time.Duration) error { return nil },
		},
	}
}

type followUpStoreFake struct {
	mu           sync.Mutex
	candidates   []pack.FollowUpCandidate
	candidateErr error
	sticker      []byte
	stickerErr   error
	soundWebP    []byte
	sound        pack.SoundSticker
	soundErr     error
	chats        []string
}

func (f *followUpStoreFake) FollowUpCandidates(_ context.Context, chatID string, max int) ([]pack.FollowUpCandidate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chats = append(f.chats, chatID)
	if max > pack.ActiveEntryCap {
		return nil, errors.New("unbounded follow-up candidate request")
	}
	if f.candidateErr != nil {
		return nil, f.candidateErr
	}
	return append([]pack.FollowUpCandidate(nil), f.candidates...), nil
}

func (f *followUpStoreFake) Sticker(_ context.Context, chatID, hash string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chats = append(f.chats, chatID)
	if hash == "" {
		return nil, errors.New("empty sticker hash")
	}
	return append([]byte(nil), f.sticker...), f.stickerErr
}

func (f *followUpStoreFake) SoundSticker(_ context.Context, chatID, key string) ([]byte, pack.SoundSticker, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chats = append(f.chats, chatID)
	if key == "" {
		return nil, pack.SoundSticker{}, errors.New("empty sound key")
	}
	return append([]byte(nil), f.soundWebP...), f.sound, f.soundErr
}

func (f *followUpStoreFake) chatCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.chats...)
}

type followUpCall struct {
	kind     string
	chat     string
	quote    string
	webp     []byte
	audio    []byte
	duration uint32
	waveform []byte
}

type followUpSenderFake struct {
	mu         sync.Mutex
	calls      []followUpCall
	stickerErr error
	soundErr   error
	env        any // trusted dispatch envelope installed for a sticker reply
}

func (f *followUpSenderFake) ReplyText(context.Context, string, string, string, string) error {
	return nil
}
func (f *followUpSenderFake) React(context.Context, string, string, string) error { return nil }
func (f *followUpSenderFake) RevokeMessage(context.Context, string, string, string) error {
	return nil
}
func (f *followUpSenderFake) Send(context.Context, string, *waE2E.Message) error { return nil }

func (f *followUpSenderFake) SendFollowUpSticker(ctx context.Context, chat, quote string, webp []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if env, ok := dispatch.ReplyEnvelope(ctx); ok {
		f.env = env
	}
	f.calls = append(f.calls, followUpCall{kind: "sticker", chat: chat, quote: quote, webp: append([]byte(nil), webp...)})
	return f.stickerErr
}

// replyEnvelope captures the trusted envelope the runtime installed for this
// send, so the sticker-reply quote path can assert it.
func (f *followUpSenderFake) replyEnvelope() (ingest.Envelope, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	env, ok := f.env.(ingest.Envelope)
	return env, ok
}

func (f *followUpSenderFake) SendFollowUpSoundSticker(_ context.Context, chat, quote string, webp, audio []byte, duration uint32, waveform []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, followUpCall{kind: "sound", chat: chat, quote: quote,
		webp: append([]byte(nil), webp...), audio: append([]byte(nil), audio...),
		duration: duration, waveform: append([]byte(nil), waveform...)})
	return f.soundErr
}

func (f *followUpSenderFake) snapshot() []followUpCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]followUpCall(nil), f.calls...)
}

func followUpCC(chat string, sender *followUpSenderFake) *dispatch.CommandContext {
	return &dispatch.CommandContext{
		Envelope: ingest.Envelope{ChatJID: chat, MessageID: "ai-reply"},
		Reply:    sender,
	}
}

func ordinaryFollowUpStore() *followUpStoreFake {
	return &followUpStoreFake{
		candidates: []pack.FollowUpCandidate{{Hash: "hash"}},
		sticker:    []byte("webp"),
	}
}

func TestStickerFollowUpAcceptedReplyGating(t *testing.T) {
	cases := []struct {
		name    string
		handler dispatch.HandlerFunc
		want    int
		wantErr bool
	}{
		{"accepted", func(_ context.Context, cc *dispatch.CommandContext) error { cc.MarkEffect(); return nil }, 1, false},
		{"rejected", func(context.Context, *dispatch.CommandContext) error { return errors.New("provider failed") }, 0, true},
		{"usage", func(context.Context, *dispatch.CommandContext) error { return &dispatch.UsageError{Message: "empty"} }, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := followUpApp(time.Now(), 0, 0, 0)
			app.followUp.store = ordinaryFollowUpStore()
			sender := &followUpSenderFake{}
			wrapped := app.withStickerFollowUp(tc.handler)
			err := wrapped(context.Background(), followUpCC("chat", sender))
			if (err != nil) != tc.wantErr {
				t.Fatalf("AI error = %v, wantErr %v", err, tc.wantErr)
			}
			if got := len(sender.snapshot()); got != tc.want {
				t.Fatalf("follow-up sends = %d, want %d", got, tc.want)
			}
		})
	}

	// A non-AI route is left unwrapped by runtime.go; calling its plain handler
	// must not produce a replay even when it succeeds.
	sender := &followUpSenderFake{}
	nonAI := func(_ context.Context, cc *dispatch.CommandContext) error { cc.MarkEffect(); return nil }
	if err := nonAI(context.Background(), followUpCC("chat", sender)); err != nil {
		t.Fatal(err)
	}
	if got := len(sender.snapshot()); got != 0 {
		t.Fatalf("non-AI handler sent %d follow-ups", got)
	}
}

// TestStickerFollowUpTerminalActionNoReplay pins the regression: a successful
// terminal AI action (e.g. soundsticker) already delivered its own result, so
// v1's plain-text surprise (interactive.js:150,155,159) must not append another
// sticker. The same forced-hit RNG still fires for a plain reply.
func TestStickerFollowUpTerminalActionNoReplay(t *testing.T) {
	app := followUpApp(time.Now(), 0, 0, 0)
	app.followUp.store = ordinaryFollowUpStore()
	sender := &followUpSenderFake{}

	terminal := func(_ context.Context, cc *dispatch.CommandContext) error {
		cc.MarkTerminalAction()
		cc.MarkEffect()
		return nil
	}
	if err := app.withStickerFollowUp(terminal)(context.Background(), followUpCC("chat", sender)); err != nil {
		t.Fatal(err)
	}
	if got := len(sender.snapshot()); got != 0 {
		t.Fatalf("terminal action replayed %d follow-up stickers", got)
	}

	plain := func(_ context.Context, cc *dispatch.CommandContext) error { cc.MarkEffect(); return nil }
	if err := app.withStickerFollowUp(plain)(context.Background(), followUpCC("chat", sender)); err != nil {
		t.Fatal(err)
	}
	if got := len(sender.snapshot()); got != 1 {
		t.Fatalf("plain reply follow-up sends = %d, want 1", got)
	}
}

func TestStickerFollowUpProbabilityAndCooldown(t *testing.T) {
	for _, tc := range []struct {
		roll float64
		want int
	}{
		{0.12, 1},
		{0.120001, 0},
	} {
		app := followUpApp(time.Now(), tc.roll, 0, 0)
		sender := &followUpSenderFake{}
		app.followUp.run(context.Background(), ordinaryFollowUpStore(), sender, "chat", "ai-reply", app.Logger)
		if got := len(sender.snapshot()); got != tc.want {
			t.Fatalf("roll %v sent %d, want %d", tc.roll, got, tc.want)
		}
	}

	at := time.Now()
	rng := func() float64 { return 0 }
	f := &stickerFollowUp{
		now:  func() time.Time { return at },
		rng:  rng,
		wait: func(context.Context, time.Duration) error { return nil },
	}
	sender := &followUpSenderFake{}
	store := ordinaryFollowUpStore()
	f.run(context.Background(), store, sender, "chat", "ai-reply", discardLogger())
	f.run(context.Background(), store, sender, "chat", "ai-reply", discardLogger())
	if got := len(sender.snapshot()); got != 1 {
		t.Fatalf("sends inside cooldown = %d, want 1", got)
	}
	at = at.Add(3 * time.Minute)
	f.run(context.Background(), store, sender, "chat", "ai-reply", discardLogger())
	if got := len(sender.snapshot()); got != 2 {
		t.Fatalf("sends after cooldown = %d, want 2", got)
	}
}

func TestStickerFollowUpCooldownConcurrent(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	f := &stickerFollowUp{
		now: time.Now,
		rng: func() float64 { return 0 },
		wait: func(ctx context.Context, _ time.Duration) error {
			entered <- struct{}{}
			<-release
			return ctx.Err()
		},
	}
	sender := &followUpSenderFake{}
	store := ordinaryFollowUpStore()
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.run(context.Background(), store, sender, "chat", "ai-reply", discardLogger())
		}()
	}
	<-entered
	close(release)
	wg.Wait()
	if got := len(sender.snapshot()); got != 1 {
		t.Fatalf("concurrent sends = %d, want 1", got)
	}
	f.wait = func(context.Context, time.Duration) error { return nil }
	f.run(context.Background(), store, sender, "chat", "ai-reply", discardLogger())
	if got := len(sender.snapshot()); got != 1 {
		t.Fatalf("sends after concurrent success = %d, want 1", got)
	}
}

func TestStickerFollowUpSoundAndOrdinaryFallback(t *testing.T) {
	t.Run("sound", func(t *testing.T) {
		app := followUpApp(time.Now(), 0, 0, 0)
		waveform := make([]byte, 64)
		store := &followUpStoreFake{
			candidates: []pack.FollowUpCandidate{{Hash: "hash", SoundKey: "sound-key"}},
			soundWebP:  []byte("sound-webp"),
			sound:      pack.SoundSticker{Audio: []byte("opus"), DurationMS: 1400, Waveform: waveform},
		}
		sender := &followUpSenderFake{}
		app.followUp.run(context.Background(), store, sender, "chat", "ai-reply", app.Logger)
		calls := sender.snapshot()
		if len(calls) != 1 || calls[0].kind != "sound" {
			t.Fatalf("calls = %+v, want one sound send", calls)
		}
		if calls[0].chat != "chat" || calls[0].quote != "ai-reply" || string(calls[0].webp) != "sound-webp" ||
			string(calls[0].audio) != "opus" || calls[0].duration != 1400 || len(calls[0].waveform) != 64 {
			t.Fatalf("sound call = %+v", calls[0])
		}
		if chats := store.chatCalls(); len(chats) == 0 || chats[0] != "chat" {
			t.Fatalf("store chats = %v, want same chat only", chats)
		}
	})

	t.Run("ordinary fallback", func(t *testing.T) {
		app := followUpApp(time.Now(), 0, 0, 0)
		store := &followUpStoreFake{
			candidates: []pack.FollowUpCandidate{{Hash: "hash", SoundKey: "sound-key"}},
			sticker:    []byte("ordinary-webp"),
			soundErr:   errors.New("corrupt sound sidecar"),
		}
		sender := &followUpSenderFake{}
		app.followUp.run(context.Background(), store, sender, "chat", "ai-reply", app.Logger)
		calls := sender.snapshot()
		if len(calls) != 1 || calls[0].kind != "sticker" || string(calls[0].webp) != "ordinary-webp" {
			t.Fatalf("calls = %+v, want ordinary fallback", calls)
		}
	})
}

func TestStickerFollowUpCancellationAndFailuresNeverFailAI(t *testing.T) {
	app := followUpApp(time.Now(), 0)
	app.followUp.store = ordinaryFollowUpStore()
	entered := make(chan struct{})
	app.followUp.wait = func(ctx context.Context, _ time.Duration) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	sender := &followUpSenderFake{}
	done := make(chan error, 1)
	go func() {
		done <- app.withStickerFollowUp(func(_ context.Context, cc *dispatch.CommandContext) error {
			cc.MarkEffect()
			return nil
		})(ctx, followUpCC("chat", sender))
	}()
	<-entered
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("cancelled follow-up failed AI turn: %v", err)
	}
	if got := len(sender.snapshot()); got != 0 {
		t.Fatalf("cancelled follow-up sent %d stickers", got)
	}

	for _, tc := range []struct {
		name  string
		store *followUpStoreFake
	}{
		{"list failure", &followUpStoreFake{candidateErr: errors.New("list failed")}},
		{"read failure", &followUpStoreFake{candidates: []pack.FollowUpCandidate{{Hash: "h"}}, stickerErr: errors.New("read failed")}},
		{"send failure", &followUpStoreFake{candidates: []pack.FollowUpCandidate{{Hash: "h"}}, sticker: []byte("webp")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failureSender := &followUpSenderFake{}
			if tc.name == "send failure" {
				failureSender.stickerErr = errors.New("send failed")
			}
			a := followUpApp(time.Now(), 0, 0, 0)
			// run has no error return: an optional failure cannot alter the AI turn.
			a.followUp.run(context.Background(), tc.store, failureSender, "chat", "ai-reply", a.Logger)
		})
	}
}

func TestStickerFollowUpInheritsSchedulerCancellationAndJoins(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	sched := newScheduler(parent, discardLogger())
	started := make(chan struct{})
	app := followUpApp(time.Now(), 0)
	app.followUp.wait = func(ctx context.Context, _ time.Duration) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	sender := &followUpSenderFake{}
	sched.submit(laneAI, "chat", func(ctx context.Context) {
		app.followUp.run(ctx, ordinaryFollowUpStore(), sender, "chat", "ai-reply", app.Logger)
	}, func(context.Context) {})
	<-started
	cancel()
	closeCtx, cancelClose := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelClose()
	if err := sched.close(closeCtx); err != nil {
		t.Fatalf("scheduler close: %v", err)
	}
	if got := len(sender.snapshot()); got != 0 {
		t.Fatalf("post-cancel sends = %d, want 0", got)
	}
}

func TestFollowUpDelayAndPickBounded(t *testing.T) {
	if got := followUpDelay(0); got != 800*time.Millisecond {
		t.Fatalf("delay(0) = %v", got)
	}
	if got := followUpDelay(0.5); got != 1400*time.Millisecond {
		t.Fatalf("delay(0.5) = %v", got)
	}
	if got := followUpDelay(1); got != 1999*time.Millisecond {
		t.Fatalf("delay(1) = %v", got)
	}
	for _, r := range []float64{-1, 0, 0.999999, 1, 2} {
		if d := followUpDelay(r); d < 800*time.Millisecond || d > 1999*time.Millisecond {
			t.Fatalf("delay(%v) = %v outside 800..1999ms", r, d)
		}
	}
	for _, tc := range []struct {
		r    float64
		want int
	}{{-1, 0}, {0, 0}, {0.5, 1}, {1, 2}} {
		if got := followUpPick(tc.r, 3); got != tc.want {
			t.Fatalf("pick(%v,3) = %d, want %d", tc.r, got, tc.want)
		}
	}
	if got := followUpPick(0, 0); got != -1 {
		t.Fatalf("pick(0,0) = %d, want -1", got)
	}
}
