// vhd_failure_test.go — .vhd provider-failure regressions through the real
// handler and dispatcher: safe FailureNote reason, quiet exempt failures, paid
// ledger truth, typed relay failures, timeout, SizeError evidence, privacy,
// and success send.
package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/relay"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func newVHDDispatchHarness(t *testing.T, owner bool) (*harness, *mediaToolsHarness, *dispatch.Dispatcher) {
	t.Helper()
	h := newHarness(t)
	mh := newMediaToolsHarness(t)
	reg := dispatch.NewRegistry()
	if err := registerMediaToolsSpecs(reg, mh.m); err != nil {
		t.Fatal(err)
	}
	d := &dispatch.Dispatcher{
		Router: reg.Freeze(), DB: h.deps.DB, Credits: h.deps.Credits,
		Reply: h.msgr, Deduper: ingest.NewDeduper(0, 0, 0),
	}
	if owner {
		d.Owner = func(senderJID, _ string) bool { return senderJID == ownerJID }
	}
	return h, mh, d
}

func vhdFixtureFailureResponse(t *testing.T, mh *mediaToolsHarness, status int, body string) {
	t.Helper()
	mh.setRhinAPI(t, rhinAPIRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/ai/video-enhance" {
			return rhinAPIJSONResponse(req, status, body), nil
		}
		return mh.routeRhinAPI(req), nil
	}))
}

func vhdFailureNote(t *testing.T, err error) *dispatch.FailureNote {
	t.Helper()
	requireNotUsage(t, err)
	var note *dispatch.FailureNote
	if !errors.As(err, &note) {
		t.Fatalf("err = %v, want a dispatch.FailureNote", err)
	}
	return note
}

func TestVideoEnhanceProviderFailureOwnerNoopStatus(t *testing.T) {
	h, mh, d := newVHDDispatchHarness(t, true)
	vhdFixtureFailureResponse(t, mh, http.StatusInternalServerError,
		`{"error":{"code":"upstream_unavailable","message":"decode failed key=fixture-key-LEAK url=https://provider.invalid/private?key=sk-FIXTURE","retryable":false,"outcome_unknown":true},"meta":{"request_id":"req-vhd"}}`)
	if _, err := h.deps.DB.GetOrCreateProfile(context.Background(), userJID, "fixture"); err != nil {
		t.Fatal(err)
	}
	env := converterEnvelope("vhd", ingest.MediaVideo, nil, "")
	env.SenderJID = ownerJID
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("dispatch = %v, want Failed", got)
	}
	if len(h.msgr.replies) != 1 {
		t.Fatalf("replies = %q, want exactly one outcome message", h.msgr.replies)
	}
	reply := h.msgr.replies[0]
	if strings.Contains(reply, "kredit") {
		t.Fatal("credit copy on exempt failure")
	}
	for _, want := range []string{personaOutageNote} {
		if !strings.Contains(reply, want) {
			t.Fatalf("owner reply = %q, want %q", reply, want)
		}
	}
	for _, banned := range []string{"command *vhd* gagal diproses", "credit sudah direfund", "direfund penuh", "dari 20", "refund belum berhasil", "provider", "HTTP", "detail disembunyikan"} {
		if strings.Contains(reply, banned) {
			t.Fatalf("owner Noop reply %q must not claim a refund (%q)", reply, banned)
		}
	}
	for _, leak := range []string{"fixture-key-LEAK", "sk-FIXTURE", "provider.invalid", "https://"} {
		if strings.Contains(reply, leak) {
			t.Fatalf("owner reply leaked %q: %q", leak, reply)
		}
	}
	var rows int
	if err := h.deps.DB.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("owner Noop wrote %d ledger rows, want 0", rows)
	}
	if len(mh.postBodies) != 1 || len(mh.media.videos) != 0 {
		t.Fatalf("provider posts=%d videos=%d, want one POST and no send (no auto retry)",
			len(mh.postBodies), len(mh.media.videos))
	}
}

