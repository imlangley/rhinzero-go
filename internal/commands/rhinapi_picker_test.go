package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

type pickerTestSend struct {
	chat string
	msg  *waE2E.Message
}

type pickerTestSender struct {
	sent []pickerTestSend
	err  error
}

func (s *pickerTestSender) SendInteractive(ctx context.Context, chat string, msg *waE2E.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.sent = append(s.sent, pickerTestSend{chat: chat, msg: msg})
	return s.err
}

type pickerTestMessenger struct {
	replies []string
	native  []*waE2E.Message
}

func (m *pickerTestMessenger) ReplyText(ctx context.Context, _, _, _, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.replies = append(m.replies, text)
	return nil
}

func (m *pickerTestMessenger) React(context.Context, string, string, string) error { return nil }

func (m *pickerTestMessenger) RevokeMessage(context.Context, string, string, string) error {
	return nil
}

func (m *pickerTestMessenger) Send(ctx context.Context, _ string, msg *waE2E.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.native = append(m.native, msg)
	return nil
}

// Test destinations on the actual wire separately from the visible copy.
func (m *pickerTestMessenger) result(t *testing.T, wants []string) string {
	t.Helper()
	text := strings.Join(m.replies, "\n")
	var links []string
	for _, msg := range m.native {
		text += nativeBody(t, msg)
		for _, raw := range catalogCTALinks(msg) {
			var c struct {
				URL   string `json:"url"`
				Label string `json:"display_text"`
			}
			if err := json.Unmarshal([]byte(raw), &c); err != nil || c.Label == "" || c.URL == "" {
				t.Fatalf("invalid CTA: %s", raw)
			}
			links = append(links, c.URL)
		}
	}
	if strings.Contains(text, "://") {
		t.Fatalf("raw link leaked in body: %s", text)
	}
	for _, want := range wants {
		if strings.HasPrefix(want, "https://") {
			if !slices.Contains(links, want) {
				t.Errorf("missing destination %q in %v", want, links)
			}
		} else if !strings.Contains(text, want) {
			t.Errorf("missing %q in %s", want, text)
		}
	}
	return text
}

var (
	errPickerSendDown = errors.New("picker send ambiguous")
	errPickerExecBoom = errors.New("picker executor outcome unknown")
)

func pickerEnvelope(chat, sender string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: "rhinapi-msg", ChatJID: chat, SenderJID: sender,
		Prefix: ".", Kind: ingest.KindMessage,
	}
}

func pickerCC(chat, sender string, reply dispatch.ReplyMessenger) *dispatch.CommandContext {
	return &dispatch.CommandContext{Envelope: pickerEnvelope(chat, sender), Reply: reply}
}

func pickerRouter(t *testing.T, p *RhinAPIPicker) *dispatch.Router {
	t.Helper()
	reg := dispatch.NewRegistry()
	if err := p.Register(reg); err != nil {
		t.Fatalf("register picker: %v", err)
	}
	return reg.Freeze()
}

func pickerQuickIDs(t *testing.T, msg *waE2E.Message) []string {
	t.Helper()
	var ids []string
	for _, b := range nativeButtons(t, msg) {
		if b.GetName() != "quick_reply" {
			continue
		}
		var params struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &params); err != nil {
			t.Fatalf("button params: %v", err)
		}
		ids = append(ids, params.ID)
	}
	return ids
}

func pickerTap(t *testing.T, router *dispatch.Router, reply dispatch.ReplyMessenger, env ingest.Envelope, id string) (*dispatch.CommandContext, error) {
	t.Helper()
	fields := strings.Fields(id)
	if len(fields) != 2 || fields[0] != ".rhinapi_pick" {
		t.Fatalf("tap id = %q, want .rhinapi_pick <token>", id)
	}
	route, ok := router.Lookup("rhinapi_pick")
	if !ok {
		t.Fatal("rhinapi_pick route not registered")
	}
	env.MessageID = "tap-" + fields[1]
	env.Command = "rhinapi_pick"
	env.RawArgs = fields[1]
	env.Args = []string{fields[1]}
	cc := &dispatch.CommandContext{Envelope: env, Reply: reply}
	return cc, route.Spec.Handler(context.Background(), cc)
}

