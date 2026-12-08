// ai_burst_test.go - W6 inbound coalescing (passive auto-AI only): consecutive
// bubbles from one sender in one chat become ONE provider turn, while every
// original bubble keeps its own lease and journal entry. Runs through the real
// inbound pipeline (WA frame → ingest → scheduler → dispatcher → PEL engine) with
// a hermetic provider; no network, no live WhatsApp.
package app

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/document"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// burstProvider answers every round with plain text and records what the model
// was handed. Safe for the scheduler's worker goroutine.
type burstProvider struct {
	mu     sync.Mutex
	calls  int
	userTx []string
	images [][]byte // image payloads handed to the model, per call
	reqs   []ai.ChatRequest
	reply  string
	signal chan struct{}
	order  *orderLog
}

func (p *burstProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	p.mu.Lock()
	p.calls++
	p.reqs = append(p.reqs, req)
	// The current turn is the LAST user message; only it carries the images
	// (history image inputs are bounded away, but be precise anyway).
	var lastImages []ai.MediaPart
	for _, msg := range req.Messages {
		if msg.Role == ai.RoleUser {
			p.userTx = append(p.userTx, msg.Text)
			lastImages = msg.ImageInputs
		}
	}
	for _, img := range lastImages {
		p.images = append(p.images, append([]byte(nil), img.Data...))
	}
	p.mu.Unlock()
	if p.order != nil {
		p.order.add("ai")
	}
	if p.signal != nil {
		select {
		case p.signal <- struct{}{}:
		default:
		}
	}
	return ai.ChatResponse{Text: p.reply}, nil
}

func (p *burstProvider) snapshot() (int, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls, append([]string(nil), p.userTx...)
}

func (p *burstProvider) imageSnapshot() [][]byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([][]byte, len(p.images))
	for i := range p.images {
		out[i] = append([]byte(nil), p.images[i]...)
	}
	return out
}

func (p *burstProvider) reqSnapshot() []ai.ChatRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]ai.ChatRequest(nil), p.reqs...)
}

// burstReply records every outbound text; a channel signals each one.
type burstReply struct {
	mu    sync.Mutex
	texts []string
	ch    chan string
}

func (r *burstReply) ReplyText(_ context.Context, _, _, _, text string) error {
	r.mu.Lock()
	r.texts = append(r.texts, text)
	r.mu.Unlock()
	select {
	case r.ch <- text:
	default:
	}
	return nil
}
func (r *burstReply) React(context.Context, string, string, string) error         { return nil }
func (r *burstReply) RevokeMessage(context.Context, string, string, string) error { return nil }
func (r *burstReply) Send(context.Context, string, *waE2E.Message) error          { return nil }

func (r *burstReply) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.texts...)
}

type orderLog struct {
	mu     sync.Mutex
	events []string
}

func (o *orderLog) add(event string) {
	o.mu.Lock()
	o.events = append(o.events, event)
	o.mu.Unlock()
}

func (o *orderLog) snapshot() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.events...)
}

// burstApp boots the headless app WITH a scheduler and a short coalescing
// window, so the live async lane runs the burst.
func burstApp(t *testing.T, window time.Duration) *App {
	t.Helper()
	a := scheduledApp(t)
	a.sched.mu.Lock()
	a.sched.burstWindow = window
	a.sched.mu.Unlock()
	t.Cleanup(func() { _ = a.sched.close(context.Background()) })
	return a
}

// wireBurst turns on private auto-AI, seeds credits and installs a hermetic
// provider plus a thread-safe reply recorder.
func wireBurst(t *testing.T, a *App, p *burstProvider, grant int64) *burstReply {
	t.Helper()
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.AIInteractive.Private = true
		return nil
	}); err != nil {
		t.Fatalf("auto-AI config: %v", err)
	}
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	deps.AI.Provider = p
	cache, err := composer.NewPersonaCache("../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	deps.AI.Prompt.Cache = cache
	if _, err := a.Store.GetOrCreateProfile(context.Background(), passiveUser, "tester"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := a.Store.AddCredits(context.Background(), passiveUser, grant); err != nil {
		t.Fatalf("credits: %v", err)
	}
	// Deterministic funding: the daily allowance must not mask the exact balance
	// a test grants (the insufficient case relies on it).
	if err := a.Store.SetDailyCredits(context.Background(), passiveUser, 0, credits.WIBWindow(time.Now()).Key); err != nil {
		t.Fatalf("daily credits: %v", err)
	}
	reply := &burstReply{ch: make(chan string, 8)}
	a.Dispatcher.Reply = reply
	return reply
}

func burstText(text string) *waE2E.Message {
	return &waE2E.Message{Conversation: proto.String(text)}
}

// burstPNG encodes a 2x2 PNG whose pixel color makes the bytes distinct, so a
// test can prove WHICH source's image reached the model.
func burstPNG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, c)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png: %v", err)
	}
	return buf.Bytes()
}

// burstImageSized is an image frame carrying a metadata file size, used to
// prove the scheduler splits a metadata-known oversize burst.
func burstImageSized(caption string, size uint64) *waE2E.Message {
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Mimetype: proto.String("image/png"), Caption: proto.String(caption),
		FileLength: proto.Uint64(size),
	}}
}

// burstImageQuoted is an image frame that ALSO quotes another message, so a
// test can prove current-first selection (the own image wins) and that the
// shared quote is not downloaded when every source has its own image.
func burstImageQuoted(caption string, quoted *waE2E.Message) *waE2E.Message {
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Mimetype: proto.String("image/png"), Caption: proto.String(caption),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID: proto.String("quoted-1"), Participant: proto.String("628777@s.whatsapp.net"),
			QuotedMessage: quoted,
		},
	}}
}

// burstPDFBytes is a minimal magic-valid PDF for the extractor seam.
func burstPDFBytes() []byte {
	return []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n")
}

// burstPDFEnv builds a passive PDF frame with a caption.
func burstPDFEnv(id, caption string) *events.Message {
	msg := &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
		Mimetype: proto.String("application/pdf"), FileName: proto.String(id + ".pdf"),
		Caption: proto.String(caption), FileLength: proto.Uint64(uint64(len(burstPDFBytes()))),
	}}
	return passiveEvent(id, passiveChat, passiveUser, msg)
}