func TestVideoEnhanceProviderFailurePaidStatus(t *testing.T) {
	h, mh, d := newVHDDispatchHarness(t, false)
	var logs bytes.Buffer
	d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	vhdFixtureFailureResponse(t, mh, http.StatusInternalServerError,
		`{"error":{"code":"upstream_unavailable","message":"decode failed key=fixture-key-LEAK url=https://provider.invalid/private?key=sk-FIXTURE","retryable":false,"outcome_unknown":true},"meta":{"request_id":"req-vhd"}}`)
	if _, err := h.deps.DB.GetOrCreateProfile(context.Background(), userJID, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := h.deps.DB.AddCredits(context.Background(), userJID, 100); err != nil {
		t.Fatal(err)
	}
	before, err := h.deps.DB.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatal(err)
	}
	env := converterEnvelope("vhd", ingest.MediaVideo, nil, "")
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("dispatch = %v, want Failed", got)
	}
	after, err := h.deps.DB.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatal(err)
	}
	if after.PeriodCreditUsed != before.PeriodCreditUsed {
		t.Fatalf("period usage %d -> %d, want full refund", before.PeriodCreditUsed, after.PeriodCreditUsed)
	}
	if after.Credits != before.Credits || after.CommandCount != before.CommandCount {
		t.Fatalf("profile credits/count %d/%d -> %d/%d, want unchanged",
			before.Credits, before.CommandCount, after.Credits, after.CommandCount)
	}
	var lCost, lRefunded int64
	var lStatus, lTrigger string
	if err := h.deps.DB.QueryRow(`SELECT command, cost, refunded, status FROM credit_transactions`).
		Scan(&lTrigger, &lCost, &lRefunded, &lStatus); err != nil {
		t.Fatalf("ledger: %v", err)
	}
	if lTrigger != "vhd" || lCost != 20 || lRefunded != 20 || lStatus != "refunded" {
		t.Fatalf("ledger = %s/%d/refunded=%d/%s, want vhd/20/20/refunded", lTrigger, lCost, lRefunded, lStatus)
	}
	if len(h.msgr.replies) != 1 {
		t.Fatalf("replies = %q, want exactly one outcome message", h.msgr.replies)
	}
	reply := h.msgr.replies[0]
	for _, want := range []string{personaOutageNote} {
		if !strings.Contains(reply, want) {
			t.Fatalf("paid reply = %q, want %q", reply, want)
		}
	}
	for _, banned := range []string{"command *vhd* gagal diproses", "kredit", "provider", "HTTP", "detail disembunyikan"} {
		if strings.Contains(reply, banned) {
			t.Fatalf("paid reply %q must not contain %q", reply, banned)
		}
	}
	for _, leak := range []string{"fixture-key-LEAK", "sk-FIXTURE", "provider.invalid", "https://"} {
		if strings.Contains(reply, leak) {
			t.Fatalf("paid reply leaked %q: %q", leak, reply)
		}
	}
	if len(mh.postBodies) != 1 || len(mh.media.videos) != 0 {
		t.Fatalf("provider posts=%d videos=%d, want one POST and no send (no auto retry)",
			len(mh.postBodies), len(mh.media.videos))
	}
	if !strings.Contains(logs.String(), "reason=media_failed") {
		t.Fatalf("failure log = %q, want media_failed reason", logs.String())
	}
	for _, leak := range []string{"fixture-key-LEAK", "sk-FIXTURE", "provider.invalid"} {
		if strings.Contains(logs.String(), leak) {
			t.Fatalf("failure log leaked %q: %q", leak, logs.String())
		}
	}
}