func pickerRequireUsage(t *testing.T, err error, what string) {
	t.Helper()
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("%s: err=%v, want UsageError", what, err)
	}
}

func pickerCounts(p *RhinAPIPicker) (sessions, tokens, bytes int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.sessions), len(p.tokens), p.bytes
}

func pickerExpireAll(p *RhinAPIPicker) {
	p.mu.Lock()
	defer p.mu.Unlock()
	past := time.Now().Add(-time.Minute)
	for _, session := range p.sessions {
		session.exp = past
	}
}

type pickerListRow struct {
	SecTitle    string
	Badge       string
	Title       string
	Description string
	ID          string
}

func pickerListRows(t *testing.T, msg *waE2E.Message) []pickerListRow {
	t.Helper()
	var out []pickerListRow
	for _, b := range nativeButtons(t, msg) {
		if b.GetName() != "single_select" {
			continue
		}
		var params struct {
			Sections []struct {
				Title          string `json:"title"`
				HighlightLabel string `json:"highlight_label"`
				Rows           []struct {
					Title       string `json:"title"`
					Description string `json:"description"`
					ID          string `json:"id"`
				} `json:"rows"`
			} `json:"sections"`
		}
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &params); err != nil {
			t.Fatalf("list params: %v", err)
		}
		for _, sec := range params.Sections {
			if len(sec.Rows) != 1 {
				t.Fatalf("section %q contains %d rows; expected row-owned section", sec.Title, len(sec.Rows))
			}
			row := sec.Rows[0]
			out = append(out, pickerListRow{SecTitle: sec.Title, Badge: sec.HighlightLabel, Title: row.Title, Description: row.Description, ID: row.ID})
		}
	}
	return out
}

// TestRhinAPIPickerFullListNoNavigation covers the complete scrollable list:
// >20 choices from folded pages arrive as ONE message, the complete body is
// kept without a repeated-choice legend; row labels stay disambiguated.
func TestRhinAPIPickerFullListNoNavigation(t *testing.T) {
	sender := &pickerTestSender{}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	router := pickerRouter(t, p)
	execCalls := 0
	p.SetExecutor(func(context.Context, dispatch.NestedInvocation) error {
		execCalls++
		return nil
	})

	makeChoices := func(prefix string, n int) []RhinAPIChoice {
		out := make([]RhinAPIChoice, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, RhinAPIChoice{Title: fmt.Sprintf("%s %02d", prefix, i+1), Command: "testop", RawArgs: fmt.Sprintf("arg-%s-%d", prefix, i+1)})
		}
		return out
	}
	first := makeChoices("Opsi", 13)
	first = append(first, RhinAPIChoice{Title: "Opsi 01", Command: "testop", RawArgs: "dup"})
	body1 := "ISI PERTAMA LENGKAP: " + strings.Repeat("isi ", 10) + "isi"
	title := strings.Repeat("JUDUL PANJANG ", 10)
	pages := []RhinAPIPage{
		{Body: body1, Choices: first},
		{Body: "ISI KEDUA LENGKAP", Choices: makeChoices("Lain", 12)},
	}
	ctx := context.Background()
	if err := p.Show(ctx, pickerCC(userJID, userJID, msgr), title, pages); err != nil {
		t.Fatalf("Show: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("full list sends = %d, want 1", len(sender.sent))
	}
	msg := sender.sent[0].msg
	if got := nativeBody(t, msg); !strings.HasPrefix(got, body1+"\n\nISI KEDUA LENGKAP") || strings.Contains(got, "Pilihan Lengkap") {
		t.Fatalf("body mismatch/duplicate legend: %q", got)
	}
	rows := pickerListRows(t, msg)
	if len(rows) != 26 {
		t.Fatalf("rows = %d, want 26", len(rows))
	}
	seen := map[string]bool{}
	for _, row := range rows {
		if row.Badge != "" {
			t.Fatalf("generic row %q carries badge %q", row.Title, row.Badge)
		}
		if row.SecTitle == "" || strings.Contains(row.SecTitle, row.Title) || strings.Contains(row.Description, row.SecTitle) {
			t.Fatalf("row %q has no descriptive section title", row.Title)
		}
		if strings.Contains(row.Title, "Berikutnya") || strings.Contains(row.Title, "Sebelumnya") || row.Title == "Halaman" {
			t.Fatalf("navigation row leaked: %q", row.Title)
		}
		if seen[row.Title] {
			t.Fatalf("duplicate visible row title: %q", row.Title)
		}
		seen[row.Title] = true
	}
	if quick := pickerQuickIDs(t, msg); len(quick) != 0 {
		t.Fatalf("full list quick replies = %v, want none", quick)
	}
	sessions, tokens, _ := pickerCounts(p)
	if sessions != 1 || tokens != len(rows) {
		t.Fatalf("store sessions=%d tokens=%d, want 1/%d", sessions, tokens, len(rows))
	}
	if _, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), rows[len(rows)-1].ID); err != nil {
		t.Fatalf("last row tap: %v", err)
	}
	if execCalls != 1 {
		t.Fatalf("last row tap invoked executor %d times, want 1", execCalls)
	}
}

