// media_usage_test.go — outcome-consistency regression for the maker +
// downloader command families (UsageError conversion). Every case runs the
// REAL Dispatcher against a REAL temp store so the financial shape is proven on
// the ledger, not just the handler return value:
//
//   - no-work (missing media/link/text, no adapter/queue, .swm without a pack
//     name, unsupported .burik media): the handler returns a
//     *dispatch.UsageError, so the dispatcher refunds in FULL exactly once,
//     sends exactly ONE reply, records ZERO provider/send calls, and leaves the
//     command counter at 0.
//   - operational failure (media download blows up): the handler returns a plain
//     error, so the dispatcher sends exactly one financial feedback line and
//     refunds — never a second "usage" line.
//   - success: the output shape reaches the right media verb and the lease is
//     committed (balance moves by the command cost).
//
// A paid route is used throughout so the refund path actually touches the
// ledger (owner / cost-0 leases are Noop and would prove nothing about money).
package commands

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// usageHarness wires a fully real pipeline: temp store, real credits service,
// real Router (all domains), and a Dispatcher whose Reply is a counting
// messenger. The Dispatcher (and its dedupe journal) is built ONCE so redelivery
// semantics are observable across calls.
type usageHarness struct {
	db     *store.DB
	router *dispatch.Router
	deps   *Deps
	media  *countingMedia
	msgr   *countingMessenger
	d      *dispatch.Dispatcher
}

// countingMessenger records terminal user text replies (the dispatcher's usage
// / refund lines); it satisfies dispatch.ReplyMessenger.
type countingMessenger struct {
	replies atomic.Int64
	texts   []string
}

func (m *countingMessenger) ReplyText(_ context.Context, _, _, _, text string) error {
	m.replies.Add(1)
	m.texts = append(m.texts, text)
	return nil
}
func (m *countingMessenger) React(context.Context, string, string, string) error { return nil }
func (m *countingMessenger) RevokeMessage(context.Context, string, string, string) error {
	return nil
}
func (m *countingMessenger) Send(context.Context, string, *waE2E.Message) error { return nil }

// countingMedia satisfies MediaMessenger and counts each media verb, so "no
// provider/send work" is proven by zero observed sends rather than by reading
// the handler code.
type countingMedia struct {
	stickers atomic.Int64
	images   atomic.Int64
	videos   atomic.Int64
	audios   atomic.Int64
	sendErr  error
}

func (m *countingMedia) SendSticker(ctx context.Context, _, _ string, _ []byte) error {
	m.stickers.Add(1)
	if m.sendErr == nil {
		dispatch.RecordEffect(ctx)
	}
	return m.sendErr
}
func (m *countingMedia) SendImage(ctx context.Context, _, _, _ string, _ []byte) error {
	m.images.Add(1)
	if m.sendErr == nil {
		dispatch.RecordEffect(ctx)
	}
	return m.sendErr
}
func (m *countingMedia) SendVideo(ctx context.Context, _, _, _ string, _ []byte) error {
	m.videos.Add(1)
	if m.sendErr == nil {
		dispatch.RecordEffect(ctx)
	}
	return m.sendErr
}
func (m *countingMedia) SendAudio(ctx context.Context, _, _ string, _ []byte, _ bool) error {
	m.audios.Add(1)
	if m.sendErr == nil {
		dispatch.RecordEffect(ctx)
	}
	return m.sendErr
}

func (m *countingMedia) total() int64 {
	return m.stickers.Load() + m.images.Load() + m.videos.Load() + m.audios.Load()
}

