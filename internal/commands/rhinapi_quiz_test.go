package commands

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// Synthetic quiz fixtures only — no production answers here.
var quizSecrets = []string{"kunci-rahasia-sintetis", "jawaban-sintetis", "tebakan-sintetis"}

type quizFakeReply struct {
	texts  []string
	native []*waE2E.Message
	err    error
}

func (m *quizFakeReply) ReplyText(_ context.Context, _, _, _, text string) error {
	if m.err != nil {
		return m.err
	}
	m.texts = append(m.texts, text)
	return nil
}
func (m *quizFakeReply) React(context.Context, string, string, string) error { return nil }
func (m *quizFakeReply) RevokeMessage(context.Context, string, string, string) error {
	return nil
}
func (m *quizFakeReply) Send(_ context.Context, _ string, msg *waE2E.Message) error {
	m.native = append(m.native, msg)
	return m.err
}

func quizSetup(t *testing.T, fetch rhinapiQuizFetchFunc, media MediaMessenger) (*rhinapiQuiz, *dispatch.Router, *quizFakeReply, *Deps) {
	t.Helper()
	deps := &Deps{Media: media}
	q := newRhinAPIQuiz(deps)
	// Keep the default image fetch (public-URL guards stay real); the fetch seam
	// below only replaces the provider quiz call.
	if fetch != nil {
		q.fetchQuiz = fetch
	}
	reg := dispatch.NewRegistry()
	if err := q.register(reg); err != nil {
		t.Fatalf("register quiz: %v", err)
	}
	return q, reg.Freeze(), &quizFakeReply{}, deps
}

func quizCC(chat, sender, cmd, raw string, args []string, reply dispatch.ReplyMessenger) *dispatch.CommandContext {
	env := ingest.Envelope{
		MessageID: "qmsg", ChatJID: chat, SenderJID: sender, Command: cmd,
		Prefix: ".", RawArgs: raw, Args: args, Kind: ingest.KindMessage,
	}
	return &dispatch.CommandContext{Envelope: env, Reply: reply}
}

func quizCall(t *testing.T, router *dispatch.Router, cc *dispatch.CommandContext) error {
	t.Helper()
	route, ok := router.Lookup(cc.Envelope.Command)
	if !ok {
		t.Fatalf("route %q not registered", cc.Envelope.Command)
	}
	return route.Spec.Handler(context.Background(), cc)
}

func quizRequireLeakFree(t *testing.T, err error, texts []string, what string) {
	t.Helper()
	joined := strings.Join(texts, "\n")
	if err != nil {
		joined += "\n" + err.Error()
	}
	for _, secret := range quizSecrets {
		if strings.Contains(joined, secret) {
			t.Fatalf("%s leaked answer %q", what, secret)
		}
	}
}

func quizRequireUsage(t *testing.T, err error, what string) {
	t.Helper()
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("%s: err=%v, want UsageError", what, err)
	}
}

// TestRhinAPIQuizNewRoundOnceNoAnswersLeak: one fetch, question shown, no
// answer rendered, round answerable afterwards exactly once.
func TestRhinAPIQuizNewRoundOnceNoAnswersLeak(t *testing.T) {
	calls := 0
	q, router, reply, _ := quizSetup(t, func(context.Context, string) (rhinapiQuizQuestion, error) {
		calls++
		return rhinapiQuizQuestion{
			Type: "tebakgambar", Question: "Apa nama hewan di gambar ini?",
			Answers: []string{"kunci-rahasia-sintetis"},
		}, nil
	}, &quizFakeMedia{})
	cc := quizCC("chat1@g.us", "user1@s.whatsapp.net", "kuis", "tebakgambar", []string{"tebakgambar"}, reply)
	if err := quizCall(t, router, cc); err != nil {
		t.Fatalf("start: %v", err)
	}
	if calls != 1 {
		t.Fatalf("fetch calls=%d want 1", calls)
	}
	if len(reply.texts) != 1 || !strings.Contains(reply.texts[0], "Apa nama hewan di gambar ini?") {
		t.Fatalf("prompt = %q", reply.texts)
	}
	quizRequireLeakFree(t, nil, reply.texts, "prompt")
	if q.store.count() != 1 {
		t.Fatalf("store count=%d want 1", q.store.count())
	}
	// Second start while active: usage hint, no overwrite, no extra fetch.
	reply.texts = nil
	err := quizCall(t, router, quizCC("chat1@g.us", "user1@s.whatsapp.net", "kuis", "asahotak", []string{"asahotak"}, reply))
	quizRequireUsage(t, err, "double start")
	if calls != 1 {
		t.Fatalf("double start fetched again calls=%d", calls)
	}
}