// TestRhinAPIPickerActionOnceAndScoped proves a row tap runs the trusted stored
// invocation exactly once, consumes that action token before the nested call,
// and rejects another chat or sender without consuming the real owner's menu.
func TestRhinAPIPickerActionOnceAndScoped(t *testing.T) {
	sender := &pickerTestSender{}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	router := pickerRouter(t, p)
	calls := 0
	var gotInv dispatch.NestedInvocation
	p.SetExecutor(func(_ context.Context, inv dispatch.NestedInvocation) error {
		calls++
		gotInv = inv
		return nil
	})

	cc := pickerCC(userJID, userJID, msgr)
	if err := p.Offer(context.Background(), cc, "JUDUL", "BODY LENGKAP", []RhinAPIChoice{
		{Title: "Satu", Command: "testop", RawArgs: "satu arg"},
		{Title: "Dua", Command: "testop", RawArgs: "dua arg"},
	}); err != nil {
		t.Fatalf("Offer: %v", err)
	}
	rows := nativeListRowIDs(t, sender.sent[0].msg)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}

	// A foreign sender or foreign chat sees the same stale answer and does not
	// consume the real row token.
	_, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, "628222222222@s.whatsapp.net"), rows[0])
	pickerRequireUsage(t, err, "foreign sender")
	_, err = pickerTap(t, router, msgr, pickerEnvelope("120363000000000001@g.us", userJID), rows[0])
	pickerRequireUsage(t, err, "foreign chat")
	if calls != 0 {
		t.Fatalf("foreign taps invoked executor %d times, want 0", calls)
	}

	gotCC, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), rows[0])
	if err != nil {
		t.Fatalf("valid row tap: %v", err)
	}
	if calls != 1 || gotInv.Command != "testop" || gotInv.RawArgs != "satu arg" {
		t.Fatalf("executor calls=%d inv=%+v, want 1 testop/satu arg", calls, gotInv)
	}
	if !gotCC.NoRetry() {
		t.Fatal("action tap did not mark no-retry before nested execution")
	}

	// The same row token is one-shot.
	_, err = pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), rows[0])
	pickerRequireUsage(t, err, "replay row token")
	if calls != 1 {
		t.Fatalf("replay invoked executor again: calls=%d", calls)
	}
}

// TestRhinAPIPickerAwaitingExecutorKeepsMenu proves an unwired executor is a
// usage outcome with no consumed state; once wired, the same row still runs.
func TestRhinAPIPickerAwaitingExecutorKeepsMenu(t *testing.T) {
	sender := &pickerTestSender{}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	router := pickerRouter(t, p)
	cc := pickerCC(userJID, userJID, msgr)
	if err := p.Offer(context.Background(), cc, "JUDUL", "BODY", []RhinAPIChoice{
		{Title: "Satu", Command: "testop", RawArgs: "x"},
	}); err != nil {
		t.Fatalf("Offer: %v", err)
	}
	rows := nativeListRowIDs(t, sender.sent[0].msg)
	_, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), rows[0])
	pickerRequireUsage(t, err, "unwired executor")

	calls := 0
	p.SetExecutor(func(context.Context, dispatch.NestedInvocation) error {
		calls++
		return nil
	})
	if _, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), rows[0]); err != nil {
		t.Fatalf("tap after wiring executor: %v", err)
	}
	if calls != 1 {
		t.Fatalf("executor calls = %d, want 1", calls)
	}
}

