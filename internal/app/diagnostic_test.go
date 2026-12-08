package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/diagnostics"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// diagApp boots a headless App with the private recorder enabled and a seeded
// public config, so HandleInboundMessage runs the real pipeline. No WhatsApp
// socket is opened and no network work is performed.
func diagApp(t *testing.T) *App {
	t.Helper()
	env := testEnv(t)
	env.DiagnosticRecording = true
	cfgPath := filepath.Join(env.AuthDir, "config.json")
	fc := &config.FileConfig{BotName: "Diag Bot", Cfg: config.RuntimeCfg{Public: true}}
	if err := config.SaveFileAtomic(cfgPath, fc); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", ConfigPath: cfgPath, TempRoot: filepath.Join(env.AuthDir, "tmp")})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	if a.Dispatcher == nil {
		t.Fatal("Boot did not wire the dispatcher")
	}
	a.Dispatcher.Reply = &captureReply{} // test-only swap; single-goroutine use
	return a
}

// failOnceReplySink fails the first Send then succeeds, to exercise the one
// allowed retry of a failed custom response.
type failOnceReplySink struct {
	captureReply
	sends int
}

func (f *failOnceReplySink) Send(context.Context, string, *waE2E.Message) error {
	f.sends++
	if f.sends == 1 {
		return errors.New("transport down")
	}
	return nil
}

// readDiag parses every JSONL line the recorder wrote into a flat event list.
func readDiag(t *testing.T, dir string) []map[string]any {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read diagnostics dir: %v", err)
	}
	var out []map[string]any
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "diag-") || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read segment: %v", err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("parse line %q: %v", line, err)
			}
			out = append(out, m)
		}
	}
	return out
}

func findEvent(events []map[string]any, typ, req string) map[string]any {
	for _, e := range events {
		if e["type"] != typ {
			continue
		}
		if req != "" && e["req"] != req {
			continue
		}
		return e
	}
	return nil
}

func diagDir(a *App) string { return filepath.Join(a.Env.AuthDir, "diagnostics") }

// TestDiagnosticInboundAndRuntime proves one command produces an inbound event
// with a hashed chat/sender plus a mirrored command_latency runtime event, and
// that no raw JID/phone digits are stored.
func TestDiagnosticInboundAndRuntime(t *testing.T) {
	a := diagApp(t)
	chat, sender := "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net"
	_ = a.HandleInboundMessage(context.Background(), dmEvent("DIAG1", chat, sender, ".about"))
	events := readDiag(t, diagDir(a))
	in := findEvent(events, "inbound", "DIAG1")
	if in == nil {
		t.Fatalf("no inbound event recorded; events=%v", events)
	}
	if in["cmd"] != "about" {
		t.Fatalf("inbound cmd = %v, want about", in["cmd"])
	}
	if rt := findEvent(events, "runtime", "DIAG1"); rt == nil {
		t.Fatalf("no runtime command_latency event recorded; events=%v", events)
	}
	raw := readRaw(t, diagDir(a))
	if strings.Contains(raw, "6281111111111") || strings.Contains(raw, "6282223334444") {
		t.Fatal("diagnostic segment leaked a raw JID/phone number")
	}
}

// TestDiagnosticDuplicateNotDouble proves a redelivered message id records the
// inbound interaction exactly once.
func TestDiagnosticDuplicateNotDouble(t *testing.T) {
	a := diagApp(t)
	chat, sender := "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net"
	_ = a.HandleInboundMessage(context.Background(), dmEvent("DUP1", chat, sender, ".about"))
	_ = a.HandleInboundMessage(context.Background(), dmEvent("DUP1", chat, sender, ".about"))
	n := 0
	for _, e := range readDiag(t, diagDir(a)) {
		if e["type"] == "inbound" && e["req"] == "DUP1" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("duplicate recorded %d inbound events, want 1", n)
	}
}

// TestDiagnosticViewOnceSuppressed proves a view-once inbound stores no content.
func TestDiagnosticViewOnceSuppressed(t *testing.T) {
	a := diagApp(t)
	env := ingest.Envelope{MessageID: "VO1", ChatJID: "c@s.whatsapp.net", SenderJID: "s@s.whatsapp.net", Kind: ingest.KindMessage, IsViewOnce: true, RawText: "view-once-secret"}
	a.recordInbound(context.Background(), env, "menu", nil)
	if strings.Contains(readRaw(t, diagDir(a)), "view-once-secret") {
		t.Fatal("view-once content was stored")
	}
	if findEvent(readDiag(t, diagDir(a)), "inbound", "VO1") == nil {
		t.Fatal("view-once interaction was not recorded as a marker")
	}
}