func TestVideoEnhanceProviderFailureNotes(t *testing.T) {
	boom := errors.New("connection reset by peer")
	wink := &relay.EnhanceFailure{
		Note: relay.HumanizeEnhanceError("wink tokens are exhausted"),
		Err:  errors.New("wink tokens are exhausted"),
	}
	streamCut := &relay.EnhanceFailure{
		Note: relay.HumanizeEnhanceError("stream ended without result"),
		Err:  errors.New("stream ended without result"),
	}
	cases := []struct {
		name      string
		status    int
		body      string
		postErr   error
		wantNote  string
		wantCause error
	}{
		{"unknown-secret", http.StatusInternalServerError, `{"error":{"code":"upstream_unavailable","message":"decode failed key=fixture-key-LEAK url=https://provider.invalid?key=sk-FIXTURE","retryable":false,"outcome_unknown":true}}`, nil, personaOutageNote, nil},
		{"wink", 0, "", wink, "kuota edit video", nil},
		{"cloudflare", 524, `{"status":524,"detail":"cloudflare 524 timeout"}`, nil, "kelamaan", nil},
		{"stream-cut", 0, "", streamCut, "putus di tengah jalan", nil},
		{"transport-cause", 0, "", boom, personaOutageNote, boom},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			if tc.postErr != nil {
				h.setRhinAPI(t, rhinAPIRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					if req.URL.Path == "/v1/ai/video-enhance" {
						return nil, tc.postErr
					}
					return h.routeRhinAPI(req), nil
				}))
			} else {
				vhdFixtureFailureResponse(t, h, tc.status, tc.body)
			}
			cc := h.cc("vhd", ingest.MediaVideo, "")
			err := h.m.videoEnhanceCmd()(context.Background(), cc)
			note := vhdFailureNote(t, err)
			if !strings.Contains(note.Note, tc.wantNote) || !note.ExplainNoop {
				t.Fatalf("note = %+v, want %q with ExplainNoop", note, tc.wantNote)
			}
			if strings.Contains(strings.ToLower(note.Note), "ganti api key") {
				t.Fatalf("note must not tell the user to replace the API key: %q", note.Note)
			}
			if tc.wantCause != nil && !errors.Is(err, tc.wantCause) {
				t.Fatalf("err = %v, want errors.Is the transport cause", err)
			}
			for _, leak := range []string{"fixture-key-LEAK", "sk-FIXTURE", "provider.invalid", "connection reset"} {
				if strings.Contains(note.Note, leak) {
					t.Fatalf("note leaked %q: %q", leak, note.Note)
				}
			}
			if !cc.MediaFailed() || len(h.media.videos) != 0 {
				t.Fatalf("failed=%v videos=%d, want media_failed and no send", cc.MediaFailed(), len(h.media.videos))
			}
		})
	}
}

func TestVideoEnhanceProviderTimeoutNote(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.m.videoEnhanceLimit = 10 * time.Millisecond
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/ai/video-enhance" {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		return h.routeRhinAPI(req), nil
	}))
	cc := h.cc("vhd", ingest.MediaVideo, "")
	err := h.m.videoEnhanceCmd()(context.Background(), cc)
	note := vhdFailureNote(t, err)
	if !strings.Contains(note.Note, "kelamaan") || !note.ExplainNoop {
		t.Fatalf("timeout note = %+v, want honest timeout note with ExplainNoop", note)
	}
	if !errors.Is(err, context.DeadlineExceeded) || !cc.MediaFailed() || len(h.media.videos) != 0 {
		t.Fatalf("timeout err=%v failed=%v videos=%d, want DeadlineExceeded, media_failed, no send",
			err, cc.MediaFailed(), len(h.media.videos))
	}
}

type countingReadCloser struct {
	r io.Reader
	n int
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}
func (c *countingReadCloser) Close() error { return nil }

func TestVideoEnhanceHTTPStatusIsSafeAndKnown524(t *testing.T) {
	const secretBody = `{"status":524,"detail":"secret-body fixture-key-LEAK https://provider.invalid/private?key=sk-FIXTURE"}`
	cases := []struct {
		name       string
		status     int
		body       string
		wantNote   string
		wantErrSub string
	}{
		{"cloudflare524", 524, secretBody, "kelamaan", "HTTP 524"},
		{"json-status-400", 400, secretBody, personaOutageNote, "HTTP 400"},
		{"other-status", 500, strings.Repeat("x", 5000), personaOutageNote, "HTTP 500"},
		{"redirect-not-success", 302, `{"status":"done","video":{"url":"https://cdn.termai.cc/out.mp4"}}`, personaOutageNote, "HTTP 302"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			calls := 0
			var body *countingReadCloser
			h.setRhinAPI(t, rhinAPIRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.Path != "/v1/ai/video-enhance" {
					t.Errorf("provider path = %q, want /v1/ai/video-enhance", req.URL.Path)
				}
				body = &countingReadCloser{r: strings.NewReader(tc.body)}
				return &http.Response{
					StatusCode: tc.status,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       body,
					Request:    req,
				}, nil
			}))
			cc := h.cc("vhd", ingest.MediaVideo, "")
			err := h.m.videoEnhanceCmd()(context.Background(), cc)
			note := vhdFailureNote(t, err)
			if !strings.Contains(note.Note, tc.wantNote) || !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("note=%q err=%q, want %q / %q", note.Note, err.Error(), tc.wantNote, tc.wantErrSub)
			}
			if body == nil {
				t.Fatal("provider response body was not captured")
			}
			// The shared client reads the error body once, bounded by the service
			// response cap, and never echoes it.
			if body.n <= 0 || body.n > len(tc.body) || int64(body.n) > media.MaxDownloadBytes {
				t.Fatalf("body read = %d bytes, want 1..%d bounded by the service cap", body.n, len(tc.body))
			}
			for _, leak := range []string{"secret-body", "fixture-key-LEAK", "sk-FIXTURE", "provider.invalid", "HTTP", "detail disembunyikan"} {
				if strings.Contains(note.Note, leak) {
					t.Fatalf("note leaked %q: %q", leak, note.Note)
				}
			}
			for _, leak := range []string{"secret-body", "fixture-key-LEAK", "sk-FIXTURE", "provider.invalid"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("error leaked %q: %q", leak, err.Error())
				}
			}
			if !cc.MediaFailed() || calls != 1 || len(h.media.videos) != 0 {
				t.Fatalf("failed=%v calls=%d videos=%d, want media_failed, one call, no send",
					cc.MediaFailed(), calls, len(h.media.videos))
			}
		})
	}
}