// TestRhinAPIQuizAnswerCorrectIncorrect: wrong stays open with no leak; the
// canonical answer (case/space/punct normalized) closes the round once.
func TestRhinAPIQuizAnswerCorrectIncorrect(t *testing.T) {
	_, router, reply, _ := quizSetup(t, func(context.Context, string) (rhinapiQuizQuestion, error) {
		return rhinapiQuizQuestion{
			Type: "asahotak", Question: "Ibu kota?",
			Answers: []string{"Jakarta"},
		}, nil
	}, nil)
	start := quizCC("chat@g.us", "u@s.whatsapp.net", "kuis", "asahotak", []string{"asahotak"}, reply)
	if err := quizCall(t, router, start); err != nil {
		t.Fatal(err)
	}
	reply.texts = nil
	if err := quizCall(t, router, quizCC("chat@g.us", "u@s.whatsapp.net", "jawab", "salah", []string{"salah"}, reply)); err != nil {
		t.Fatalf("wrong answer: %v", err)
	}
	if len(reply.texts) != 1 || !strings.Contains(reply.texts[0], "belum tepat") {
		t.Fatalf("wrong reply=%q", reply.texts)
	}
	reply.texts = nil
	if err := quizCall(t, router, quizCC("chat@g.us", "u@s.whatsapp.net", "jawab", "  JAKARTA!! ", []string{"  JAKARTA!! "}, reply)); err != nil {
		t.Fatalf("correct answer: %v", err)
	}
	if len(reply.texts) != 1 || !strings.Contains(reply.texts[0], "benar!") {
		t.Fatalf("correct reply=%q", reply.texts)
	}
	reply.texts = nil
	err := quizCall(t, router, quizCC("chat@g.us", "u@s.whatsapp.net", "jawab", "Jakarta", []string{"Jakarta"}, reply))
	quizRequireUsage(t, err, "answer after close")
	quizRequireLeakFree(t, err, reply.texts, "answer turns")
}

// TestRhinAPIQuizFamily100SolvedTracking: every distinct answer counts,
// repeats are absorbed, the round closes only when all are solved, and no
// remaining answer is ever revealed.
func TestRhinAPIQuizFamily100SolvedTracking(t *testing.T) {
	_, router, reply, _ := quizSetup(t, func(context.Context, string) (rhinapiQuizQuestion, error) {
		return rhinapiQuizQuestion{
			Type: "family100", Question: "Sebutkan sesuatu yang ada di dapur",
			Answers: []string{"Kompor", "Panci", "tebakan-sintetis"},
		}, nil
	}, nil)
	if err := quizCall(t, router, quizCC("c@g.us", "u@s.whatsapp.net", "kuis", "family100", []string{"family100"}, reply)); err != nil {
		t.Fatal(err)
	}
	answer := func(text string) string {
		t.Helper()
		reply.texts = nil
		if err := quizCall(t, router, quizCC("c@g.us", "u@s.whatsapp.net", "jawab", text, []string{text}, reply)); err != nil {
			t.Fatalf("jawab %q: %v", text, err)
		}
		if len(reply.texts) != 1 {
			t.Fatalf("jawab %q replies=%q", text, reply.texts)
		}
		quizRequireLeakFree(t, nil, reply.texts, "family100 "+text)
		return reply.texts[0]
	}
	if out := answer("kompor"); !strings.Contains(out, "masih ada") {
		t.Fatalf("first family100 answer = %q", out)
	}
	if out := answer("Kompor"); !strings.Contains(out, "udah lu jawab") {
		t.Fatalf("repeat family100 answer = %q", out)
	}
	if out := answer("panci"); !strings.Contains(out, "masih ada") {
		t.Fatalf("second family100 answer = %q", out)
	}
	if out := answer("tebakan-sintetis"); !strings.Contains(out, "benar!") {
		t.Fatalf("final family100 answer = %q", out)
	}
}