// TestDiagnosticCredentialRedacted proves a labeled credential is redacted by
// the shared recorder before it reaches disk.
func TestDiagnosticCredentialRedacted(t *testing.T) {
	a := diagApp(t)
	env := ingest.Envelope{MessageID: "CR1", ChatJID: "c@s.whatsapp.net", SenderJID: "s@s.whatsapp.net", Kind: ingest.KindMessage, RawText: "set api_key=sk-live-SUPERSECRET123456"}
	a.recordInbound(context.Background(), env, "set", nil)
	if strings.Contains(readRaw(t, diagDir(a)), "SUPERSECRET123456") {
		t.Fatal("credential value was stored in clear")
	}
}

// TestDiagnosticCredentialCommandSuppressed proves a known credential command's
// raw args (an unlabeled opaque secret) are never stored, while the interaction
// is still recorded (content-free) through the real pipeline.
func TestDiagnosticCredentialCommandSuppressed(t *testing.T) {
	a := diagApp(t)
	chat, sender := "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net"
	_ = a.HandleInboundMessage(context.Background(), dmEvent("CRED1", chat, sender, ".cekapikey hunter2opaque"))
	if strings.Contains(readRaw(t, diagDir(a)), "hunter2opaque") {
		t.Fatal("credential command arg was stored")
	}
	if findEvent(readDiag(t, diagDir(a)), "inbound", "CRED1") == nil {
		t.Fatal("credential interaction was not recorded")
	}
}

// TestDiagnosticPrivateQuoteSuppressed proves a quote behind a private wrapper
// (view-once) is never copied, while its id survives in meta.
func TestDiagnosticPrivateQuoteSuppressed(t *testing.T) {
	a := diagApp(t)
	quotedLeaf := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{ViewOnce: proto.Bool(true), Caption: proto.String("rahasia")}}
	env := ingest.Envelope{MessageID: "Q1", ChatJID: "c@s.whatsapp.net", SenderJID: "s@s.whatsapp.net", Kind: ingest.KindMessage, RawText: "lihat ini", Quoted: &ingest.QuotedMessage{StanzaID: "QT1", Participant: "p@s.whatsapp.net", Text: "rahasia", RawQuoted: quotedLeaf}}
	a.recordInbound(context.Background(), env, "menu", nil)
	if strings.Contains(readRaw(t, diagDir(a)), "rahasia") {
		t.Fatal("private quote text was stored")
	}
	ev := findEvent(readDiag(t, diagDir(a)), "inbound", "Q1")
	if ev == nil {
		t.Fatal("inbound not recorded")
	}
	meta, _ := ev["meta"].(map[string]any)
	if meta == nil || meta["quote_id"] != "QT1" {
		t.Fatalf("quote id missing: %v", ev["meta"])
	}
}