func TestVideoEnhanceResultStageFailuresAreSafe(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		contentType string
		body        []byte
		wantNote    string
	}{
		{
			name:        "result-not-video",
			status:      http.StatusOK,
			contentType: "video/mp4",
			body:        []byte("<html>not video secret sk-LEAK https://user:pass@cdn.example/out.mp4</html>"),
			wantNote:    "bukan video",
		},
		{
			name:        "invalid-service-response",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        []byte(`{"status":"done","video":{"url":"http://user:pass@cdn.example/out.mp4"},"secret":"sk-LEAK"}`),
			wantNote:    personaOutageNote,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			h.setRhinAPI(t, rhinAPIRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/v1/ai/video-enhance" {
					return rhinAPIBinaryResponse(req, tc.status, tc.contentType, tc.body), nil
				}
				return h.routeRhinAPI(req), nil
			}))
			cc := h.cc("vhd", ingest.MediaVideo, "")
			err := h.m.videoEnhanceCmd()(context.Background(), cc)
			note := vhdFailureNote(t, err)
			if !strings.Contains(note.Note, tc.wantNote) || !note.ExplainNoop {
				t.Fatalf("note = %+v, want %q with ExplainNoop", note, tc.wantNote)
			}
			for _, leak := range []string{"secret", "sk-LEAK", "user:pass", "https://", "cdn.example"} {
				if strings.Contains(note.Note, leak) || strings.Contains(err.Error(), leak) {
					t.Fatalf("stage error leaked %q: note=%q err=%q", leak, note.Note, err.Error())
				}
			}
			if !cc.MediaFailed() || len(h.media.videos) != 0 || len(h.postBodies) != 1 || h.gets != 0 {
				t.Fatalf("failed=%v videos=%d posts=%d gets=%d, want media_failed, no send, one POST, no legacy GET",
					cc.MediaFailed(), len(h.media.videos), len(h.postBodies), h.gets)
			}
		})
	}
}

func TestVideoEnhanceSizeErrorPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cause   error
		size    uint64
		cap     int64
		minimum bool
	}{
		{"post-minimum", fmt.Errorf("enhance stream exceeded limit: %w", media.AtLeast(513, 512)), 513, 512, true},
		{"result-exact", media.TooLarge(200000001, media.MaxDownloadBytes), 200000001, media.MaxDownloadBytes, false},
		{"result-minimum", media.AtLeast(200000001, media.MaxDownloadBytes), 200000001, media.MaxDownloadBytes, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := videoEnhancePostFailure(tc.cause)
			note := vhdFailureNote(t, err)
			if !errors.Is(err, tc.cause) || !note.ExplainNoop {
				t.Fatalf("output failure lost cause or outcome: %v", err)
			}
			var got *media.SizeError
			if !errors.As(err, &got) || got.Minimum != tc.minimum || got.Size != tc.size || got.Cap != tc.cap {
				t.Fatalf("result SizeError = %+v, want size=%d cap=%d Minimum=%v", got, tc.size, tc.cap, tc.minimum)
			}
			assertMediaSizeRecovery(t, note.Note, tc.size, "hasil videonya", "kegedean", "video yang lebih pendek", "kompres")
			if strings.Contains(note.Note, "video aslinya kegedean") {
				t.Fatalf("output failure blamed input size: %q", note.Note)
			}
			assertMediaSizeRecovery(t, got.Hint(), tc.size, "kegedean", "kompres")
		})
	}
}