// burstPDFExtractor returns 20k chars of text per PDF (over the shared 30k
// context budget when two are combined).
func burstPDFExtractor() *document.Extractor {
	return &document.Extractor{Run: document.RunFunc(func(_ context.Context, bin string, _ ...string) ([]byte, []byte, error) {
		if strings.Contains(bin, "info") {
			return []byte("Pages: 1\n"), nil, nil
		}
		return []byte(strings.Repeat("x", 20000) + "\n\f"), nil, nil
	})}
}

// burstDownload is one fixture leaf the fake media adapter can serve.
type burstDownload struct {
	data []byte
	mime string
}

// burstDownloads is a hermetic DownloadMedia seam keyed by the frame the leaf
// came from: the source's own message id for a current leaf, or
// "quote:<stanza>" for the shared quoted leaf. It records every download so a
// test can prove a shared quote is processed at most once.
type burstDownloads struct {
	mu    sync.Mutex
	byKey map[string]burstDownload
	order []string
}

func (d *burstDownloads) fn() func(context.Context, ingest.Envelope) ([]byte, string, error) {
	return func(_ context.Context, env ingest.Envelope) ([]byte, string, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		key := env.MessageID
		if env.Media.Kind == ingest.MediaNone && env.Quoted != nil {
			key = "quote:" + env.Quoted.StanzaID
		}
		d.order = append(d.order, key)
		dl, ok := d.byKey[key]
		if !ok {
			return nil, "", fmt.Errorf("burst fixture: no leaf for %q", key)
		}
		return dl.data, dl.mime, nil
	}
}

func (d *burstDownloads) count(key string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, k := range d.order {
		if k == key {
			n++
		}
	}
	return n
}

func burstDeps(a *App) *commands.Deps {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pending.cmdDeps
}

func setBurstDownloads(a *App, d *burstDownloads) {
	burstDeps(a).DownloadMedia = d.fn()
}

// waitAIIdle waits until the AI lane has neither a running nor a queued job, so
// a "no second call" assertion is not a race against the worker.
func waitAIIdle(t *testing.T, s *scheduler) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := s.status()
		if st.Busy == 0 && st.Queued == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("AI lane stayed busy: %+v", s.status())
}

// TestPassiveBurstMergesOneTurnPerBurst is the core W6 contract: three bubbles
// from one sender become ONE provider call, three committed cost-1 leases, one
// reply, and each original ID is terminal (duplicate on redelivery).
func TestPassiveBurstMergesOneTurnPerBurst(t *testing.T) {
	a := burstApp(t, 120*time.Millisecond)
	p := &burstProvider{reply: "oke"}
	replies := wireBurst(t, a, p, 100)

	ctx := context.Background()
	for _, m := range []struct{ id, text string }{
		{"pb1", "halo"}, {"pb2", "apa kabar"}, {"pb3", "test"},
	} {
		if got := a.HandleInboundMessage(ctx, passiveEvent(m.id, passiveChat, passiveUser, burstText(m.text))); got != dispatch.ResultOK {
			t.Fatalf("admit %s = %v", m.id, got)
		}
	}
	// A redelivery inside the window must not attach twice.
	if got := a.HandleInboundMessage(ctx, passiveEvent("pb2", passiveChat, passiveUser, burstText("apa kabar"))); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivered burst frame = %v, want Duplicate", got)
	}

	waitAIIdle(t, a.sched)

	calls, texts := p.snapshot()
	if calls != 1 {
		t.Fatalf("provider calls = %d, want ONE for the whole burst", calls)
	}
	if len(texts) != 1 {
		t.Fatalf("user turns = %d, want one merged turn", len(texts))
	}
	for _, want := range []string{"halo", "apa kabar", "test"} {
		if !strings.Contains(texts[0], want) {
			t.Fatalf("merged turn %q missing %q", texts[0], want)
		}
	}
	if n := strings.Count(texts[0], "apa kabar"); n != 1 {
		t.Fatalf("redelivered bubble merged %d times", n)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 3 {
		t.Fatalf("ledger = %+v, want one row per original bubble", rows)
	}
	for _, r := range rows {
		if r.Command != "rhin" || r.Cost != 1 || r.Status != "committed" || r.Refunded != 0 {
			t.Fatalf("ledger = %+v, want every bubble committed at its own price", rows)
		}
	}
	if got := replies.snapshot(); len(got) != 1 || got[0] != "oke" {
		t.Fatalf("replies = %q, want exactly one answer", got)
	}
}

// TestPassiveBurstSeparatesForeignFrames: a different sender (foreign chat) and
// an explicit .rhin command never join a passive burst.
func TestPassiveBurstSeparatesForeignFrames(t *testing.T) {
	t.Run("different sender", func(t *testing.T) {
		a := burstApp(t, 120*time.Millisecond)
		p := &burstProvider{reply: "oke"}
		wireBurst(t, a, p, 100)
		const other = "6282222222222@s.whatsapp.net"
		if _, err := a.Store.GetOrCreateProfile(context.Background(), other, "other"); err != nil {
			t.Fatal(err)
		}
		if err := a.Store.AddCredits(context.Background(), other, 100); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		a.HandleInboundMessage(ctx, passiveEvent("fs1", passiveChat, passiveUser, burstText("halo")))
		a.HandleInboundMessage(ctx, passiveEvent("fs2", other, other, burstText("halo juga")))
		waitAIIdle(t, a.sched)
		if calls, _ := p.snapshot(); calls != 2 {
			t.Fatalf("provider calls = %d, want 2 (one turn per sender)", calls)
		}
	})

	t.Run("explicit command", func(t *testing.T) {
		a := burstApp(t, 120*time.Millisecond)
		p := &burstProvider{reply: "oke"}
		wireBurst(t, a, p, 100)
		ctx := context.Background()
		a.HandleInboundMessage(ctx, passiveEvent("ec1", passiveChat, passiveUser, burstText("halo")))
		a.HandleInboundMessage(ctx, passiveEvent("ec2", passiveChat, passiveUser, burstText(".rhin halo juga")))
		waitAIIdle(t, a.sched)
		if calls, _ := p.snapshot(); calls != 2 {
			t.Fatalf("provider calls = %d, want 2 (explicit .rhin is its own turn)", calls)
		}
	})
}