// TestDiagnosticRetryMarkerNoContent proves a failed first send followed by the
// one canonical retry stores the message content exactly once and the retry as a
// content-free marker.
func TestDiagnosticRetryMarkerNoContent(t *testing.T) {
	a := diagApp(t)
	chat, sender := "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net"
	payload, err := proto.Marshal(&waE2E.Message{Conversation: proto.String("respon")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.PutCustomResponse(context.Background(), chat, "halo", "text", payload); err != nil {
		t.Fatal(err)
	}
	a.Dispatcher.Reply = &failOnceReplySink{}
	_ = a.HandleInboundMessage(context.Background(), dmEvent("RETRY1", chat, sender, "halo"))
	_ = a.HandleInboundMessage(context.Background(), dmEvent("RETRY1", chat, sender, "halo"))
	var contentRows, markers int
	for _, e := range readDiag(t, diagDir(a)) {
		if e["type"] != "inbound" || e["req"] != "RETRY1" {
			continue
		}
		if e["outcome"] == "retry" {
			markers++
			continue
		}
		if c, ok := e["content"].(map[string]any); ok && c["text"] == "halo" {
			contentRows++
		}
	}
	if contentRows != 1 {
		t.Fatalf("content rows = %d, want 1", contentRows)
	}
	if markers != 1 {
		t.Fatalf("retry markers = %d, want 1", markers)
	}
}

// TestDiagnosticOutboundTraced proves a traced send records an outbound event
// with the request id and message id, hashed target, no raw JID.
func TestDiagnosticOutboundTraced(t *testing.T) {
	a := diagApp(t)
	jid, _ := types.ParseJID("6289998887777@s.whatsapp.net")
	ctx := diagnostics.WithTrace(context.Background(), diagnostics.Trace{Chat: "chathash", Sender: "senderhash", RequestID: "REQ1", Command: "about"})
	a.observeSend(wa.SendObservation{Context: ctx, To: jid, Phase: wa.SendPhaseSend, Message: &waE2E.Message{Conversation: proto.String("hello there")}, Result: wa.SendResult{ID: "OUT1"}})
	ev := findEvent(readDiag(t, diagDir(a)), "outbound", "REQ1")
	if ev == nil {
		t.Fatal("no outbound event recorded for traced send")
	}
	if ev["msg"] != "OUT1" {
		t.Fatalf("outbound msg id = %v, want OUT1", ev["msg"])
	}
	if strings.Contains(readRaw(t, diagDir(a)), "6289998887777") {
		t.Fatal("outbound segment leaked the raw target JID")
	}
}

// TestDiagnosticOutboundUnsolicited proves an untraced bot send (scheduled
// reminder / welcome) is recorded as an isolated outbound with the actual target
// hash and the unsolicited flag, and no fabricated request id.
func TestDiagnosticOutboundUnsolicited(t *testing.T) {
	a := diagApp(t)
	jid, _ := types.ParseJID("6289998887777@s.whatsapp.net")
	a.observeSend(wa.SendObservation{Context: context.Background(), To: jid, Phase: wa.SendPhaseSend, Message: &waE2E.Message{Conversation: proto.String("pengingat")}, Result: wa.SendResult{ID: "OUT2"}})
	var ev map[string]any
	for _, e := range readDiag(t, diagDir(a)) {
		if e["type"] == "outbound" && e["msg"] == "OUT2" {
			ev = e
		}
	}
	if ev == nil {
		t.Fatal("no outbound event recorded for untraced send")
	}
	if ev["req"] != nil {
		t.Fatalf("untraced send fabricated a request id: %v", ev["req"])
	}
	meta, _ := ev["meta"].(map[string]any)
	if meta == nil || meta["unsolicited"] != "1" {
		t.Fatalf("untraced send missing unsolicited flag: %v", ev["meta"])
	}
}

// TestDiagnosticPrepareFailureFallsBackToTraceChat proves a prepare-phase
// failure with no destination still records against the origin trace chat.
func TestDiagnosticPrepareFailureFallsBackToTraceChat(t *testing.T) {
	a := diagApp(t)
	ctx := diagnostics.WithTrace(context.Background(), diagnostics.Trace{Chat: "origchat", Sender: "senderhash", RequestID: "REQ2"})
	a.observeSend(wa.SendObservation{Context: ctx, Phase: wa.SendPhasePrepare, Err: os.ErrDeadlineExceeded, Media: &wa.MediaMeta{Kind: wa.MediaKindImage, MimeType: "image/png", Caption: "cap"}})
	ev := findEvent(readDiag(t, diagDir(a)), "outbound", "REQ2")
	if ev == nil {
		t.Fatal("no outbound prepare event recorded")
	}
	if ev["chat"] != "origchat" {
		t.Fatalf("prepare event chat = %v, want origin trace chat", ev["chat"])
	}
	if ev["outcome"] != "prepare_error" {
		t.Fatalf("prepare event outcome = %v, want prepare_error", ev["outcome"])
	}
}

// TestDiagnosticPreparePackMetadata proves a sticker-pack prepare failure stores
// the pack metadata and propagates truncation to the event flag.
func TestDiagnosticPreparePackMetadata(t *testing.T) {
	a := diagApp(t)
	ctx := diagnostics.WithTrace(context.Background(), diagnostics.Trace{Chat: "c", Sender: "s", RequestID: "PACK1"})
	a.observeSend(wa.SendObservation{Context: ctx, Phase: wa.SendPhasePrepare, Err: os.ErrDeadlineExceeded, Pack: &wa.PackMeta{Name: "pak", Count: 3, FileSize: 42, Truncated: true}})
	ev := findEvent(readDiag(t, diagDir(a)), "outbound", "PACK1")
	if ev == nil {
		t.Fatal("pack prepare event not recorded")
	}
	meta, _ := ev["meta"].(map[string]any)
	if meta == nil || meta["pack_name"] != "pak" || meta["pack_count"] != "3" || meta["pack_size"] != "42" {
		t.Fatalf("pack meta = %v, want name/count/size", ev["meta"])
	}
	if ev["truncated"] != true {
		t.Fatalf("pack truncation not propagated: %v", ev["truncated"])
	}
}

// TestDiagnosticUnknownOutcome proves an unknown (panic/not-provable) send is
// recorded as "unknown", never a false "sent".
func TestDiagnosticUnknownOutcome(t *testing.T) {
	a := diagApp(t)
	jid, _ := types.ParseJID("6289998887777@s.whatsapp.net")
	ctx := diagnostics.WithTrace(context.Background(), diagnostics.Trace{Chat: "c", Sender: "s", RequestID: "UNK1"})
	a.observeSend(wa.SendObservation{Context: ctx, To: jid, Phase: wa.SendPhaseSend, Message: &waE2E.Message{Conversation: proto.String("hi")}, Unknown: true})
	ev := findEvent(readDiag(t, diagDir(a)), "outbound", "UNK1")
	if ev == nil || ev["outcome"] != "unknown" {
		t.Fatalf("unknown outcome = %v, want unknown", ev)
	}
}

// TestDiagnosticAcceptedWithoutID proves a nil-error send with no ACK id is not
// shown as delivered.
func TestDiagnosticAcceptedWithoutID(t *testing.T) {
	a := diagApp(t)
	jid, _ := types.ParseJID("6289998887777@s.whatsapp.net")
	ctx := diagnostics.WithTrace(context.Background(), diagnostics.Trace{Chat: "c", Sender: "s", RequestID: "NOID1"})
	a.observeSend(wa.SendObservation{Context: ctx, To: jid, Phase: wa.SendPhaseSend, Message: &waE2E.Message{Conversation: proto.String("hi")}})
	ev := findEvent(readDiag(t, diagDir(a)), "outbound", "NOID1")
	if ev == nil || ev["outcome"] != "accepted_without_id" {
		t.Fatalf("no-id outcome = %v, want accepted_without_id", ev)
	}
}

// TestDiagnosticRealSenderPreError drives the REAL wa.Sender (clientless) so the
// observer is exercised by the actual SendProto funnel, not a hand-built seam.
func TestDiagnosticRealSenderPreError(t *testing.T) {
	a := diagApp(t)
	snd := &wa.Sender{}
	snd.SetObserver(a.observeSend)
	jid, _ := types.ParseJID("6289998887777@s.whatsapp.net")
	ctx := diagnostics.WithTrace(context.Background(), diagnostics.Trace{Chat: "c", Sender: "s", RequestID: "PRE1"})
	if _, err := snd.SendText(ctx, jid, "hai"); err == nil {
		t.Fatal("expected a pre-send error from a clientless sender")
	}
	ev := findEvent(readDiag(t, diagDir(a)), "outbound", "PRE1")
	if ev == nil || ev["outcome"] != "error" {
		t.Fatalf("real-sender pre-error = %v, want error outcome", ev)
	}
}

// TestDiagnosticDisabledNoDir proves the recorder stays closed and creates no
// directory when DIAGNOSTIC_RECORDING is off.
func TestDiagnosticDisabledNoDir(t *testing.T) {
	env := testEnv(t)
	cfgPath := filepath.Join(env.AuthDir, "config.json")
	if err := config.SaveFileAtomic(cfgPath, &config.FileConfig{BotName: "Off", Cfg: config.RuntimeCfg{Public: true}}); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", ConfigPath: cfgPath, TempRoot: filepath.Join(env.AuthDir, "tmp")})
	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	if a.diag != nil {
		t.Fatal("recorder opened while disabled")
	}
	if _, err := os.Stat(filepath.Join(env.AuthDir, "diagnostics")); !os.IsNotExist(err) {
		t.Fatalf("diagnostics dir exists while disabled: %v", err)
	}
}

// TestDiagnosticBurstTrace proves a coalesced burst correlates the anchor
// request id with EVERY original bubble id.
func TestDiagnosticBurstTrace(t *testing.T) {
	frames := []dispatch.BurstFrame{{Env: ingest.Envelope{MessageID: "B1", ChatJID: "c@s.whatsapp.net", SenderJID: "s@s.whatsapp.net"}}, {Env: ingest.Envelope{MessageID: "B2", ChatJID: "c@s.whatsapp.net", SenderJID: "s@s.whatsapp.net"}}}
	tr := burstTrace(frames)
	if tr.RequestID != "B2" {
		t.Fatalf("anchor request id = %q, want B2", tr.RequestID)
	}
	if len(tr.OriginalIDs) != 2 || tr.OriginalIDs[0] != "B1" || tr.OriginalIDs[1] != "B2" {
		t.Fatalf("original ids = %v, want [B1 B2]", tr.OriginalIDs)
	}
}

// TestDiagnosticWithTraceCtx proves the scheduler job wrapper re-attaches the
// captured trace to the worker context.
func TestDiagnosticWithTraceCtx(t *testing.T) {
	tr := diagnostics.Trace{Chat: "c", Sender: "s", RequestID: "r1"}
	var got diagnostics.Trace
	var ok bool
	wrapped := withTraceCtx(func(ctx context.Context) { got, ok = diagnostics.TraceFrom(ctx) }, tr)
	wrapped(context.Background())
	if !ok || got.RequestID != "r1" || got.Chat != "c" {
		t.Fatalf("worker context missing trace: ok=%v got=%+v", ok, got)
	}
}

// TestDiagnosticHandlerCreditOutcome proves the allowlisted credit_outcome
// runtime event is captured with its safe tx/cost fields when a trace exists.
func TestDiagnosticHandlerCreditOutcome(t *testing.T) {
	dir := t.TempDir()
	rec, err := diagnostics.Open(dir)
	if err != nil {
		t.Fatalf("open recorder: %v", err)
	}
	t.Cleanup(func() { _ = rec.Close() })
	logger := slog.New(newDiagHandler(slog.NewTextHandler(io.Discard, nil), rec))
	ctx := diagnostics.WithTrace(context.Background(), diagnostics.Trace{Chat: "chathash", Sender: "senderhash", RequestID: "C1"})
	logger.InfoContext(ctx, "credit_outcome", "tx_id", "TX1", "cost", 3, "noop", false, "cmd", "paid", "msg_id", "M1", "ledger", "required")
	ev := findEvent(readDiag(t, dir), "runtime", "C1")
	if ev == nil {
		t.Fatal("credit_outcome runtime event not captured")
	}
	meta, _ := ev["meta"].(map[string]any)
	if meta == nil || meta["tx_id"] != "TX1" || meta["cost"] != "3" || meta["ledger"] != "required" {
		t.Fatalf("credit_outcome meta = %v, want tx/cost/ledger", ev["meta"])
	}
}

// TestDiagnosticHandlerIgnoresUntraced proves a runtime log line with no trace
// is never stored (no fabricated interaction).
func TestDiagnosticHandlerIgnoresUntraced(t *testing.T) {
	dir := t.TempDir()
	rec, err := diagnostics.Open(dir)
	if err != nil {
		t.Fatalf("open recorder: %v", err)
	}
	t.Cleanup(func() { _ = rec.Close() })
	logger := slog.New(newDiagHandler(slog.NewTextHandler(io.Discard, nil), rec))
	logger.InfoContext(context.Background(), "command_latency", "cmd", "about", "msg_id", "NOPE")
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "diag-") {
			t.Fatal("untraced runtime log line was stored")
		}
	}
}