func newUsageHarness(t *testing.T) *usageHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "usage.sqlite")})
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfgPath := filepath.Join(dir, "config.json")
	if err := config.SaveFileAtomic(cfgPath, &config.FileConfig{BotName: "UsageBot"}); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	loaded, _, err := config.LoadFileWithRecovery(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	media := &countingMedia{}
	h := &usageHarness{db: db, media: media, msgr: &countingMessenger{}}
	ytQueue := download.NewQueue("yt-dlp", 1, 4)
	galQueue := download.NewQueue("gallery-dl", 1, 4)
	deps := &Deps{
		Credits:       credits.NewService(db),
		DB:            db,
		Config:        config.NewManager(cfgPath, loaded),
		StartedAt:     time.Now(),
		Media:         media,
		DownloadMedia: fakeDownloader,
		TempDir:       dir,
		Queue:         ytQueue,
		GalleryQueue:  galQueue,
	}
	// Close the ORIGINAL queue handles: a case may nil Deps.Queue to exercise
	// the offline path, and the cleanup must not follow that mutation.
	t.Cleanup(func() {
		ytQueue.Close()
		galQueue.Close()
	})
	reg := dispatch.NewRegistry()
	if err := RegisterAll(reg, deps); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	deps.Router = reg.Freeze()
	h.router, h.deps = deps.Router, deps
	// One Dispatcher for the whole harness: a single dedupe journal, so a
	// redelivery of the same MessageID is observable as a duplicate.
	h.d = &dispatch.Dispatcher{
		Router: h.router, Credits: deps.Credits, DB: db,
		Deduper:       ingest.NewDeduper(0, 0, 0),
		Reply:         h.msgr,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		Owner:         func(string, string) bool { return false },
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	return h
}

// fund gives the paying user a known balance so a full refund / committed
// charge is directly observable.
func (h *usageHarness) fund(t *testing.T, amount int64) {
	t.Helper()
	if _, err := h.db.GetOrCreateProfile(context.Background(), userJID, "UsageUser"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := h.db.AddCredits(context.Background(), userJID, amount); err != nil {
		t.Fatalf("fund: %v", err)
	}
}

func (h *usageHarness) balance(t *testing.T) int64 {
	t.Helper()
	p, err := h.db.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	return p.Credits
}

func (h *usageHarness) commandCount(t *testing.T) int64 {
	t.Helper()
	p, err := h.db.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatalf("commandCount: %v", err)
	}
	return p.CommandCount
}

// dispatch runs one envelope through the harness Dispatcher.
func (h *usageHarness) dispatch(t *testing.T, msgID, cmd string, media ingest.MediaKind, args string) dispatch.Result {
	t.Helper()
	env := ingest.Envelope{
		MessageID: msgID, ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage,
		Prefix: ".", Command: cmd, RawArgs: args, Args: fieldsOf(args),
		Media: ingest.MediaInfo{Kind: media},
	}
	return h.d.Dispatch(context.Background(), env, time.Now())
}

// ledgerRows counts credit_transactions rows (0 = the reservation never ran).
func (h *usageHarness) ledgerRows(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&n); err != nil {
		t.Fatalf("ledger count: %v", err)
	}
	return n
}

// ---------- no-work → UsageError: full refund, one reply, no work ----------

// TestMakerDownloaderNoWorkIsFullRefundOneReplyNoWork is the shared outcome
// test: every bad-input / no-adapter branch must refund in full, send exactly
// one hint, and perform zero provider or send work, without counting the
// command.
func TestMakerDownloaderNoWorkIsFullRefundOneReplyNoWork(t *testing.T) {
	cases := []struct {
		name    string
		cmd     string
		media   ingest.MediaKind
		args    string
		prep    func(h *usageHarness)
		wantSub string
	}{
		{name: "s-missing-media", cmd: "s", media: ingest.MediaNone, wantSub: "reply/attach"},
		{name: "burik-missing-media", cmd: "burik", media: ingest.MediaNone, wantSub: "reply/attach"},
		{name: "triggered-missing-media", cmd: "triggered", media: ingest.MediaNone, wantSub: "reply/attach"},
		{name: "smeme-missing-text", cmd: "smeme", media: ingest.MediaImage, wantSub: "teks meme"},
		{name: "swm-missing-pack", cmd: "swm", media: ingest.MediaImage, wantSub: "watermark"},
		{name: "qc-missing-text", cmd: "qc", media: ingest.MediaNone, wantSub: "qc"},
		{name: "brat-missing-text", cmd: "brat", media: ingest.MediaNone, wantSub: "brat"},
		{name: "burik-unsupported-document", cmd: "burik", media: ingest.MediaDocument, wantSub: "gambar"},
		{name: "burik-nil-adapter", cmd: "burik", media: ingest.MediaImage,
			prep: func(h *usageHarness) { h.deps.Media = nil }, wantSub: "reply/attach"},
		{name: "ytdlp-no-url", cmd: "ytdlp", media: ingest.MediaNone, wantSub: "kasih link"},
		{name: "ytmp3-no-url", cmd: "ytmp3", media: ingest.MediaNone, wantSub: "kasih link"},
		{name: "playvn-no-url", cmd: "playvn", media: ingest.MediaNone, wantSub: "playvn"},
		{
			name: "qc-no-adapter", cmd: "qc", media: ingest.MediaNone, args: "halo dunia",
			prep:    func(h *usageHarness) { h.deps.Media = nil },
			wantSub: "adapter media",
		},
		{
			name: "brat-no-adapter", cmd: "brat", media: ingest.MediaNone, args: "halo",
			prep:    func(h *usageHarness) { h.deps.Media = nil },
			wantSub: "adapter media",
		},
		{
			name: "ytdlp-queue-offline", cmd: "ytdlp", media: ingest.MediaNone, args: "https://example.com/v",
			prep:    func(h *usageHarness) { h.deps.Queue = nil },
			wantSub: "offline",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newUsageHarness(t)
			h.fund(t, 100)
			if tc.prep != nil {
				tc.prep(h)
			}
			before := h.balance(t)

			got := h.dispatch(t, "nowork-"+tc.name, tc.cmd, tc.media, tc.args)
			if got != dispatch.ResultOK {
				t.Fatalf("dispatch = %v, want OK (usage is a served outcome)", got)
			}
			if after := h.balance(t); after != before {
				t.Fatalf("balance = %d, want %d (full refund)", after, before)
			}
			if n := h.msgr.replies.Load(); n != 1 {
				t.Fatalf("replies = %d (%q), want exactly 1 usage hint", n, h.msgr.texts)
			}
			if msg := h.msgr.texts[0]; tc.wantSub != "" && !strings.Contains(strings.ToLower(msg), strings.ToLower(tc.wantSub)) {
				t.Fatalf("usage hint %q does not mention %q", msg, tc.wantSub)
			}
			if n := h.media.total(); n != 0 {
				t.Fatalf("media sends = %d, want 0 (no work on a usage outcome)", n)
			}
			// A PAID route must have reserved + refunded (a ledger row proof);
			// a zero-cost route never touches the ledger at all.
			if cost := credits.CommandCost(tc.cmd).Cost; cost > 0 {
				if h.ledgerRows(t) == 0 {
					t.Fatalf("paid route %q: no ledger row (reservation/refund never ran)", tc.cmd)
				}
			}
		})
	}
}