// TestRhinAPIPickerExecutorFailureNeverReplays proves a token is consumed
// before the nested attempt: an ambiguous/unknown executor failure never lets
// the same tap run again or trigger a text fallback.
func TestRhinAPIPickerExecutorFailureNeverReplays(t *testing.T) {
	sender := &pickerTestSender{}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	router := pickerRouter(t, p)
	calls := 0
	p.SetExecutor(func(context.Context, dispatch.NestedInvocation) error {
		calls++
		return errPickerExecBoom
	})
	cc := pickerCC(userJID, userJID, msgr)
	if err := p.Offer(context.Background(), cc, "JUDUL", "BODY", []RhinAPIChoice{
		{Title: "Satu", Command: "testop", RawArgs: "x"},
	}); err != nil {
		t.Fatalf("Offer: %v", err)
	}
	rows := nativeListRowIDs(t, sender.sent[0].msg)
	gotCC, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), rows[0])
	if !errors.Is(err, errPickerExecBoom) {
		t.Fatalf("executor failure = %v, want %v", err, errPickerExecBoom)
	}
	if !gotCC.NoRetry() {
		t.Fatal("failed action tap did not mark no-retry")
	}
	_, err = pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), rows[0])
	pickerRequireUsage(t, err, "replay after executor failure")
	if calls != 1 {
		t.Fatalf("executor calls = %d, want 1", calls)
	}
	if len(msgr.replies) != 0 {
		t.Fatalf("executor failure emitted text fallback: %v", msgr.replies)
	}
}

// TestRhinAPIPickerExpiredAndCancel proves expired sessions and canceled
// contexts reject before any send/execution; cancellation does not consume a
// still-live menu.
func TestRhinAPIPickerExpiredAndCancel(t *testing.T) {
	sender := &pickerTestSender{}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	router := pickerRouter(t, p)
	calls := 0
	p.SetExecutor(func(context.Context, dispatch.NestedInvocation) error {
		calls++
		return nil
	})

	// Canceled offer: no send and no state.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	err := p.Offer(canceled, pickerCC(userJID, userJID, msgr), "JUDUL", "BODY", []RhinAPIChoice{
		{Title: "Satu", Command: "testop", RawArgs: "x"},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Offer = %v, want context.Canceled", err)
	}
	if len(sender.sent) != 0 || len(msgr.replies) != 0 {
		t.Fatalf("canceled Offer sent something: interactive=%d text=%d", len(sender.sent), len(msgr.replies))
	}
	if s, tok, b := pickerCounts(p); s != 0 || tok != 0 || b != 0 {
		t.Fatalf("canceled Offer left state: sessions=%d tokens=%d bytes=%d", s, tok, b)
	}

	// Live offer, then a canceled tap must not execute or consume.
	cc := pickerCC(userJID, userJID, msgr)
	if err := p.Offer(context.Background(), cc, "JUDUL", "BODY", []RhinAPIChoice{
		{Title: "Satu", Command: "testop", RawArgs: "x"},
	}); err != nil {
		t.Fatalf("Offer: %v", err)
	}
	rows := nativeListRowIDs(t, sender.sent[0].msg)
	fields := strings.Fields(rows[0])
	if len(fields) != 2 {
		t.Fatalf("row id = %q", rows[0])
	}
	route, ok := router.Lookup("rhinapi_pick")
	if !ok {
		t.Fatal("rhinapi_pick route missing")
	}
	env := pickerEnvelope(userJID, userJID)
	env.Command = "rhinapi_pick"
	env.RawArgs = fields[1]
	env.Args = []string{fields[1]}
	canceledTap, cancelTap := context.WithCancel(context.Background())
	cancelTap()
	tapCC := &dispatch.CommandContext{Envelope: env, Reply: msgr}
	if err := route.Spec.Handler(canceledTap, tapCC); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled tap = %v, want context.Canceled", err)
	}
	if calls != 0 {
		t.Fatalf("canceled tap executed %d times", calls)
	}
	// The canceled tap did not consume the row.
	if _, err := pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), rows[0]); err != nil {
		t.Fatalf("tap after canceled attempt: %v", err)
	}
	if calls != 1 {
		t.Fatalf("executor calls after live tap = %d, want 1", calls)
	}

	// A second session expires lazily on lookup: stale answer, no execution,
	// and the bytes are reclaimed.
	if err := p.Offer(context.Background(), pickerCC(userJID, userJID, msgr), "JUDUL2", "BODY2", []RhinAPIChoice{
		{Title: "Satu", Command: "testop", RawArgs: "y"},
	}); err != nil {
		t.Fatalf("Offer 2: %v", err)
	}
	rows2 := nativeListRowIDs(t, sender.sent[len(sender.sent)-1].msg)
	pickerExpireAll(p)
	_, err = pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), rows2[0])
	pickerRequireUsage(t, err, "expired row")
	if calls != 1 {
		t.Fatalf("expired row executed: calls=%d", calls)
	}
	if s, tok, b := pickerCounts(p); s != 0 || tok != 0 || b != 0 {
		t.Fatalf("expired state not reclaimed: sessions=%d tokens=%d bytes=%d", s, tok, b)
	}
}