// TestRhinAPIQuizWrongChatSenderCannotResolve: another chat or another sender
// (and a scope with an empty sender) never sees or closes the round.
func TestRhinAPIQuizWrongChatSenderCannotResolve(t *testing.T) {
	q, router, reply, _ := quizSetup(t, func(context.Context, string) (rhinapiQuizQuestion, error) {
		return rhinapiQuizQuestion{Type: "surah", Question: "?", Answers: []string{"Jakarta"}}, nil
	}, nil)
	if err := quizCall(t, router, quizCC("chatA@g.us", "owner@s.whatsapp.net", "kuis", "surah", []string{"surah"}, reply)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ chat, sender string }{
		{"chatB@g.us", "owner@s.whatsapp.net"},
		{"chatA@g.us", "other@s.whatsapp.net"},
		{"chatA@g.us", ""},
	} {
		err := quizCall(t, router, quizCC(tc.chat, tc.sender, "jawab", "Jakarta", []string{"Jakarta"}, reply))
		quizRequireUsage(t, err, "foreign jawab")
		err = quizCall(t, router, quizCC(tc.chat, tc.sender, "batalkuis", "", nil, reply))
		quizRequireUsage(t, err, "foreign batal")
	}
	if q.store.count() != 1 {
		t.Fatalf("foreign turns changed store count=%d", q.store.count())
	}
}

// TestRhinAPIQuizExpiryAndCancel: lazy expiry refuses with usage (no fetch, no
// notification path), and cancel removes exactly the caller's round once.
func TestRhinAPIQuizExpiryAndCancel(t *testing.T) {
	calls := 0
	q, router, reply, _ := quizSetup(t, func(context.Context, string) (rhinapiQuizQuestion, error) {
		calls++
		return rhinapiQuizQuestion{Type: "maths", Question: "1+1?", Answers: []string{"2"}}, nil
	}, nil)
	if err := quizCall(t, router, quizCC("c@g.us", "u@s.whatsapp.net", "kuis", "maths", []string{"maths"}, reply)); err != nil {
		t.Fatal(err)
	}
	q.store.mu.Lock()
	for _, r := range q.store.rounds {
		r.exp = time.Now().Add(-time.Minute)
	}
	q.store.mu.Unlock()
	err := quizCall(t, router, quizCC("c@g.us", "u@s.whatsapp.net", "jawab", "2", []string{"2"}, reply))
	quizRequireUsage(t, err, "expired answer")
	if calls != 1 {
		t.Fatalf("expired turn fetched calls=%d", calls)
	}
	// Fresh round, then cancel once; a second cancel is a usage hint.
	if err := quizCall(t, router, quizCC("c@g.us", "u@s.whatsapp.net", "kuis", "maths", []string{"maths"}, reply)); err != nil {
		t.Fatal(err)
	}
	reply.texts = nil
	if err := quizCall(t, router, quizCC("c@g.us", "u@s.whatsapp.net", "batalkuis", "", nil, reply)); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if len(reply.texts) != 1 || !strings.Contains(reply.texts[0], "dibatalin") {
		t.Fatalf("cancel reply=%q", reply.texts)
	}
	err = quizCall(t, router, quizCC("c@g.us", "u@s.whatsapp.net", "batalkuis", "", nil, reply))
	quizRequireUsage(t, err, "second cancel")
}