// TestUsageOutcomeDoesNotCountCommand proves the usage path skips the command
// counter (nothing-to-do is not a served command).
func TestUsageOutcomeDoesNotCountCommand(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	h.dispatch(t, "nocount-brat", "brat", ingest.MediaNone, "")
	if n := h.commandCount(t); n != 0 {
		t.Fatalf("command counter = %d, want 0 (usage must not count)", n)
	}
}

// TestBurikInputByteLimitRefundAndDedupe proves the shared INPUT byte bound is a
// served usage outcome on the REAL dispatcher: an over-cap payload returns a
// UsageError (from ffmpeg.ErrBurikInput, before any external process), so the
// lease is refunded in full exactly once, one hint is sent, the command counter
// stays 0, and a same-id redelivery is a duplicate that never re-downloads.
// There is no reply-only 15s metadata guard: audio safety is the same
// ffmpeg.Burik 64MiB/600s bound for every source.
func TestBurikInputByteLimitRefundAndDedupe(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	before := h.balance(t)
	downloads := 0
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		downloads++
		return make([]byte, ffmpeg.MaxConvertInputBytes+1), "image/png", nil
	}
	env := ingest.Envelope{
		MessageID: "burik-over-input", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".", Command: "burik",
		Media: ingest.MediaInfo{Kind: ingest.MediaImage},
	}
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want served usage", got)
	}
	if h.balance(t) != before || h.ledgerStatus(t) != "refunded" || h.commandCount(t) != 0 {
		t.Fatal("input limit must fully refund once without counting a command")
	}
	if downloads != 1 || h.media.total() != 0 || h.msgr.replies.Load() != 1 {
		t.Fatalf("downloads=%d sends=%d replies=%d, want 1/0/1", downloads, h.media.total(), h.msgr.replies.Load())
	}
	if msg := h.msgr.texts[0]; !strings.Contains(strings.ToLower(msg), "input") {
		t.Fatalf("hint = %q, want it to name INPUT", msg)
	}
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if downloads != 1 || h.msgr.replies.Load() != 1 {
		t.Fatalf("redelivery re-ran work: downloads=%d replies=%d", downloads, h.msgr.replies.Load())
	}
}

// TestUsageRedeliveryIsDuplicateNotRetry proves the usage outcome journals the
// frame terminal (served): a redelivery is a duplicate, never a second hint.
func TestUsageRedeliveryIsDuplicateNotRetry(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	if first := h.dispatch(t, "dup-brat", "brat", ingest.MediaNone, ""); first != dispatch.ResultOK {
		t.Fatalf("first = %v, want OK", first)
	}
	if got := h.dispatch(t, "dup-brat", "brat", ingest.MediaNone, ""); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate (terminal journal)", got)
	}
	if n := h.msgr.replies.Load(); n != 1 {
		t.Fatalf("replies = %d, want 1 (redelivery adds nothing)", n)
	}
}

// ---------- operational failure → one financial reply, refund ----------

// TestOperationalFailureOneFinancialReply proves a genuine media-download
// failure returns a plain error (not a UsageError), so the dispatcher emits ONE
// financial feedback line and refunds — never a second "usage" line.
func TestOperationalFailureOneFinancialReply(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	before := h.balance(t)
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return nil, "", errors.New("network down")
	}

	got := h.dispatch(t, "opfail-burik", "burik", ingest.MediaImage, "")
	if got != dispatch.ResultFailed {
		t.Fatalf("dispatch = %v, want Failed (operational failure)", got)
	}
	if after := h.balance(t); after != before {
		t.Fatalf("balance = %d, want %d (refunded after failure)", after, before)
	}
	if n := h.msgr.replies.Load(); n != 1 {
		t.Fatalf("replies = %d (%q), want exactly 1 financial reply", n, h.msgr.texts)
	}
	if n := h.media.total(); n != 0 {
		t.Fatalf("media sends = %d, want 0 (failure before send)", n)
	}
}