// TestRhinAPIPickerAmbigSendNoFallbackDropsState proves an ambiguous native
// send has no text fallback, keeps the cause, marks no-retry and drops every
// token from the failed offer.
func TestRhinAPIPickerAmbigSendNoFallbackDropsState(t *testing.T) {
	sender := &pickerTestSender{err: errPickerSendDown}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	router := pickerRouter(t, p)
	calls := 0
	p.SetExecutor(func(context.Context, dispatch.NestedInvocation) error {
		calls++
		return nil
	})
	cc := pickerCC(userJID, userJID, msgr)
	err := p.Offer(context.Background(), cc, "JUDUL", "BODY LENGKAP", []RhinAPIChoice{
		{Title: "Satu", Command: "testop", RawArgs: "x"},
	})
	if !errors.Is(err, errPickerSendDown) {
		t.Fatalf("ambiguous Offer = %v, want cause %v", err, errPickerSendDown)
	}
	if !cc.NoRetry() {
		t.Fatal("ambiguous native send did not mark no-retry")
	}
	if len(msgr.replies) != 0 {
		t.Fatalf("ambiguous native send fell back to text: %v", msgr.replies)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("native send attempts = %d, want 1", len(sender.sent))
	}
	if s, tok, b := pickerCounts(p); s != 0 || tok != 0 || b != 0 {
		t.Fatalf("ambiguous send left state: sessions=%d tokens=%d bytes=%d", s, tok, b)
	}
	rows := nativeListRowIDs(t, sender.sent[0].msg)
	_, err = pickerTap(t, router, msgr, pickerEnvelope(userJID, userJID), rows[0])
	pickerRequireUsage(t, err, "row from ambiguous send")
	if calls != 0 {
		t.Fatalf("row from ambiguous send executed %d times", calls)
	}
}

// TestRhinAPIPickerMissingSenderFallbackComplete proves the pre-send fallback
// carries the whole folded body and every choice. Without buttons the command
// and link are the only way forward, so both are shown; picker tokens never are.
func TestRhinAPIPickerMissingSenderFallbackComplete(t *testing.T) {
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{})
	calls := 0
	p.SetExecutor(func(context.Context, dispatch.NestedInvocation) error {
		calls++
		return nil
	})
	cc := pickerCC(userJID, userJID, msgr)
	body1 := "BADAN PERTAMA LENGKAP " + strings.Repeat("z", 120)
	pages := []RhinAPIPage{
		{Body: body1, Choices: []RhinAPIChoice{{Title: "Aksi", Description: "Pilih aksi ini", Command: "testop", RawArgs: "x"}},
			CTAs: []interactive.CTA{{Text: "Buka sumber", URL: "https://example.invalid/source"}}},
		{Body: "BADAN KEDUA LENGKAP"},
	}
	if err := p.Show(context.Background(), cc, "JUDUL", pages); err != nil {
		t.Fatalf("Show fallback: %v", err)
	}
	if len(msgr.replies) != 1 {
		t.Fatalf("fallback replies = %d, want 1", len(msgr.replies))
	}
	text := msgr.replies[0]
	if !strings.Contains(text, body1) || !strings.Contains(text, "BADAN KEDUA LENGKAP") {
		t.Fatalf("fallback missing complete body: %q", text)
	}
	for _, want := range []string{"Aksi", "Pilih aksi ini", ".testop x", "Buka sumber", "https://example.invalid/source"} {
		if !strings.Contains(text, want) {
			t.Fatalf("fallback missing %q: %q", want, text)
		}
	}
	if strings.Contains(text, ".rhinapi_pick") {
		t.Fatalf("fallback exposed raw token: %q", text)
	}
	if calls != 0 {
		t.Fatalf("text fallback executed %d actions", calls)
	}
}