// TestDiagnosticHandlerCapturesAtWarnLevel proves diag mirroring still works
// when the base logger is at warn (the diag-eligible Info capture is independent
// of the ordinary log level).
func TestDiagnosticHandlerCapturesAtWarnLevel(t *testing.T) {
	dir := t.TempDir()
	rec, err := diagnostics.Open(dir)
	if err != nil {
		t.Fatalf("open recorder: %v", err)
	}
	t.Cleanup(func() { _ = rec.Close() })
	base := slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelWarn})
	logger := slog.New(newDiagHandler(base, rec))
	ctx := diagnostics.WithTrace(context.Background(), diagnostics.Trace{Chat: "c", Sender: "s", RequestID: "W1"})
	logger.InfoContext(ctx, "credit_outcome", "tx_id", "TX9", "cost", 2, "noop", false, "ledger", "required")
	if findEvent(readDiag(t, dir), "runtime", "W1") == nil {
		t.Fatal("info event not captured at warn level")
	}
}

func TestDiagnosticSensitiveRuntimeOmitsMetadata(t *testing.T) {
	a := diagApp(t)
	ctx := diagnostics.WithTrace(context.Background(), diagnostics.Trace{RequestID: "SECRET-RUNTIME", Sensitive: true})
	a.Logger.InfoContext(ctx, "completion_attempt", "model", "opaque-sensitive-value", "status", "ok")
	if strings.Contains(readRaw(t, diagDir(a)), "opaque-sensitive-value") {
		t.Fatal("sensitive runtime metadata was retained")
	}
}