// TestPassiveBurstInsufficientAbortsBeforeProvider: a shortfall on any original
// bubble means NO paid work, one credit hint, and every reserved lease refunded.
func TestPassiveBurstInsufficientAbortsBeforeProvider(t *testing.T) {
	a := burstApp(t, 120*time.Millisecond)
	p := &burstProvider{reply: "oke"}
	replies := wireBurst(t, a, p, 1)
	ctx := context.Background()
	for _, id := range []string{"bi1", "bi2", "bi3"} {
		a.HandleInboundMessage(ctx, passiveEvent(id, passiveChat, passiveUser, burstText("pesan "+id)))
	}
	waitAIIdle(t, a.sched)

	calls, _ := p.snapshot()
	if calls != 0 {
		t.Fatalf("provider calls = %d, want 0 without credits", calls)
	}
	got := replies.snapshot()
	if len(got) != 1 || !strings.Contains(got[0], "kurang") {
		t.Fatalf("replies = %q, want one credit hint", got)
	}
	for _, r := range passiveLedger(t, a) {
		if r.Status != "refunded" || r.Refunded != r.Cost {
			t.Fatalf("ledger = %+v, want every reserved lease refunded", r)
		}
	}
}

// TestPassiveBurstCannotCrossResetOrder: an AI job enqueued for the chat (the
// reset marker uses exactly this seam) seals the coalescing window, so a bubble
// arriving after it can never join the pre-reset turn.
func TestPassiveBurstCannotCrossResetOrder(t *testing.T) {
	a := burstApp(t, 250*time.Millisecond)
	order := &orderLog{}
	p := &burstProvider{reply: "oke", order: order}
	wireBurst(t, a, p, 100)
	ctx := context.Background()

	a.HandleInboundMessage(ctx, passiveEvent("ro1", passiveChat, passiveUser, burstText("sebelum reset")))
	// runAIResetBarrier enqueues the marker with this exact call.
	if !a.sched.tryAI(passiveChat, func(context.Context) { order.add("reset") }) {
		t.Fatal("reset marker rejected")
	}
	a.HandleInboundMessage(ctx, passiveEvent("ro2", passiveChat, passiveUser, burstText("sesudah reset")))
	waitAIIdle(t, a.sched)

	if got, want := order.snapshot(), []string{"ai", "reset", "ai"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v (the reset marker is never crossed)", got, want)
	}
	if calls, _ := p.snapshot(); calls != 2 {
		t.Fatalf("provider calls = %d, want 2 (the post-reset bubble is its own turn)", calls)
	}
}