// TestRhinAPIPickerNoChoicesSinglePageText proves a body-only single page is
// one plain complete reply (no session, no native payload); oversized input and
// bad commands are rejected before any state or send exists.
func TestRhinAPIPickerNoChoicesSinglePageText(t *testing.T) {
	sender := &pickerTestSender{}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	ctx := context.Background()
	cc := pickerCC(userJID, userJID, msgr)
	if err := p.Offer(ctx, cc, "JUDUL", "TEKS LENGKAP", nil); err != nil {
		t.Fatalf("Offer text-only: %v", err)
	}
	if len(sender.sent) != 0 {
		t.Fatalf("text-only page sent interactive: %d", len(sender.sent))
	}
	if len(msgr.replies) != 1 || msgr.replies[0] != "TEKS LENGKAP" {
		t.Fatalf("text-only replies = %v", msgr.replies)
	}
	if s, tok, b := pickerCounts(p); s != 0 || tok != 0 || b != 0 {
		t.Fatalf("text-only offer left state: sessions=%d tokens=%d bytes=%d", s, tok, b)
	}

	// Empty body and URL-shaped command are refused at the boundary.
	err := p.Offer(ctx, cc, "JUDUL", "   ", nil)
	pickerRequireUsage(t, err, "empty body")
	err = p.Offer(ctx, cc, "JUDUL", "BODY", []RhinAPIChoice{
		{Title: "URL", Command: "https://example.com/x", RawArgs: ""},
	})
	pickerRequireUsage(t, err, "url command")
	if len(sender.sent) != 0 || len(msgr.replies) != 1 {
		t.Fatalf("invalid offers sent something: interactive=%d text=%d", len(sender.sent), len(msgr.replies))
	}
	if s, tok, b := pickerCounts(p); s != 0 || tok != 0 || b != 0 {
		t.Fatalf("invalid offer left state: sessions=%d tokens=%d bytes=%d", s, tok, b)
	}
}

// TestRhinAPIPickerRejectsOversizePayload proves no silent truncation: ordinary
// full-list choices (25) are accepted, while an oversized single body, too many
// choices, mixed Jump/action kinds and an excess input chunk slice are refused
// before state/send.
func TestRhinAPIPickerRejectsOversizePayload(t *testing.T) {
	sender := &pickerTestSender{}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	ctx := context.Background()
	cc := pickerCC(userJID, userJID, msgr)

	choicesFull := make([]RhinAPIChoice, 25)
	for i := range choicesFull {
		choicesFull[i] = RhinAPIChoice{Title: fmt.Sprintf("C%d", i+1), Command: "testop"}
	}
	if err := p.Offer(ctx, cc, "J", "BODY", choicesFull); err != nil {
		t.Fatalf("full choices: %v", err)
	}
	if len(sender.sent) != 1 || len(pickerListRows(t, sender.sent[0].msg)) != len(choicesFull) {
		t.Fatalf("full-choice offer was not one full list")
	}
	sender.sent = nil
	msgr.replies = nil
	p2 := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	cc2 := pickerCC(userJID, userJID, msgr)

	oversizeBody := strings.Repeat("a", rhinapiPickMaxBody+1)
	pickerRequireUsage(t, p2.Offer(ctx, cc2, "J", oversizeBody, nil), "oversize body")

	tooManyChoices := make([]RhinAPIChoice, rhinapiPickMaxChoices+1)
	for i := range tooManyChoices {
		tooManyChoices[i] = RhinAPIChoice{Title: fmt.Sprintf("C%d", i+1), Command: "testop"}
	}
	pickerRequireUsage(t, p2.Offer(ctx, cc2, "J", "BODY", tooManyChoices), "too many choices")

	mixedJump := []RhinAPIPage{
		{Body: "A", Choices: []RhinAPIChoice{{Title: "Lompat", Jump: 2, Command: "testop"}}},
		{Body: "B"},
	}
	pickerRequireUsage(t, p2.Show(ctx, cc2, "J", mixedJump), "mixed jump/action")

	tooManyPages := make([]RhinAPIPage, rhinapiPickMaxPages+1)
	for i := range tooManyPages {
		tooManyPages[i] = RhinAPIPage{Body: "x"}
	}
	pickerRequireUsage(t, p2.Show(ctx, cc2, "J", tooManyPages), "excess input chunks")

	if len(sender.sent) != 0 || len(msgr.replies) != 0 {
		t.Fatalf("rejected payload sent something: interactive=%d text=%d", len(sender.sent), len(msgr.replies))
	}
	if s, tok, b := pickerCounts(p2); s != 0 || tok != 0 || b != 0 {
		t.Fatalf("rejected payload left state: sessions=%d tokens=%d bytes=%d", s, tok, b)
	}
}