func TestDiagnosticAmbientGroupExcluded(t *testing.T) {
	a := diagApp(t)
	a.HandleInboundMessage(context.Background(), groupEvent("AMBIENT", "6282223334444@g.us", "6281111111111@s.whatsapp.net", "obrolan biasa bukan untuk bot"))
	result, err := diagnostics.Read(context.Background(), diagDir(a), diagnostics.Query{})
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range result.Events {
		if event.Type == "inbound" {
			t.Fatalf("ambient group text recorded: %+v", event)
		}
	}
}

type diagnosticBurstReply struct {
	*burstReply
	a *App
}

func (r *diagnosticBurstReply) ReplyText(ctx context.Context, chat, _, _, text string) error {
	jid, err := types.ParseJID(chat)
	if err != nil {
		return err
	}
	r.a.observeSend(wa.SendObservation{Context: ctx, To: jid, Phase: wa.SendPhaseSend, Message: burstText(text), Result: wa.SendResult{ID: "BURST-ACK"}})
	return r.burstReply.ReplyText(ctx, chat, "", "", text)
}

func TestDiagnosticActualBurstCorrelation(t *testing.T) {
	a := diagApp(t)
	p := &burstProvider{reply: "jawaban gabungan"}
	reply := wireBurst(t, a, p, 100)
	a.Dispatcher.Reply = &diagnosticBurstReply{burstReply: reply, a: a}
	a.sched = newScheduler(context.Background(), a.Logger)
	a.sched.burstWindow = 120 * time.Millisecond
	for _, id := range []string{"DIAG-B1", "DIAG-B2"} {
		if got := a.HandleInboundMessage(context.Background(), passiveEvent(id, passiveChat, passiveUser, burstText("bubble "+id))); got != dispatch.ResultOK {
			t.Fatalf("admission %s = %v", id, got)
		}
	}
	waitAIIdle(t, a.sched)
	if calls, _ := p.snapshot(); calls != 1 {
		t.Fatalf("provider calls = %d, want one", calls)
	}
	events := readDiag(t, diagDir(a))
	if findEvent(events, "inbound", "DIAG-B1") == nil || findEvent(events, "inbound", "DIAG-B2") == nil {
		t.Fatal("original bubble records missing")
	}
	out := findEvent(events, "outbound", "DIAG-B2")
	if out == nil || out["msg"] != "BURST-ACK" {
		t.Fatalf("burst answer correlation = %v", out)
	}
	meta, _ := out["meta"].(map[string]any)
	if meta["orig_ids"] != "DIAG-B1,DIAG-B2" {
		t.Fatalf("burst original ids = %v", meta)
	}
	rows := passiveLedger(t, a)
	if len(rows) != 2 || rows[0].Status != "committed" || rows[1].Status != "committed" || rows[0].Cost != 1 || rows[1].Cost != 1 {
		t.Fatalf("original-bubble ledger changed: %+v", rows)
	}
}