// TestPassiveBurstShutdownJoinsWindow: cancelling the scheduler releases the
// worker-owned wait, so close returns promptly and no turn is started.
func TestPassiveBurstShutdownJoinsWindow(t *testing.T) {
	a := burstApp(t, 10*time.Second)
	p := &burstProvider{reply: "oke"}
	wireBurst(t, a, p, 100)
	a.HandleInboundMessage(context.Background(), passiveEvent("sd1", passiveChat, passiveUser, burstText("halo")))

	// Wait until the worker is inside the window.
	deadline := time.Now().Add(3 * time.Second)
	for a.sched.status().Busy == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if a.sched.status().Busy == 0 {
		t.Fatal("burst job never started")
	}
	start := time.Now()
	if err := a.sched.close(context.Background()); err != nil {
		t.Fatalf("close = %v, want a joined wait", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("close took %s; the debounce wait was not cancelled", elapsed)
	}
	if calls, _ := p.snapshot(); calls != 0 {
		t.Fatalf("provider calls = %d, want 0 after a cancelled burst", calls)
	}
}

// TestPassiveBurstRateLimitPerBubble: an original that fails its own rate limit
// is answered and excluded, but the eligible older bubbles still run (newest
// accepted becomes the anchor) instead of being dropped with the last frame.
func TestPassiveBurstRateLimitPerBubble(t *testing.T) {
	a := burstApp(t, 120*time.Millisecond)
	p := &burstProvider{reply: "oke"}
	replies := wireBurst(t, a, p, 100)
	a.Dispatcher.DefaultRateLimitPerMin = 2
	ctx := context.Background()
	for _, id := range []string{"rl1", "rl2", "rl3"} {
		a.HandleInboundMessage(ctx, passiveEvent(id, passiveChat, passiveUser, burstText("pesan "+id)))
	}
	waitAIIdle(t, a.sched)
	calls, texts := p.snapshot()
	if calls != 1 {
		t.Fatalf("provider calls = %d, want 1 for the two accepted bubbles", calls)
	}
	if len(texts) != 1 || strings.Contains(texts[0], "rl3") {
		t.Fatalf("merged turn = %q, want only the accepted bubbles", texts)
	}
	if !strings.Contains(texts[0], "rl1") || !strings.Contains(texts[0], "rl2") {
		t.Fatalf("merged turn %q missing an accepted bubble", texts[0])
	}
	got := replies.snapshot()
	if len(got) != 2 || !strings.Contains(got[0], "sabar dulu") {
		t.Fatalf("replies = %q, want one rate-limit rejection then the answer", got)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 2 {
		t.Fatalf("ledger = %+v, want one committed row per accepted bubble", rows)
	}
	for _, r := range rows {
		if r.Cost != 1 || r.Status != "committed" {
			t.Fatalf("ledger = %+v, want committed cost 1", rows)
		}
	}
}

// TestPassiveBurstParentCancelJoinsWindow: cancelling the scheduler's PARENT
// context (not just close) releases the worker-owned wait and joins promptly,
// with no provider turn started.
func TestPassiveBurstParentCancelJoinsWindow(t *testing.T) {
	a, _ := e2eApp(t)
	parent, cancelParent := context.WithCancel(context.Background())
	a.mu.Lock()
	a.sched = newScheduler(parent, a.Logger)
	a.mu.Unlock()
	a.sched.mu.Lock()
	a.sched.burstWindow = 10 * time.Second
	a.sched.mu.Unlock()
	t.Cleanup(func() { _ = a.sched.close(context.Background()) })
	p := &burstProvider{reply: "oke"}
	wireBurst(t, a, p, 100)
	a.HandleInboundMessage(context.Background(), passiveEvent("pc1", passiveChat, passiveUser, burstText("halo")))

	deadline := time.Now().Add(3 * time.Second)
	for a.sched.status().Busy == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if a.sched.status().Busy == 0 {
		t.Fatal("burst job never started")
	}
	cancelParent()
	start := time.Now()
	if err := a.sched.close(context.Background()); err != nil {
		t.Fatalf("close after parent cancel = %v, want a joined wait", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("close took %s after a parent cancel", elapsed)
	}
	if calls, _ := p.snapshot(); calls != 0 {
		t.Fatalf("provider calls = %d, want 0 after a cancelled burst", calls)
	}
}

// TestPassiveBurstBusyAtAILimit: at the queue bound the frame takes the normal
// backpressure path (one busy reply, no lease, no turn).
func TestPassiveBurstBusyAtAILimit(t *testing.T) {
	a := burstApp(t, 120*time.Millisecond)
	p := &burstProvider{reply: "oke"}
	replies := wireBurst(t, a, p, 100)
	a.sched.mu.Lock()
	a.sched.aiQueued = schedAILimit
	a.sched.mu.Unlock()

	a.HandleInboundMessage(context.Background(), passiveEvent("bz1", passiveChat, passiveUser, burstText("halo")))
	select {
	case text := <-replies.ch:
		if !strings.Contains(text, "ramai") {
			t.Fatalf("busy reply = %q", text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no busy reply at the AI bound")
	}
	if calls, _ := p.snapshot(); calls != 0 {
		t.Fatalf("provider calls = %d, want 0", calls)
	}
	if rows := passiveLedger(t, a); len(rows) != 0 {
		t.Fatalf("ledger = %+v, want no reservation on a busy frame", rows)
	}
	a.sched.mu.Lock()
	a.sched.aiQueued = 0
	a.sched.mu.Unlock()
}

// TestPassiveBurstImagesMerge is the media coalescing contract that replaces the
// old text-only exclusion: two image bubbles become ONE turn, BOTH images are
// handed to the model, and each keeps its own 5-credit lease.
func TestPassiveBurstImagesMerge(t *testing.T) {
	a := burstApp(t, 120*time.Millisecond)
	p := &burstProvider{reply: "oke"}
	wireBurst(t, a, p, 100)
	burstDeps(a).AI.Config.PELEnabled = false // direct vision path: one call per turn
	png := passivePNG(t)
	setBurstDownloads(a, &burstDownloads{byKey: map[string]burstDownload{
		"md1": {data: png, mime: "image/png"},
		"md2": {data: png, mime: "image/png"},
	}})
	ctx := context.Background()
	a.HandleInboundMessage(ctx, passiveEvent("md1", passiveChat, passiveUser, passiveImage("apa ini")))
	a.HandleInboundMessage(ctx, passiveEvent("md2", passiveChat, passiveUser, passiveImage("yang ini")))
	waitAIIdle(t, a.sched)
	if calls, _ := p.snapshot(); calls != 1 {
		t.Fatalf("provider calls = %d, want ONE merged media turn", calls)
	}
	images := p.imageSnapshot()
	if len(images) != 2 || !bytes.Equal(images[0], png) || !bytes.Equal(images[1], png) {
		t.Fatalf("images handed to the model = %d, want both sources", len(images))
	}
	rows := passiveLedger(t, a)
	if len(rows) != 2 {
		t.Fatalf("ledger = %+v, want two rows", rows)
	}
	for _, r := range rows {
		if r.Cost != 5 || r.Status != "committed" {
			t.Fatalf("ledger = %+v, want each image at its own 5", rows)
		}
	}
}

// TestPassiveBurstKeysRejectForeignFrames covers the merge key directly: PN and
// LID namespaces never mix, and a different quote identity never merges.
func TestPassiveBurstKeysRejectForeignFrames(t *testing.T) {
	b := &passiveBurst{
		chat: passiveChat, key: "6281111111111@s.whatsapp.net", quotes: "",
		frames: []burstFrame{{senderKey: "6281111111111@s.whatsapp.net"}},
		wake:   make(chan struct{}),
	}
	if b.tryAttach(burstFrame{senderKey: "6281111111111@lid"}) {
		t.Fatal("a LID frame merged into a PN burst (digit inference)")
	}
	if b.tryAttach(burstFrame{senderKey: "6281111111111@s.whatsapp.net", quoteKey: "id:q1|628777@s.whatsapp.net"}) {
		t.Fatal("a quoted frame merged into an unquoted burst")
	}
	if !b.tryAttach(burstFrame{senderKey: "6281111111111@s.whatsapp.net"}) {
		t.Fatal("an identical sender did not merge")
	}
	q := &passiveBurst{
		chat: passiveChat, key: "6281111111111@s.whatsapp.net", quotes: "id:q1|628777@s.whatsapp.net",
		frames: []burstFrame{{senderKey: "6281111111111@s.whatsapp.net", quoteKey: "id:q1|628777@s.whatsapp.net"}},
		wake:   make(chan struct{}),
	}
	if q.tryAttach(burstFrame{senderKey: "6281111111111@s.whatsapp.net", quoteKey: "id:q2|628777@s.whatsapp.net"}) {
		t.Fatal("frames quoting different messages merged")
	}
	if !q.tryAttach(burstFrame{senderKey: "6281111111111@s.whatsapp.net", quoteKey: "id:q1|628777@s.whatsapp.net"}) {
		t.Fatal("frames quoting the same message did not merge")
	}
}

// TestPassiveBurstMediaTextImageText is the W6 media contract through the real
// inbound path: text + image + text coalesce into ONE turn, the image is handed
// to the model once, and every original keeps its own lease (text 1, image 5).
func TestPassiveBurstMediaTextImageText(t *testing.T) {
	a := burstApp(t, 150*time.Millisecond)
	p := &burstProvider{reply: "oke"}
	wireBurst(t, a, p, 100)
	burstDeps(a).AI.Config.PELEnabled = false // direct vision path: one call per turn
	png := passivePNG(t)
	setBurstDownloads(a, &burstDownloads{byKey: map[string]burstDownload{
		"mi2": {data: png, mime: "image/png"},
	}})
	ctx := context.Background()
	for _, ev := range []*events.Message{
		passiveEvent("mi1", passiveChat, passiveUser, burstText("satu")),
		passiveEvent("mi2", passiveChat, passiveUser, passiveImage("apa ini")),
		passiveEvent("mi3", passiveChat, passiveUser, burstText("tiga")),
	} {
		a.HandleInboundMessage(ctx, ev)
	}
	waitAIIdle(t, a.sched)

	calls, texts := p.snapshot()
	if calls != 1 || len(texts) != 1 {
		t.Fatalf("provider calls/turns = %d/%d, want ONE merged turn", calls, len(texts))
	}
	for _, want := range []string{"satu", "apa ini", "tiga"} {
		if !strings.Contains(texts[0], want) {
			t.Fatalf("merged turn %q missing %q", texts[0], want)
		}
	}
	images := p.imageSnapshot()
	if len(images) != 1 || !bytes.Equal(images[0], png) {
		t.Fatalf("images handed to the model = %d, want the source image once", len(images))
	}
	rows := passiveLedger(t, a)
	if len(rows) != 3 {
		t.Fatalf("ledger = %+v, want one row per original", rows)
	}
	var costs []int64
	for _, r := range rows {
		if r.Status != "committed" {
			t.Fatalf("ledger = %+v, want committed", rows)
		}
		costs = append(costs, r.Cost)
	}
	sort.Slice(costs, func(i, j int) bool { return costs[i] < costs[j] })
	if costs[0] != 1 || costs[1] != 1 || costs[2] != 5 {
		t.Fatalf("per-original costs = %v, want text 1, text 1, image 5", costs)
	}
}

// TestPassiveBurstAudioTranscript: a voice note plus a text bubble coalesce into
// one turn; the voice is transcribed once and billed its own 5.
func TestPassiveBurstAudioTranscript(t *testing.T) {
	a := burstApp(t, 150*time.Millisecond)
	p := &burstProvider{reply: "oke"}
	wireBurst(t, a, p, 100)
	burstDeps(a).AI.Config.PELEnabled = false // direct path: one call per turn
	a.Env.XTermAPIKey = "burst-xterm-key"
	a.Env.XTermAPIURL = "http://93.184.216.34"
	fake := &bridgeProviderHTTP{}
	deps := burstDeps(a)
	deps.ProviderHTTPClient = &http.Client{Transport: fake}
	deps.ProviderLookup = bridgePublicLookup()
	fake.serve = func(req *http.Request, _ []byte) *http.Response {
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/api/audioProcessing/transcribe") {
			return bridgeHTTPResponse(req, http.StatusOK, "application/json", []byte(`{"text":"halo dunia"}`))
		}
		return bridgeHTTPResponse(req, http.StatusNotFound, "text/plain", nil)
	}
	dl := &burstDownloads{byKey: map[string]burstDownload{
		"au1": {data: []byte("ID3voice-note-bytes"), mime: "audio/mpeg"},
	}}
	setBurstDownloads(a, dl)
	ctx := context.Background()
	a.HandleInboundMessage(ctx, passiveEvent("au1", passiveChat, passiveUser, passiveAudio()))
	a.HandleInboundMessage(ctx, passiveEvent("au2", passiveChat, passiveUser, burstText("lanjut")))
	waitAIIdle(t, a.sched)

	calls, texts := p.snapshot()
	if calls != 1 || len(texts) != 1 {
		t.Fatalf("provider calls = %d, want one turn", calls)
	}
	for _, want := range []string{"lanjut", "halo dunia"} {
		if !strings.Contains(texts[0], want) {
			t.Fatalf("merged turn %q missing %q", texts[0], want)
		}
	}
	if n := dl.count("au1"); n != 1 {
		t.Fatalf("voice downloads = %d, want the source transcribed once", n)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 2 {
		t.Fatalf("ledger = %+v, want two rows", rows)
	}
	var costs []int64
	for _, r := range rows {
		costs = append(costs, r.Cost)
	}
	sort.Slice(costs, func(i, j int) bool { return costs[i] < costs[j] })
	if costs[0] != 1 || costs[1] != 5 {
		t.Fatalf("per-original costs = %v, want text 1 + audio 5", costs)
	}
}

// TestPassiveBurstIdenticalQuoteProcessedOnce: two bubbles quoting the SAME image
// share one quoted leaf; it is downloaded and handed to the model at most once,
// while each bubble is billed its own 5.
func TestPassiveBurstIdenticalQuoteProcessedOnce(t *testing.T) {
	a := burstApp(t, 150*time.Millisecond)
	p := &burstProvider{reply: "oke"}
	wireBurst(t, a, p, 100)
	burstDeps(a).AI.Config.PELEnabled = false // direct vision path: one call per turn
	png := passivePNG(t)
	dl := &burstDownloads{byKey: map[string]burstDownload{
		"quote:quoted-1": {data: png, mime: "image/png"},
	}}
	setBurstDownloads(a, dl)
	ctx := context.Background()
	a.HandleInboundMessage(ctx, passiveEvent("qi1", passiveChat, passiveUser, passiveQuoted("apa ini", passiveImage(""))))
	a.HandleInboundMessage(ctx, passiveEvent("qi2", passiveChat, passiveUser, passiveQuoted("yang ini", passiveImage(""))))
	waitAIIdle(t, a.sched)

	if calls, _ := p.snapshot(); calls != 1 {
		t.Fatalf("provider calls = %d, want one turn", calls)
	}
	if images := p.imageSnapshot(); len(images) != 1 {
		t.Fatalf("quoted image parts = %d, want exactly one for the shared quote", len(images))
	}
	if n := dl.count("quote:quoted-1"); n != 1 {
		t.Fatalf("quoted image downloads = %d, want at most once", n)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 2 || rows[0].Cost != 5 || rows[1].Cost != 5 {
		t.Fatalf("ledger = %+v, want two quoted-image leases at 5", rows)
	}
}

// TestPassiveBurstDeniedSourceExcludedFromMedia: a bubble rejected by its own
// rate limit is not merged and its text never reaches the model; the accepted
// image still runs and is billed alone.
func TestPassiveBurstDeniedSourceExcludedFromMedia(t *testing.T) {
	a := burstApp(t, 150*time.Millisecond)
	p := &burstProvider{reply: "oke"}
	replies := wireBurst(t, a, p, 100)
	burstDeps(a).AI.Config.PELEnabled = false // direct vision path: one call per turn
	a.Dispatcher.DefaultRateLimitPerMin = 1
	setBurstDownloads(a, &burstDownloads{byKey: map[string]burstDownload{
		"dm1": {data: passivePNG(t), mime: "image/png"},
	}})
	ctx := context.Background()
	a.HandleInboundMessage(ctx, passiveEvent("dm1", passiveChat, passiveUser, passiveImage("apa ini")))
	a.HandleInboundMessage(ctx, passiveEvent("dm2", passiveChat, passiveUser, burstText("teks ditolak")))
	waitAIIdle(t, a.sched)

	calls, texts := p.snapshot()
	if calls != 1 || len(texts) != 1 {
		t.Fatalf("provider calls = %d, want one turn", calls)
	}
	if strings.Contains(texts[0], "teks ditolak") {
		t.Fatalf("rate-limited bubble leaked into the turn: %q", texts[0])
	}
	got := replies.snapshot()
	if len(got) != 2 || !strings.Contains(got[0], "sabar dulu") {
		t.Fatalf("replies = %q, want rejection then answer", got)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 1 || rows[0].Cost != 5 || rows[0].Status != "committed" {
		t.Fatalf("ledger = %+v, want only the accepted image at 5", rows)
	}
}

// TestPassiveBurstChildActionOnce: a model action over a two-bubble burst runs
// the child command ONCE (one child lease), with the two outer leases intact.
func TestPassiveBurstChildActionOnce(t *testing.T) {
	a := burstApp(t, 150*time.Millisecond)
	a.Env.XTermAPIKey = "burst-xterm-key"
	a.Env.XTermAPIURL = "http://93.184.216.34"
	fake := &bridgeProviderHTTP{}
	sent := &bridgeSentMedia{}
	download := &bridgeMediaDownload{}
	deps := burstDeps(a)
	deps.ProviderHTTPClient = &http.Client{Transport: fake}
	deps.ProviderLookup = bridgePublicLookup()
	deps.Media = sent
	deps.DownloadMedia = download.fn(bridgeTinyMP4(), "video/mp4")
	fake.serve = func(req *http.Request, _ []byte) *http.Response {
		switch {
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/api/tools/video-enhancer"):
			return bridgeHTTPResponse(req, http.StatusOK, "application/json",
				[]byte(`{"status":"done","video":{"url":"http://93.184.216.34/out.mp4"}}`))
		case req.Method == http.MethodGet && req.URL.Path == "/out.mp4":
			return bridgeHTTPResponse(req, http.StatusOK, "video/mp4", bridgeTinyMP4())
		}
		return bridgeHTTPResponse(req, http.StatusNotFound, "text/plain", nil)
	}
	wireBurst(t, a, &burstProvider{reply: "oke"}, 100)
	// An action turn is terminal: the child's own output is delivered, so the
	// model is asked exactly once (the tool round) and never synthesizes again.
	p := &scriptedMemoryProvider{call: bridgeActionCall(t, "action_videoenhance", `{}`), text: "oke"}
	deps.AI.Provider = p
	ctx := context.Background()
	a.HandleInboundMessage(ctx, passiveEvent("cv1", passiveChat, passiveUser, passiveQuoted("enhance video ini", passiveVideo(""))))
	a.HandleInboundMessage(ctx, passiveEvent("cv2", passiveChat, passiveUser, passiveQuoted("tolong ya", passiveVideo(""))))
	waitAIIdle(t, a.sched)

	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_videoenhance") {
		t.Fatalf("provider rounds = %d, want one tool round", len(p.reqs))
	}
	rows := passiveLedger(t, a)
	var outer, child int
	for _, r := range rows {
		switch r.Command {
		case "rhin":
			outer++
			if r.Cost != 1 || r.Status != "committed" {
				t.Fatalf("outer ledger = %+v", rows)
			}
		case "vhd":
			child++
			if r.Cost != 20 || r.Status != "committed" {
				t.Fatalf("child ledger = %+v", rows)
			}
		}
	}
	if outer != 2 || child != 1 {
		t.Fatalf("ledger = %+v, want 2 outer leases + exactly ONE child lease", rows)
	}
}

// TestBurstPanicJournalIsNoRetry pins the panic contract: a frame whose burst
// panicked after delivery may never be replayed by a redelivery.
func TestBurstPanicJournalIsNoRetry(t *testing.T) {
	a, _ := e2eApp(t)
	if a.Deduper == nil {
		t.Fatal("no deduper")
	}
	env := ingest.Envelope{ChatJID: passiveChat, MessageID: "pn1", Command: "rhin"}
	if got := a.Deduper.Acquire(passiveChat, "pn1", time.Now()); got != ingest.AcquireProcess {
		t.Fatalf("acquire = %v", got)
	}
	a.journalNoRetry(a.Deduper, env)
	if got := a.Deduper.Acquire(passiveChat, "pn1", time.Now()); got != ingest.AcquireDuplicate {
		t.Fatalf("panicked frame = %v, want Duplicate (never retryable)", got)
	}
}

// TestPassiveBurstCancelDropsEveryOriginal audits the accounting: a cancelled
// window drops every attached original, the queue ends at zero, and no turn runs.
func TestPassiveBurstCancelDropsEveryOriginal(t *testing.T) {
	a := burstApp(t, 10*time.Second)
	p := &burstProvider{reply: "oke"}
	wireBurst(t, a, p, 100)
	ctx := context.Background()
	for _, id := range []string{"cd1", "cd2", "cd3"} {
		a.HandleInboundMessage(ctx, passiveEvent(id, passiveChat, passiveUser, burstText("pesan "+id)))
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := a.sched.status()
		if st.Busy == 1 && st.Queued == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st := a.sched.status(); st.Busy != 1 || st.Queued != 2 {
		t.Fatalf("before cancel = %+v, want the popped burst waiting on 2 more originals", st)
	}
	if err := a.sched.close(context.Background()); err != nil {
		t.Fatalf("close = %v", err)
	}
	st := a.sched.status()
	if st.Queued != 0 || st.Busy != 0 {
		t.Fatalf("status after cancel = %+v, want an empty queue", st)
	}
	if st.Dropped != 3 {
		t.Fatalf("dropped = %d, want every original (3)", st.Dropped)
	}
	if calls, _ := p.snapshot(); calls != 0 {
		t.Fatalf("provider calls = %d, want 0", calls)
	}
}

// burstUserText is the LAST user message's text in one provider request.
func burstUserText(req ai.ChatRequest) string {
	var out string
	for _, msg := range req.Messages {
		if msg.Role == ai.RoleUser {
			out = msg.Text
		}
	}
	return out
}

// TestPassiveBurstCaptionImageAssociation proves each source's caption stays
// attached to ITS image: the labels carry the input ordinal and the images reach
// the model in the same arrival order.
func TestPassiveBurstCaptionImageAssociation(t *testing.T) {
	a := burstApp(t, 150*time.Millisecond)
	p := &burstProvider{reply: "oke"}
	wireBurst(t, a, p, 100)
	burstDeps(a).AI.Config.PELEnabled = false // one direct vision call
	cat := burstPNG(t, color.RGBA{R: 255, A: 255})
	dog := burstPNG(t, color.RGBA{G: 255, A: 255})
	setBurstDownloads(a, &burstDownloads{byKey: map[string]burstDownload{
		"ca1": {data: cat, mime: "image/png"},
		"ca2": {data: dog, mime: "image/png"},
	}})
	ctx := context.Background()
	a.HandleInboundMessage(ctx, passiveEvent("ca1", passiveChat, passiveUser, passiveImage("kucing")))
	a.HandleInboundMessage(ctx, passiveEvent("ca2", passiveChat, passiveUser, passiveImage("anjing")))
	waitAIIdle(t, a.sched)

	reqs := p.reqSnapshot()
	if len(reqs) != 1 {
		t.Fatalf("provider calls = %d, want one merged vision turn", len(reqs))
	}
	images := p.imageSnapshot()
	if len(images) != 2 || !bytes.Equal(images[0], cat) || !bytes.Equal(images[1], dog) {
		t.Fatalf("images = %d, want source order [cat, dog]", len(images))
	}
	text := burstUserText(reqs[0])
	i1, i2 := strings.Index(text, "input 1 · pengirim · gambar"), strings.Index(text, "input 2 · pengirim · gambar")
	ki, ai := strings.Index(text, "kucing"), strings.Index(text, "anjing")
	if i1 < 0 || i2 < 0 || ki < i1 || ki > i2 || ai < i2 {
		t.Fatalf("captions not attached to their ordinals: %q", text)
	}
}

// TestPassiveBurstSoleSiblingMediaOffersAction: the anchor is text and the only
// media is a SIBLING image. The sole media kind must be exposed so the action is
// offered, and the sibling's caption is labeled input 2 (not the anchor).
func TestPassiveBurstSoleSiblingMediaOffersAction(t *testing.T) {
	a := burstApp(t, 150*time.Millisecond)
	p := &burstProvider{reply: "oke"}
	wireBurst(t, a, p, 100) // PEL on: tools are offered with media
	setBurstDownloads(a, &burstDownloads{byKey: map[string]burstDownload{
		"so2": {data: passivePNG(t), mime: "image/png"},
	}})
	ctx := context.Background()
	a.HandleInboundMessage(ctx, passiveEvent("so1", passiveChat, passiveUser, burstText("tolong edit gambar ini")))
	a.HandleInboundMessage(ctx, passiveEvent("so2", passiveChat, passiveUser, passiveImage("kucing")))
	a.HandleInboundMessage(ctx, passiveEvent("so3", passiveChat, passiveUser, burstText("makasih")))
	waitAIIdle(t, a.sched)

	reqs := p.reqSnapshot()
	if len(reqs) == 0 {
		t.Fatal("provider was not called")
	}
	if !offeredTool(reqs[0], "action_imageedit") {
		t.Fatalf("sole sibling image did not offer action_imageedit")
	}
	text := burstUserText(reqs[0])
	if !strings.Contains(text, "input 2 · pengirim · gambar") || !strings.Contains(text, "kucing") {
		t.Fatalf("sibling caption lost its ordinal: %q", text)
	}
}

// TestPassiveBurstAmbiguousMediaDeniesAction: image + audio is two media items,
// so NO media action may be offered without an explicit user reference.
func TestPassiveBurstAmbiguousMediaDeniesAction(t *testing.T) {
	a := burstApp(t, 150*time.Millisecond)
	p := &burstProvider{reply: "oke"}
	wireBurst(t, a, p, 100)
	a.Env.XTermAPIKey = "burst-xterm-key"
	a.Env.XTermAPIURL = "http://93.184.216.34"
	fake := &bridgeProviderHTTP{}
	deps := burstDeps(a)
	deps.ProviderHTTPClient = &http.Client{Transport: fake}
	deps.ProviderLookup = bridgePublicLookup()
	fake.serve = func(req *http.Request, _ []byte) *http.Response {
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/api/audioProcessing/transcribe") {
			return bridgeHTTPResponse(req, http.StatusOK, "application/json", []byte(`{"text":"halo"}`))
		}
		return bridgeHTTPResponse(req, http.StatusNotFound, "text/plain", nil)
	}
	setBurstDownloads(a, &burstDownloads{byKey: map[string]burstDownload{
		"am1": {data: passivePNG(t), mime: "image/png"},
		"am2": {data: []byte("ID3voice-note-bytes"), mime: "audio/mpeg"},
	}})
	ctx := context.Background()
	a.HandleInboundMessage(ctx, passiveEvent("am1", passiveChat, passiveUser, passiveImage("kucing")))
	a.HandleInboundMessage(ctx, passiveEvent("am2", passiveChat, passiveUser, passiveAudio()))
	waitAIIdle(t, a.sched)

	reqs := p.reqSnapshot()
	if len(reqs) == 0 {
		t.Fatal("provider was not called")
	}
	if len(reqs[0].Tools) == 0 {
		t.Fatal("no tools offered at all; cannot prove the media actions were denied")
	}
	if offeredTool(reqs[0], "action_imageedit") || offeredTool(reqs[0], "action_transcribe") {
		t.Fatal("ambiguous multi-media burst offered a media action without a reference")
	}
	text := burstUserText(reqs[0])
	if !strings.Contains(text, "input 1 · pengirim · gambar") || !strings.Contains(text, "input 2 · pengirim · voice") {
		t.Fatalf("per-source labels missing: %q", text)
	}
}

// TestPassiveBurstQuoteImageOnlyWhenSelected: every source has its own image, so
// the SHARED quote image is never downloaded (current-first); when no source has
// its own image, the shared quote is processed exactly once.
func TestPassiveBurstQuoteImageOnlyWhenSelected(t *testing.T) {
	a := burstApp(t, 150*time.Millisecond)
	p := &burstProvider{reply: "oke"}
	wireBurst(t, a, p, 100)
	burstDeps(a).AI.Config.PELEnabled = false
	first := burstPNG(t, color.RGBA{R: 255, A: 255})
	second := burstPNG(t, color.RGBA{G: 255, A: 255})
	quote := burstPNG(t, color.RGBA{B: 255, A: 255})
	dl := &burstDownloads{byKey: map[string]burstDownload{
		"qc1":            {data: first, mime: "image/png"},
		"qc2":            {data: second, mime: "image/png"},
		"quote:quoted-1": {data: quote, mime: "image/png"},
	}}
	setBurstDownloads(a, dl)
	ctx := context.Background()
	a.HandleInboundMessage(ctx, passiveEvent("qc1", passiveChat, passiveUser, burstImageQuoted("kucing", passiveImage(""))))
	a.HandleInboundMessage(ctx, passiveEvent("qc2", passiveChat, passiveUser, burstImageQuoted("anjing", passiveImage(""))))
	waitAIIdle(t, a.sched)

	images := p.imageSnapshot()
	if len(images) != 2 || !bytes.Equal(images[0], first) || !bytes.Equal(images[1], second) {
		t.Fatalf("images = %d, want only the two own images", len(images))
	}
	if n := dl.count("quote:quoted-1"); n != 0 {
		t.Fatalf("shared quote downloaded %d times even though every source had its own image", n)
	}
	if text := burstUserText(p.reqSnapshot()[0]); strings.Contains(text, "kutipan") {
		t.Fatalf("unselected quote leaked a block: %q", text)
	}
}

// TestPassiveBurstContextOverflowIsUsage: when the whole extracted document
// context cannot fit, the turn fails BEFORE the provider with one usage hint and
// a full refund — never a silent cut.
func TestPassiveBurstContextOverflowIsUsage(t *testing.T) {
	a := burstApp(t, 150*time.Millisecond)
	p := &burstProvider{reply: "oke"}
	wireBurst(t, a, p, 100)
	burstDeps(a).AI.Config.PELEnabled = false
	burstDeps(a).DocExtractor = burstPDFExtractor()
	deps := burstDeps(a)
	deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return burstPDFBytes(), "application/pdf", nil
	}
	ctx := context.Background()
	a.HandleInboundMessage(ctx, burstPDFEnv("ov1", "ringkas satu"))
	a.HandleInboundMessage(ctx, burstPDFEnv("ov2", "ringkas dua"))
	waitAIIdle(t, a.sched)

	if calls, _ := p.snapshot(); calls != 0 {
		t.Fatalf("provider calls = %d, want 0 on context overflow", calls)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 2 {
		t.Fatalf("ledger = %+v, want two rows", rows)
	}
	for _, r := range rows {
		if r.Status != "refunded" || r.Refunded != r.Cost {
			t.Fatalf("ledger = %+v, want a full refund for every original", rows)
		}
	}
	replies := a.Dispatcher.Reply.(*burstReply).snapshot()
	if len(replies) != 1 || !strings.Contains(replies[0], "kepanjangan") {
		t.Fatalf("replies = %q, want one honest context-limit hint", replies)
	}
}

// TestPassiveBurstSplitsMetadataOversize: a metadata-known oversize frame starts
// its OWN burst instead of making every individually-valid frame fail.
func TestPassiveBurstSplitsMetadataOversize(t *testing.T) {
	a := burstApp(t, 120*time.Millisecond)
	p := &burstProvider{reply: "oke"}
	wireBurst(t, a, p, 100)
	burstDeps(a).AI.Config.PELEnabled = false
	first := burstPNG(t, color.RGBA{R: 255, A: 255})
	second := burstPNG(t, color.RGBA{G: 255, A: 255})
	setBurstDownloads(a, &burstDownloads{byKey: map[string]burstDownload{
		"sz1": {data: first, mime: "image/png"},
		"sz2": {data: second, mime: "image/png"},
	}})
	ctx := context.Background()
	a.HandleInboundMessage(ctx, passiveEvent("sz1", passiveChat, passiveUser, burstImageSized("satu", 8<<20)))
	a.HandleInboundMessage(ctx, passiveEvent("sz2", passiveChat, passiveUser, burstImageSized("dua", 8<<20)))
	waitAIIdle(t, a.sched)

	if calls, _ := p.snapshot(); calls != 2 {
		t.Fatalf("provider calls = %d, want the oversize burst split into two turns", calls)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 2 {
		t.Fatalf("ledger = %+v, want both frames billed", rows)
	}
	for _, r := range rows {
		if r.Cost != 5 || r.Status != "committed" {
			t.Fatalf("ledger = %+v, want two committed image leases", rows)
		}
	}
}

func TestBurstMediaSizeDoesNotOverflow(t *testing.T) {
	env := ingest.Envelope{Media: ingest.MediaInfo{Kind: ingest.MediaImage, Size: ^uint64(0)}}
	if got := burstFrameBytes(env); got != aiBurstMediaBytes+1 {
		t.Fatalf("own bytes=%d, want conservative over-cap sentinel", got)
	}
	env.Quoted = &ingest.QuotedMessage{Media: env.Media}
	if got := burstQuoteMediaBytes(env); got != aiBurstMediaBytes+1 {
		t.Fatalf("quote bytes=%d, want conservative over-cap sentinel", got)
	}
}

// TestPassiveBurstWrapperPanicJournalsAllNoRetry drives the ACTUAL wrapper: a
// panic inside DispatchAdmittedBurst must journal every original no-retry, not
// leave one replayable.
func TestPassiveBurstWrapperPanicJournalsAllNoRetry(t *testing.T) {
	a, _ := e2eApp(t)
	frames := []dispatch.BurstFrame{
		{Env: ingest.Envelope{ChatJID: passiveChat, SenderJID: passiveUser, MessageID: "pw1", Command: "rhin", Kind: ingest.KindMessage}},
		{Env: ingest.Envelope{ChatJID: passiveChat, SenderJID: passiveUser, MessageID: "pw2", Command: "rhin", Kind: ingest.KindMessage}},
	}
	for _, f := range frames {
		if got := a.Deduper.Acquire(f.Env.ChatJID, f.Env.MessageID, time.Now()); got != ingest.AcquireProcess {
			t.Fatalf("admit %s = %v", f.Env.MessageID, got)
		}
	}
	// A dispatcher with no credit service panics inside DispatchAdmittedBurst
	// before the handler; the wrapper must recover and journal every frame.
	panicDispatcher := &dispatch.Dispatcher{Router: a.Router, Deduper: a.Deduper, Logger: a.Logger}
	a.dispatchPassiveBurst(context.Background(), panicDispatcher, frames)

	for _, f := range frames {
		if got := a.Deduper.Acquire(f.Env.ChatJID, f.Env.MessageID, time.Now()); got != ingest.AcquireDuplicate {
			t.Fatalf("panicked frame %s = %v, want Duplicate (never retryable)", f.Env.MessageID, got)
		}
	}
}