// TestRhinAPIQuizCapMalformedNilQuota: store cap, malformed payload variants,
// nil client, and a typed quota failure all fail without leak or leftover.
func TestRhinAPIQuizCapMalformedNilQuota(t *testing.T) {
	// Cap: 128 pending slots refuse the 129th with a usage hint.
	q, _, _, _ := quizSetup(t, nil, nil)
	for i := 0; i < rhinapiQuizMaxActive; i++ {
		scope := "cap." + strings.Repeat("x", i+1)
		if _, status := q.store.reserve(scope, "maths"); status != rhinapiQuizResOK {
			t.Fatalf("reserve %d status=%d want ok", i, status)
		}
	}
	if _, status := q.store.reserve("cap.overflow", "maths"); status != rhinapiQuizResFull {
		t.Fatalf("cap status=%d want full", status)
	}
	if q.store.count() != rhinapiQuizMaxActive {
		t.Fatalf("count=%d want %d", q.store.count(), rhinapiQuizMaxActive)
	}

	malformed := []struct {
		name string
		data rhinapiQuizQuestion
	}{
		{"empty answers", rhinapiQuizQuestion{Type: "maths", Question: "?", Answers: nil}},
		{"blank answer", rhinapiQuizQuestion{Type: "maths", Question: "?", Answers: []string{" "}}},
		{"too many answers", rhinapiQuizQuestion{Type: "maths", Question: "?", Answers: func() []string {
			out := make([]string, rhinapiQuizMaxAnswers+1)
			for i := range out {
				out[i] = "x"
			}
			return out
		}()}},
		{"no question or media", rhinapiQuizQuestion{Type: "maths", Answers: []string{"2"}}},
		{"bad image url", rhinapiQuizQuestion{Type: "maths", ImageURL: "javascript:alert(1)", Answers: []string{"2"}}},
		{"wrong type", rhinapiQuizQuestion{Type: "surah", Question: "?", Answers: []string{"2"}}},
	}
	for _, tc := range malformed {
		_, router, reply, _ := quizSetup(t, func(context.Context, string) (rhinapiQuizQuestion, error) {
			return tc.data, nil
		}, nil)
		err := quizCall(t, router, quizCC("c@g.us", "u@s.whatsapp.net", "kuis", "maths", []string{"maths"}, reply))
		if err == nil {
			t.Fatalf("%s: want error", tc.name)
		}
		if !errors.Is(err, errQuizMalformed) {
			t.Fatalf("%s: err=%v want errQuizMalformed", tc.name, err)
		}
		quizRequireLeakFree(t, err, reply.texts, tc.name)
	}

	// Nil client: honest usage hint, no store residue.
	q2 := newRhinAPIQuiz(&Deps{})
	if _, err := q2.fetchDefault(context.Background(), "maths"); !errors.Is(err, errQuizUnconfigured) {
		t.Fatalf("nil client err=%v want unconfigured", err)
	}
	reg := dispatch.NewRegistry()
	if err := q2.register(reg); err != nil {
		t.Fatal(err)
	}
	router := reg.Freeze()
	reply := &quizFakeReply{}
	err := quizCall(t, router, quizCC("c@g.us", "u@s.whatsapp.net", "kuis", "maths", []string{"maths"}, reply))
	quizRequireUsage(t, err, "unconfigured start")

	// Typed quota failure survives with its cause, store released.
	quota := &rhinapi.Error{Status: 429, Code: "rate_limited", Retryable: true}
	_, router3, reply3, _ := quizSetup(t, func(context.Context, string) (rhinapiQuizQuestion, error) {
		return rhinapiQuizQuestion{}, quota
	}, nil)
	err = quizCall(t, router3, quizCC("c@g.us", "u@s.whatsapp.net", "kuis", "maths", []string{"maths"}, reply3))
	var rerr *rhinapi.Error
	if !errors.As(err, &rerr) || rerr.Status != 429 {
		t.Fatalf("quota err=%v want typed 429 cause", err)
	}
	quizRequireLeakFree(t, err, reply3.texts, "quota")
}