// TestDiagnosticScalarOmitsNonScalar proves a non-scalar value (a possible raw
// body under an allowlisted key) is omitted, not stringified.
func TestDiagnosticScalarOmitsNonScalar(t *testing.T) {
	if v, ok := diagScalar(slog.StringValue("x")); !ok || v != "x" {
		t.Fatalf("string scalar = %q,%v", v, ok)
	}
	if _, ok := diagScalar(slog.AnyValue(struct{ A string }{A: "body"})); ok {
		t.Fatal("non-scalar value was resolved")
	}
}

// TestDiagnosticAppendAfterCloseNoPanic proves a recorder write failure after
// Close is swallowed (logged via the base logger), never surfaced.
func TestDiagnosticAppendAfterCloseNoPanic(t *testing.T) {
	a := diagApp(t)
	if err := a.diag.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	env := ingest.Envelope{MessageID: "IO1", ChatJID: "c@s.whatsapp.net", SenderJID: "s@s.whatsapp.net", Kind: ingest.KindMessage, RawText: "x"}
	a.recordInbound(context.Background(), env, "about", nil) // must not panic
}

// TestDiagnosticRecordTerminal proves an early-handled frame gets a terminal
// runtime status when a trace exists, and is a no-op without one.
func TestDiagnosticRecordTerminal(t *testing.T) {
	a := diagApp(t)
	ctx := diagnostics.WithTrace(context.Background(), diagnostics.Trace{Chat: "c", Sender: "s", RequestID: "T1", Command: "menu"})
	a.recordTerminal(ctx, ingest.Envelope{Command: "menu"}, "moderation")
	ev := findEvent(readDiag(t, diagDir(a)), "runtime", "T1")
	if ev == nil || ev["outcome"] != "moderation" {
		t.Fatalf("terminal runtime status missing: %v", ev)
	}
	a.recordTerminal(context.Background(), ingest.Envelope{Command: "menu"}, "x") // untraced no-op
}