func TestVideoEnhanceSendSizeKeepsOutputCause(t *testing.T) {
	h := newMediaToolsHarness(t)
	cause := media.TooLarge(100000001, media.MaxInlineVideoBytes)
	h.media.sendErr = cause
	cc := h.cc("vhd", ingest.MediaVideo, "")
	err := h.m.videoEnhanceCmd()(context.Background(), cc)
	note := vhdFailureNote(t, err)
	var size *media.SizeError
	if !errors.Is(err, cause) || !errors.As(err, &size) || size.Size != 100000001 || size.Cap != media.MaxInlineVideoBytes || size.Minimum || !cc.MediaFailed() {
		t.Fatalf("send size cause or outcome changed: %v", err)
	}
	assertMediaSizeRecovery(t, note.Note, size.Size, "hasil videonya", "kompres", "video yang lebih pendek")
	if len(h.postBodies) != 1 || len(h.media.videos) != 1 {
		t.Fatalf("posts=%d sends=%d, want one attempt each", len(h.postBodies), len(h.media.videos))
	}
}

func TestVideoEnhanceOutputSizeDispatcherKeepsRefundAndDedupe(t *testing.T) {
	h, mh, d := newVHDDispatchHarness(t, false)
	cause := media.AtLeast(200000001, media.MaxDownloadBytes)
	mh.setRhinAPI(t, rhinAPIRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, cause
	}))
	if _, err := h.deps.DB.GetOrCreateProfile(context.Background(), userJID, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := h.deps.DB.AddCredits(context.Background(), userJID, 100); err != nil {
		t.Fatal(err)
	}
	before, err := h.deps.DB.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatal(err)
	}
	env := converterEnvelope("vhd", ingest.MediaVideo, nil, "")
	env.MessageID = "vhd-output-size"
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("dispatch = %v, want real output failure", got)
	}
	after, err := h.deps.DB.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatal(err)
	}
	if after.Credits != before.Credits || after.PeriodCreditUsed != before.PeriodCreditUsed || after.CommandCount != before.CommandCount {
		t.Fatal("output size failure must refund without counting a command")
	}
	var count, cost, refunded int64
	var status string
	if err := h.deps.DB.QueryRow(`SELECT COUNT(*), cost, refunded, status FROM credit_transactions`).Scan(&count, &cost, &refunded, &status); err != nil {
		t.Fatal(err)
	}
	if count != 1 || cost != 20 || refunded != 20 || status != "refunded" {
		t.Fatalf("ledger = %d/%d/%d/%s, want 1/20/20/refunded", count, cost, refunded, status)
	}
	if len(h.msgr.replies) != 1 {
		t.Fatalf("replies = %q, want one output recovery", h.msgr.replies)
	}
	assertMediaSizeRecovery(t, h.msgr.replies[0], 200000001, "hasil videonya", "kompres", "video yang lebih pendek")
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want Duplicate", got)
	}
	if mh.downloads != 1 || len(mh.postBodies) != 1 || len(mh.media.videos) != 0 || len(h.msgr.replies) != 1 {
		t.Fatal("output failure must not replay provider work or send")
	}
	if err := h.deps.DB.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("redelivery ledger count = %d, err=%v", count, err)
	}
}