// TestRhinAPIQuizConcurrentStartSingleFetch: two simultaneous starts claim one
// pending slot; only one provider call happens.
func TestRhinAPIQuizConcurrentStartSingleFetch(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	_, router, _, _ := quizSetup(t, func(context.Context, string) (rhinapiQuizQuestion, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		once.Do(func() { close(started) })
		<-release
		return rhinapiQuizQuestion{Type: "maths", Question: "?", Answers: []string{"2"}}, nil
	}, nil)
	done := make(chan error, 1)
	go func() {
		done <- quizCall(t, router, quizCC("c@g.us", "u@s.whatsapp.net", "kuis", "maths", []string{"maths"}, &quizFakeReply{}))
	}()
	// Wait until the first start holds its pending slot inside the fetch.
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first start never reached fetch")
	}
	err := quizCall(t, router, quizCC("c@g.us", "u@s.whatsapp.net", "kuis", "maths", []string{"maths"}, &quizFakeReply{}))
	quizRequireUsage(t, err, "concurrent second start")
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("first start: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("calls=%d want 1", calls)
	}
}

// TestRhinAPIQuizListViaPickerNoFetch: .kuis (and list/menu aliases) render all
// 29 types in one full picker list, with zero provider calls and no nav rows.
func TestRhinAPIQuizListViaPickerNoFetch(t *testing.T) {
	calls := 0
	picker := NewRhinAPIPicker(&Deps{})
	deps := &Deps{RhinAPIPicker: picker}
	q := newRhinAPIQuiz(deps)
	q.fetchQuiz = func(context.Context, string) (rhinapiQuizQuestion, error) {
		calls++
		return rhinapiQuizQuestion{}, nil
	}
	reg := dispatch.NewRegistry()
	if err := q.register(reg); err != nil {
		t.Fatal(err)
	}
	router := reg.Freeze()
	for _, raw := range []string{"", "list", "menu"} {
		reply := &quizFakeReply{}
		var args []string
		if raw != "" {
			args = []string{raw}
		}
		err := quizCall(t, router, quizCC("c@g.us", "u@s.whatsapp.net", "kuis", raw, args, reply))
		// The menu is complete after Show; an empty UsageError refunds the
		// paid .kuis frame (dispatcher sends no extra line for an empty hint).
		quizRequireUsage(t, err, "list "+raw)
		var usage *dispatch.UsageError
		if errors.As(err, &usage) && usage.Message != "" {
			t.Fatalf("list %q usage message=%q want empty", raw, usage.Message)
		}
		if len(reply.texts) != 1 {
			t.Fatalf("list %q replies=%d", raw, len(reply.texts))
		}
		// Full fallback mirror: first and last types present in one complete list.
		if !strings.Contains(reply.texts[0], "Family 100") || !strings.Contains(reply.texts[0], "Tebak Emoji") {
			t.Fatalf("list %q incomplete = %q", raw, reply.texts[0])
		}
		if strings.Contains(reply.texts[0], "Berikutnya") || strings.Contains(reply.texts[0], "Sebelumnya") {
			t.Fatalf("list %q still carries navigation: %q", raw, reply.texts[0])
		}
	}
	if calls != 0 {
		t.Fatalf("list fetched calls=%d want 0", calls)
	}
}

// TestRhinAPIQuizImageAndAudioPrompts: image questions ride one image with the
// question caption; audio questions carry an honest playable link; neither
// announces the answers.
type quizFakeMedia struct {
	images []string // captions
	err    error
}