// ---------- success → output shape + committed charge ----------

// ledgerStatus returns the single ledger row's status (reserved/committed/...).
func (h *usageHarness) ledgerStatus(t *testing.T) string {
	t.Helper()
	var status string
	if err := h.db.QueryRow(`SELECT status FROM credit_transactions`).Scan(&status); err != nil {
		t.Fatalf("ledger status: %v", err)
	}
	return status
}

// TestSuccessfulMakerChargeAndShape proves a genuine success reaches the right
// media verb and COMMITS the charge (the ledger row ends "committed", and the
// command counter advances). A free plan spends daily credits first, so the
// permanent balance is not the right place to observe the charge.
func TestSuccessfulMakerChargeAndShape(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)

	got := h.dispatch(t, "ok-qc", "qc", ingest.MediaNone, "halo dunia")
	if got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	if n := h.media.stickers.Load(); n != 1 {
		t.Fatalf(".qc stickers sent = %d, want 1", n)
	}
	if status := h.ledgerStatus(t); status != "committed" {
		t.Fatalf("ledger status = %q, want committed (charge kept)", status)
	}
	if n := h.commandCount(t); n != 1 {
		t.Fatalf("command counter = %d, want 1 (success counts)", n)
	}
}

// TestDownloaderUsageHintNamesTypedCommand pins the real registry/envelope
// path: each platform trigger answers with its own usage line, not the generic
// `.yt` shape hint. A generic alias keeps the shape fallback.
func TestDownloaderUsageHintNamesTypedCommand(t *testing.T) {
	cases := []struct{ cmd, want string }{
		{"yt", " `.yt <url>` - kasih link yang mau diunduh ya"},
		{"tt", " `.tt <url>` - kasih link yang mau diunduh ya"},
		{"tiktok", " `.tiktok <url>` - kasih link yang mau diunduh ya"},
		{"tiktokdl", " `.tiktokdl <url>` - kasih link yang mau diunduh ya"},
		{"ig", " `.ig <url>` - kasih link yang mau diunduh ya"},
		{"instagram", " `.instagram <url>` - kasih link yang mau diunduh ya"},
		{"igdl", " `.igdl <url>` - kasih link yang mau diunduh ya"},
		{"fb", " `.fb <url>` - kasih link yang mau diunduh ya"},
		{"ytdlp", " `.yt <url>` - kasih link yang mau diunduh ya"},
	}
	for _, tc := range cases {
		t.Run(tc.cmd, func(t *testing.T) {
			h := newUsageHarness(t)
			h.fund(t, 100)
			before := h.balance(t)

			if got := h.dispatch(t, "hint-"+tc.cmd, tc.cmd, ingest.MediaNone, ""); got != dispatch.ResultOK {
				t.Fatalf("dispatch = %v, want OK (usage is a served outcome)", got)
			}
			if n := h.msgr.replies.Load(); n != 1 {
				t.Fatalf("replies = %d (%q), want exactly 1 usage hint", n, h.msgr.texts)
			}
			if got := h.msgr.texts[0]; got != tc.want {
				t.Fatalf("usage hint = %q, want %q", got, tc.want)
			}
			if after := h.balance(t); after != before {
				t.Fatalf("balance = %d, want %d (full refund)", after, before)
			}
			if n := h.media.total(); n != 0 {
				t.Fatalf("media sends = %d, want 0 (no work on a usage outcome)", n)
			}
			if h.ledgerRows(t) == 0 {
				t.Fatal("paid route: no ledger row (reservation/refund never ran)")
			}
		})
	}
}

// TestYtmp4NoURLIsUsageNotSend guards the downloader shape: `.ytmp4` with no
// URL is a usage outcome (no charge, no send), proving the video command does
// not fall through to the voice/audio handler.
func TestYtmp4NoURLIsUsageNotSend(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	before := h.balance(t)
	if got := h.dispatch(t, "ytmp4-nourl", "ytmp4", ingest.MediaNone, ""); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	if after := h.balance(t); after != before {
		t.Fatalf("balance moved on a usage outcome: %d -> %d", before, after)
	}
	if n := h.media.total(); n != 0 {
		t.Fatalf("media sends = %d, want 0", n)
	}
	if n := h.msgr.replies.Load(); n != 1 {
		t.Fatalf("replies = %d, want 1", n)
	}
}