func TestMediaToolsAmbiguousPostRedeliveryIsDuplicateNoDoubleBilling(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmd  string
		kind ingest.MediaKind
		path string
		cost int64
	}{
		{"video", "vhd", ingest.MediaVideo, "/v1/ai/video-enhance", 20},
		{"audio", "transcribe", ingest.MediaAudio, "/v1/ai/audio", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, mh, d := newVHDDispatchHarness(t, false)
			mh.setRhinAPI(t, rhinAPIRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodPost && req.URL.Path == tc.path {
					return rhinAPIJSONResponse(req, http.StatusServiceUnavailable,
						`{"error":{"code":"upstream_unavailable","message":"SECRET","retryable":false,"outcome_unknown":true},"meta":{"request_id":"req-ambiguous"}}`), nil
				}
				return mh.routeRhinAPI(req), nil
			}))
			if _, err := h.deps.DB.GetOrCreateProfile(context.Background(), userJID, "fixture"); err != nil {
				t.Fatal(err)
			}
			if err := h.deps.DB.AddCredits(context.Background(), userJID, 100); err != nil {
				t.Fatal(err)
			}
			env := converterEnvelope(tc.cmd, tc.kind, nil, "")
			env.MessageID = "ambiguous-" + tc.cmd
			if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
				t.Fatalf("first dispatch = %v, want Failed", got)
			}
			if len(mh.postBodies) != 1 {
				t.Fatalf("provider POSTs=%d, want 1", len(mh.postBodies))
			}
			var rows int
			if err := h.deps.DB.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if rows != 1 {
				t.Fatalf("ledger rows=%d, want 1", rows)
			}
			var lCost, lRefunded int64
			var lStatus, lTrigger string
			if err := h.deps.DB.QueryRow(`SELECT command, cost, refunded, status FROM credit_transactions`).
				Scan(&lTrigger, &lCost, &lRefunded, &lStatus); err != nil {
				t.Fatalf("ledger: %v", err)
			}
			if lTrigger != tc.cmd || lCost != tc.cost || lRefunded != tc.cost || lStatus != "refunded" {
				t.Fatalf("ledger = %s/%d/refunded=%d/%s, want %s/%d/%d/refunded", lTrigger, lCost, lRefunded, lStatus, tc.cmd, tc.cost, tc.cost)
			}
			if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
				t.Fatalf("redelivery dispatch = %v, want Duplicate", got)
			}
			if len(mh.postBodies) != 1 || mh.downloads != 1 {
				t.Fatalf("redelivery replayed work: posts=%d downloads=%d, want 1/1", len(mh.postBodies), mh.downloads)
			}
			if err := h.deps.DB.QueryRow(`SELECT COUNT(*) FROM credit_transactions`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if rows != 1 {
				t.Fatalf("ledger rows after redelivery=%d, want 1 (no double billing)", rows)
			}
		})
	}
}

func TestVideoEnhanceSuccessThroughDispatcherSendsAndCommits(t *testing.T) {
	h, mh, d := newVHDDispatchHarness(t, false)
	if _, err := h.deps.DB.GetOrCreateProfile(context.Background(), userJID, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := h.deps.DB.AddCredits(context.Background(), userJID, 100); err != nil {
		t.Fatal(err)
	}
	env := converterEnvelope("vhd", ingest.MediaVideo, nil, "")
	if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	if len(mh.postBodies) != 1 {
		t.Fatalf("provider posts = %d, want 1", len(mh.postBodies))
	}
	if len(mh.media.videos) != 1 || !bytes.Equal(mh.media.videos[0], toolVideo()) {
		t.Fatalf("videos = %d, want one valid enhanced video sent", len(mh.media.videos))
	}
	prof, err := h.deps.DB.GetProfile(context.Background(), credits.CanonicalUserJID(userJID))
	if err != nil {
		t.Fatal(err)
	}
	// A new profile spends its daily allowance before purchased credits.
	if prof.Credits != 100 || prof.PeriodCreditUsed != 20 {
		t.Fatalf("credits=%d period usage=%d, want 100 and 20", prof.Credits, prof.PeriodCreditUsed)
	}
	var lCost, lRefunded int64
	var lStatus, lTrigger string
	if err := h.deps.DB.QueryRow(`SELECT command, cost, refunded, status FROM credit_transactions`).
		Scan(&lTrigger, &lCost, &lRefunded, &lStatus); err != nil {
		t.Fatalf("ledger: %v", err)
	}
	if lTrigger != "vhd" || lCost != 20 || lRefunded != 0 || lStatus != "committed" {
		t.Fatalf("ledger = %s/%d/refunded=%d/%s, want vhd/20/0/committed", lTrigger, lCost, lRefunded, lStatus)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("success emitted failure replies: %q", h.msgr.replies)
	}
}