func (m *quizFakeMedia) SendImage(_ context.Context, _, _, caption string, _ []byte) error {
	if m.err != nil {
		return m.err
	}
	m.images = append(m.images, caption)
	return nil
}
func (m *quizFakeMedia) SendSticker(context.Context, string, string, []byte) error { return nil }
func (m *quizFakeMedia) SendVideo(context.Context, string, string, string, []byte) error {
	return nil
}
func (m *quizFakeMedia) SendAudio(context.Context, string, string, []byte, bool) error {
	return nil
}

func TestRhinAPIQuizImageAndAudioPrompts(t *testing.T) {
	media := &quizFakeMedia{}
	q, router, reply, _ := quizSetup(t, func(_ context.Context, typ string) (rhinapiQuizQuestion, error) {
		if typ == "tebakgambar" {
			return rhinapiQuizQuestion{
				Type: "tebakgambar", Question: "Hewan apa ini?",
				ImageURL: "https://example.invalid/a.png",
				Answers:  []string{"kunci-rahasia-sintetis"},
			}, nil
		}
		return rhinapiQuizQuestion{
			Type: "tebaklagu", Question: "Tebak judul lagu ini",
			AudioURL: "https://example.invalid/song.mp3",
			Answers:  []string{"kunci-rahasia-sintetis"},
		}, nil
	}, media)
	q.fetchImage = func(context.Context, string) ([]byte, error) {
		return []byte{0x89, 'P', 'N', 'G'}, nil
	}
	if err := quizCall(t, router, quizCC("c@g.us", "u@s.whatsapp.net", "kuis", "tebakgambar", []string{"tebakgambar"}, reply)); err != nil {
		t.Fatal(err)
	}
	if len(media.images) != 1 || !strings.Contains(media.images[0], "Hewan apa ini?") {
		t.Fatalf("image captions=%q", media.images)
	}
	quizRequireLeakFree(t, nil, media.images, "image prompt")
	// Cancel, then audio round: one prompt with a validated audio button.
	if err := quizCall(t, router, quizCC("c@g.us", "u@s.whatsapp.net", "batalkuis", "", nil, reply)); err != nil {
		t.Fatal(err)
	}
	reply.texts = nil
	if err := quizCall(t, router, quizCC("c@g.us", "u@s.whatsapp.net", "kuis", "tebaklagu", []string{"tebaklagu"}, reply)); err != nil {
		t.Fatal(err)
	}
	if len(reply.texts) != 0 || len(reply.native) != 1 || len(media.images) != 1 {
		t.Fatalf("audio prompt=%q", reply.texts)
	}
	assertResultCTA(t, reply.native[0], "Dengarkan Audio", "https://example.invalid/song.mp3")
	quizRequireLeakFree(t, nil, []string{nativeBody(t, reply.native[0])}, "audio prompt")
}

// TestRhinAPIQuizTypesCanonical guards the canonical type list. Tariff
// contract for the parent map (blocked proof until wired in credits):
// kuis=1, jawab=0, batalkuis=0 — asserted against the LIVE map only after
// the parent lands it; here only the route/type invariants are pinned.
func TestRhinAPIQuizTypesCanonical(t *testing.T) {
	if len(rhinapiQuizTypes) != 29 {
		t.Fatalf("quiz types=%d want 29", len(rhinapiQuizTypes))
	}
	for _, typ := range rhinapiQuizTypes {
		if _, ok := rhinapiQuizTypeSet[typ]; !ok {
			t.Fatalf("type %q missing from set", typ)
		}
		if len(typ) > 32 {
			t.Fatalf("type %q exceeds service MaxLen 32", typ)
		}
	}
	// Parent tariffs are now wired (credits/costs.go: kuis=1,
	// jawab/batalkuis zero-cost); real dispatch costs are proven below.
	for _, name := range []string{"kuis", "jawab", "batalkuis"} {
		if _, ok := rhinapiQuizTypeSet[name]; ok {
			t.Fatalf("command %q collides with a quiz type", name)
		}
	}
}

// ── real-dispatcher cost proof (parent wiring: kuis=1, jawab/batal=0) ─────────