// TestDiagnosticTapThroughInbound proves an interactive tap is recorded through
// the real HandleInboundMessage pipeline, not just recordInbound.
func TestDiagnosticTapThroughInbound(t *testing.T) {
	a := diagApp(t)
	chat, sender := "6282223334444@s.whatsapp.net", "6281111111111@s.whatsapp.net"
	evt := dmEvent("TAP1", chat, sender, "")
	evt.Message = &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{SelectedRowID: proto.String(".about")}}}
	_ = a.HandleInboundMessage(context.Background(), evt)
	if findEvent(readDiag(t, diagDir(a)), "inbound", "TAP1") == nil {
		t.Fatal("tap interaction was not recorded through the pipeline")
	}
}

// TestDiagnosticReactionIDs proves a reaction interaction records the emoji and
// target id (tap/reaction correlation) with a hashed sender.
func TestDiagnosticReactionIDs(t *testing.T) {
	a := diagApp(t)
	env := ingest.Envelope{MessageID: "R1", ChatJID: "c@s.whatsapp.net", SenderJID: "s@s.whatsapp.net", Kind: ingest.KindReaction, ReactionEmoji: "👍", ReactionTargetID: "T1"}
	a.recordInbound(context.Background(), env, "menu", nil)
	ev := findEvent(readDiag(t, diagDir(a)), "inbound", "R1")
	if ev == nil {
		t.Fatal("reaction inbound not recorded")
	}
	meta, _ := ev["meta"].(map[string]any)
	if meta == nil || meta["kind"] != "reaction" || meta["emoji"] != "👍" || meta["reaction_target"] != "T1" {
		t.Fatalf("reaction meta = %v, want kind/emoji/target", ev["meta"])
	}
}

// TestDiagnosticAmbiguousSend proves an ambiguous send is recorded as "unknown"
// (never a false "sent" or a generic "error").
func TestDiagnosticAmbiguousSend(t *testing.T) {
	a := diagApp(t)
	jid, _ := types.ParseJID("6289998887777@s.whatsapp.net")
	ctx := diagnostics.WithTrace(context.Background(), diagnostics.Trace{Chat: "chathash", Sender: "senderhash", RequestID: "AMB"})
	a.observeSend(wa.SendObservation{Context: ctx, To: jid, Phase: wa.SendPhaseSend, Message: &waE2E.Message{Conversation: proto.String("hi")}, Err: &wa.SendAmbiguousError{Err: errors.New("socket closed")}})
	ev := findEvent(readDiag(t, diagDir(a)), "outbound", "AMB")
	if ev == nil {
		t.Fatal("ambiguous send not recorded")
	}
	if ev["outcome"] != "unknown" {
		t.Fatalf("ambiguous outcome = %v, want unknown", ev["outcome"])
	}
	meta, _ := ev["meta"].(map[string]any)
	if meta == nil || meta["ambiguous"] != "1" {
		t.Fatalf("ambiguous flag missing: %v", ev["meta"])
	}
}

func onlySegment(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read diagnostics dir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "diag-") && strings.HasSuffix(e.Name(), ".jsonl") {
			return e.Name()
		}
	}
	t.Fatal("no diagnostic segment found")
	return ""
}

func readRaw(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, onlySegment(t, dir)))
	if err != nil {
		t.Fatalf("read segment: %v", err)
	}
	return string(b)
}