// TestRhinAPIPickerAggregateBudgetRejectedBeforeSend proves an oversized
// aggregate payload (tokens + stored text over the existing 2 MiB budget) is
// refused before any token mint or send, even when each page/row is otherwise
// within the native bounds.
func TestRhinAPIPickerAggregateBudgetRejectedBeforeSend(t *testing.T) {
	sender := &pickerTestSender{}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	cc := pickerCC(userJID, userJID, msgr)
	raw := strings.Repeat("r", rhinapiPickMaxRawArgs)
	pad := strings.Repeat("t", 120)
	choices := make([]RhinAPIChoice, rhinapiPickMaxChoices)
	for i := range choices {
		choices[i] = RhinAPIChoice{
			Title:   fmt.Sprintf("%s-%03d", pad, i),
			Command: "testop",
			RawArgs: raw,
		}
	}
	pickerRequireUsage(t, p.Offer(context.Background(), cc, "J", "BODY", choices), "aggregate budget")
	if len(sender.sent) != 0 || len(msgr.replies) != 0 {
		t.Fatalf("aggregate oversize sent something: interactive=%d text=%d", len(sender.sent), len(msgr.replies))
	}
	if s, tok, b := pickerCounts(p); s != 0 || tok != 0 || b != 0 {
		t.Fatalf("aggregate oversize left state: sessions=%d tokens=%d bytes=%d", s, tok, b)
	}
}

// TestRhinAPIPickerDetailBudgetRejectedBeforeSend proves nested cached-detail
// actions cannot explode allocation/token minting past the same 2 MiB budget.
func TestRhinAPIPickerDetailBudgetRejectedBeforeSend(t *testing.T) {
	sender := &pickerTestSender{}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	cc := pickerCC(userJID, userJID, msgr)
	raw := strings.Repeat("r", rhinapiPickMaxRawArgs)
	actions := make([]RhinAPIChoice, 50)
	for i := range actions {
		actions[i] = RhinAPIChoice{Title: "A", Command: "testop", RawArgs: raw}
	}
	detail := &RhinAPIDetail{Body: "DETAIL", Choices: actions}
	choices := make([]RhinAPIChoice, 20)
	for i := range choices {
		choices[i] = RhinAPIChoice{Title: fmt.Sprintf("D%02d", i), Detail: detail}
	}
	pickerRequireUsage(t, p.Offer(context.Background(), cc, "J", "BODY", choices), "detail budget")
	if len(sender.sent) != 0 || len(msgr.replies) != 0 {
		t.Fatalf("detail oversize sent something: interactive=%d text=%d", len(sender.sent), len(msgr.replies))
	}
	if s, tok, b := pickerCounts(p); s != 0 || tok != 0 || b != 0 {
		t.Fatalf("detail oversize left state: sessions=%d tokens=%d bytes=%d", s, tok, b)
	}
}

// TestRhinAPIPickerFullListBoundaryAccepted keeps the exact 500-row native
// payload bound usable as one full scrollable list.
func TestRhinAPIPickerFullListBoundaryAccepted(t *testing.T) {
	sender := &pickerTestSender{}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	choices := make([]RhinAPIChoice, rhinapiPickMaxChoices)
	for i := range choices {
		choices[i] = RhinAPIChoice{Title: fmt.Sprintf("C%d", i+1), Command: "testop"}
	}
	if err := p.Offer(context.Background(), pickerCC(userJID, userJID, msgr), "J", "BODY", choices); err != nil {
		t.Fatalf("boundary full list: %v", err)
	}
	if len(sender.sent) != 1 || len(pickerListRows(t, sender.sent[0].msg)) != rhinapiPickMaxChoices {
		t.Fatalf("boundary list was not one %d-row native list", rhinapiPickMaxChoices)
	}
}