// quizCostHarness builds the real RegisterAll dispatcher with a synthetic
// RhinAPI transport: no network, no env, no credentials. The fake returns one
// canned question per start; calls are counted.
func quizCostHarness(t *testing.T) (*usageHarness, *atomic.Int64) {
	t.Helper()
	h := newUsageHarness(t)
	h.fund(t, 100)
	calls := &atomic.Int64{}
	h.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return rhinAPIJSONResponse(r, 200,
			`{"data":{"type":"asahotak","question":"2+2?","answers":["empat"]}}`), nil
	}))
	return h, calls
}

// TestRhinAPIQuizDispatchCosts pins the four real outcomes through the
// dispatcher: paid new round (1, one fetch), free menu/nav/refused/answer/
// cancel, and redelivery of the same message producing no extra call or cost.
func TestRhinAPIQuizDispatchCosts(t *testing.T) {
	h, calls := quizCostHarness(t)
	// With no credits, exact static menu args are admitted free, while a real
	// type (which would fetch) is denied before the handler/provider runs.
	if err := h.db.AddCredits(context.Background(), userJID, -100); err != nil {
		t.Fatal(err)
	}
	if err := h.db.SetDailyCredits(context.Background(), userJID, 0, credits.WIBWindow(time.Now()).Key); err != nil {
		t.Fatal(err)
	}
	for i, args := range []string{"", "list", "menu"} {
		if got := h.dispatch(t, fmt.Sprintf("quiz-zero-menu-%d", i), "kuis", ingest.MediaNone, args); got != dispatch.ResultOK {
			t.Fatalf("zero-balance menu %q result=%v want OK", args, got)
		}
	}
	if calls.Load() != 0 || h.balance(t) != 0 || h.ledgerRows(t) != 0 {
		t.Fatalf("zero-balance menu calls=%d balance=%d ledger=%d want 0/0/0", calls.Load(), h.balance(t), h.ledgerRows(t))
	}
	if got := h.dispatch(t, "quiz-zero-type", "kuis", ingest.MediaNone, "asahotak"); got == dispatch.ResultOK {
		t.Fatal("zero-balance quiz type unexpectedly admitted")
	}
	if calls.Load() != 0 || h.balance(t) != 0 {
		t.Fatalf("zero-balance type calls=%d balance=%d want 0/0", calls.Load(), h.balance(t))
	}
	h.fund(t, 100)
	msg := 0
	nextID := func() string {
		msg++
		return "quiz-cost-" + string(rune('a'+msg))
	}

	// .kuis (no args) = menu, must refund to 0 even though the route costs 1.
	balance := h.balance(t)
	if got := h.dispatch(t, nextID(), "kuis", ingest.MediaNone, ""); got != dispatch.ResultOK {
		t.Fatalf("menu result=%v want OK", got)
	}
	if after := h.balance(t); after != balance {
		t.Fatalf("menu charge=%d want 0", balance-after)
	}
	if calls.Load() != 0 {
		t.Fatalf("menu fetched calls=%d want 0", calls.Load())
	}

	// .kuis list and a nav tap are menus too (via the picker, free).
	for _, args := range []string{"list", "menu"} {
		before := h.balance(t)
		if got := h.dispatch(t, nextID(), "kuis", ingest.MediaNone, args); got != dispatch.ResultOK {
			t.Fatalf("list %q result=%v want OK", args, got)
		}
		if after := h.balance(t); after != before {
			t.Fatalf("list %q charged %d want 0", args, before-after)
		}
	}

	// Genuine new round: exactly 1 credit and exactly one provider call.
	before := h.balance(t)
	startID := nextID()
	if got := h.dispatch(t, startID, "kuis", ingest.MediaNone, "asahotak"); got != dispatch.ResultOK {
		t.Fatalf("start result=%v want OK", got)
	}
	if after := h.balance(t); after != before-1 {
		t.Fatalf("start charge=%d want 1", before-after)
	}
	if calls.Load() != 1 {
		t.Fatalf("start calls=%d want 1", calls.Load())
	}

	// Already-active round: no overwrite, no second fetch, no second charge.
	before = h.balance(t)
	if got := h.dispatch(t, nextID(), "kuis", ingest.MediaNone, "asahotak"); got != dispatch.ResultOK {
		t.Fatalf("double start result=%v want OK", got)
	}
	if after := h.balance(t); after != before {
		t.Fatalf("double start charge=%d want 0", before-after)
	}
	if calls.Load() != 1 {
		t.Fatalf("double start calls=%d want 1", calls.Load())
	}

	// Wrong then correct answer and cancel are all free.
	for _, tc := range []struct {
		cmd, args string
	}{
		{"jawab", "salah"},
		{"jawab", "empat"},
		{"batalkuis", ""},
	} {
		before := h.balance(t)
		if got := h.dispatch(t, nextID(), tc.cmd, ingest.MediaNone, tc.args); got != dispatch.ResultOK {
			t.Fatalf("%s %q result=%v want OK", tc.cmd, tc.args, got)
		}
		if after := h.balance(t); after != before {
			t.Fatalf("%s %q charge=%d want 0", tc.cmd, tc.args, before-after)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("answer/cancel calls=%d want 1", calls.Load())
	}

	// Extra tokens are malformed syntax, not a type prefix or menu selection;
	// neither extra args nor an unbounded exact command phrase can fetch.
	for _, args := range []string{"menu extra", "asahotak extra"} {
		before := h.balance(t)
		if got := h.dispatch(t, nextID(), "kuis", ingest.MediaNone, args); got != dispatch.ResultOK {
			t.Fatalf("extra args %q result=%v want OK usage/refund", args, got)
		}
		if after := h.balance(t); after != before {
			t.Fatalf("extra args %q charge=%d want 0", args, before-after)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("extra args calls=%d want 1", calls.Load())
	}

	// A no-round / invalid-input turn is free and never fetches.
	for _, tc := range []struct {
		cmd, args string
	}{
		{"jawab", "empat"},       // round already closed
		{"batalkuis", ""},        // nothing active
		{"kuis", "tidak-adanya"}, // unknown type
	} {
		before := h.balance(t)
		if got := h.dispatch(t, nextID(), tc.cmd, ingest.MediaNone, tc.args); got != dispatch.ResultOK {
			t.Fatalf("%s %q result=%v want OK", tc.cmd, tc.args, got)
		}
		if after := h.balance(t); after != before {
			t.Fatalf("%s %q charge=%d want 0", tc.cmd, tc.args, before-after)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("no-work calls=%d want 1", calls.Load())
	}

	// Redelivery of the exact message that started a round: dedupe journal must
	// refuse it with zero additional charge and zero additional provider call.
	before = h.balance(t)
	if got := h.dispatch(t, startID, "kuis", ingest.MediaNone, "asahotak"); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery result=%v want Duplicate", got)
	}
	if after := h.balance(t); after != before {
		t.Fatalf("redelivery charge=%d want 0", before-after)
	}
	if calls.Load() != 1 {
		t.Fatalf("redelivery calls=%d want 1", calls.Load())
	}
}

// TestRhinAPIQuizNormalizeAnswer pins the minimal stable normalization.
func TestRhinAPIQuizNormalizeAnswer(t *testing.T) {
	cases := map[string]string{
		"Jakarta":       "jakarta",
		"  JAKARTA!! ":  "jakarta",
		"Kopi   Susu":   "kopi susu",
		"éclair":       "éclair", // decomposed e + combining acute -> NFC
		"...":           "",
		`"kata" 'baru'`: "kata baru",
	}
	for in, want := range cases {
		if got := quizNormalizeAnswer(in); got != want {
			t.Fatalf("normalize(%q)=%q want %q", in, got, want)
		}
	}
}