// TestRhinAPIPickerSessionAndByteCapsReclaim proves both admission caps are
// enforced under the lock and that lazy expiry genuinely frees the budget.
func TestRhinAPIPickerSessionAndByteCapsReclaim(t *testing.T) {
	ctx := context.Background()

	// Session cap: 128 tiny folded menus fit; #129 is refused until expiry
	// reclaims the store.
	sender := &pickerTestSender{}
	msgr := &pickerTestMessenger{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	cc := pickerCC(userJID, userJID, msgr)
	tinyPages := []RhinAPIPage{{Body: "A", Choices: []RhinAPIChoice{{Title: "Satu", Command: "testop"}}}, {Body: "B"}}
	for i := 0; i < rhinapiPickMaxSessions; i++ {
		if err := p.Show(ctx, cc, "CAP", tinyPages); err != nil {
			t.Fatalf("session %d: %v", i+1, err)
		}
	}
	pickerRequireUsage(t, p.Show(ctx, cc, "CAP", tinyPages), "129th session")
	if got := len(sender.sent); got != rhinapiPickMaxSessions {
		t.Fatalf("sends after cap = %d, want %d", got, rhinapiPickMaxSessions)
	}
	if s, _, _ := pickerCounts(p); s != rhinapiPickMaxSessions {
		t.Fatalf("sessions after cap = %d, want %d", s, rhinapiPickMaxSessions)
	}
	pickerExpireAll(p)
	if err := p.Show(ctx, cc, "CAP", tinyPages); err != nil {
		t.Fatalf("offer after expiry reclaim: %v", err)
	}
	if s, _, _ := pickerCounts(p); s != 1 {
		t.Fatalf("sessions after reclaim = %d, want 1", s)
	}

	// Byte cap: large choices make each folded session ~1 MiB, so the third
	// offer exceeds 2 MiB and is refused; expiry frees the byte counter.
	bigSender := &pickerTestSender{}
	bigMsgr := &pickerTestMessenger{}
	bp := NewRhinAPIPicker(&Deps{InteractiveSender: bigSender})
	bcc := pickerCC(userJID, userJID, bigMsgr)
	bigChoices := make([]RhinAPIChoice, 240)
	bigRaw := strings.Repeat("r", rhinapiPickMaxRawArgs-96)
	for i := range bigChoices {
		bigChoices[i] = RhinAPIChoice{Title: fmt.Sprintf("C%d", i+1), Command: "testop", RawArgs: bigRaw}
	}
	bigBody := strings.Repeat("b", rhinapiPickMaxBody)
	bigPages := []RhinAPIPage{{Body: bigBody, Choices: bigChoices}}
	for i := 0; i < 2; i++ {
		if err := bp.Show(ctx, bcc, "CAP", bigPages); err != nil {
			t.Fatalf("big session %d: %v", i+1, err)
		}
	}
	if _, _, b := pickerCounts(bp); b <= 0 || b > rhinapiPickMaxBytes {
		t.Fatalf("byte counter = %d, want within (0,%d]", b, rhinapiPickMaxBytes)
	}
	pickerRequireUsage(t, bp.Show(ctx, bcc, "CAP", bigPages), "byte cap")
	if got := len(bigSender.sent); got != 2 {
		t.Fatalf("sends after byte cap = %d, want 2", got)
	}
	pickerExpireAll(bp)
	smallPages := []RhinAPIPage{{Body: "kecil", Choices: []RhinAPIChoice{{Title: "Satu", Command: "testop"}}}}
	if err := bp.Show(ctx, bcc, "CAP", smallPages); err != nil {
		t.Fatalf("small offer after byte expiry: %v", err)
	}
	s, tok, b := pickerCounts(bp)
	if s != 1 || tok != 1 {
		t.Fatalf("after byte reclaim sessions=%d tokens=%d, want 1/1", s, tok)
	}
	if b >= len(bigBody) {
		t.Fatalf("byte counter not reclaimed: %d, want well below %d", b, len(bigBody))
	}
}
