// vhd_failure_test.go — .vhd provider-failure regressions through the real
// handler and dispatcher: safe FailureNote reason, explicit Noop status, paid
// ledger truth, typed relay failures, timeout, SizeError precedence, privacy,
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
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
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

func vhdFixtureFailureResponse(t *testing.T, mh *mediaToolsHarness, body string) {
	t.Helper()
	mh.m.postDo = func(req *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(req.Body)
		mh.postBodies = append(mh.postBodies, b)
		return jsonResponse(200, body), nil
	}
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

const vhdNoopStatus = "credit lu ga dipotong, jadi ga perlu refund."

func TestVideoEnhanceProviderFailureOwnerNoopStatus(t *testing.T) {
	h, mh, d := newVHDDispatchHarness(t, true)
	vhdFixtureFailureResponse(t, mh,
		`{"status":"failed","msg":"decode failed key=fixture-key-LEAK url=https://provider.invalid/private?key=sk-FIXTURE"}`+"\n")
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
	for _, want := range []string{"provider gagal memproses video", "detail disembunyikan", vhdNoopStatus} {
		if !strings.Contains(reply, want) {
			t.Fatalf("owner reply = %q, want %q", reply, want)
		}
	}
	for _, banned := range []string{"command *vhd* gagal diproses", "credit sudah direfund", "direfund penuh", "dari 20", "refund belum berhasil"} {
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
	vhdFixtureFailureResponse(t, mh,
		`{"status":"failed","msg":"decode failed key=fixture-key-LEAK url=https://provider.invalid/private?key=sk-FIXTURE"}`+"\n")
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
	for _, want := range []string{"provider gagal memproses video", "credit sudah direfund penuh (20 dari 20)."} {
		if !strings.Contains(reply, want) {
			t.Fatalf("paid reply = %q, want %q", reply, want)
		}
	}
	for _, banned := range []string{"command *vhd* gagal diproses", "credit lu ga dipotong"} {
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
	cases := []struct {
		name      string
		body      string
		postErr   error
		wantNote  string
		wantCause error
	}{
		{"unknown-secret", `{"status":"failed","msg":"decode failed key=fixture-key-LEAK url=https://provider.invalid?key=sk-FIXTURE"}` + "\n", nil, "detail disembunyikan", nil},
		{"wink", `{"status":"failed","msg":"wink tokens are exhausted"}` + "\n", nil, "Wink token abis", nil},
		{"cloudflare", `{"status":"failed","msg":"cloudflare 524 timeout"}` + "\n", nil, "Cloudflare", nil},
		{"stream-cut", `{"status":"processing","progress":10}` + "\n", nil, "putus koneksi", nil},
		{"transport-cause", "", boom, "detail disembunyikan", boom},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			if tc.postErr != nil {
				h.m.postDo = func(*http.Request) (*http.Response, error) { return nil, tc.postErr }
			} else {
				vhdFixtureFailureResponse(t, h, tc.body)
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
	h.m.postDo = func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	cc := h.cc("vhd", ingest.MediaVideo, "")
	err := h.m.videoEnhanceCmd()(context.Background(), cc)
	note := vhdFailureNote(t, err)
	if !strings.Contains(note.Note, "batas waktu") || !note.ExplainNoop {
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
		name         string
		status       int
		body         string
		wantNote     string
		wantErrSub   string
		wantMaxBytes int
	}{
		{"cloudflare524", 524, secretBody, "Cloudflare", "HTTP 524", 0},
		{"json-status-524", 400, secretBody, "Cloudflare", "HTTP 400", 2000},
		{"other-status", 500, strings.Repeat("x", 5000), "HTTP 500", "HTTP 500", 2000},
		{"redirect-not-success", 302, `{"status":"done","video":{"url":"https://cdn.termai.cc/out.mp4"}}`, "HTTP 302", "HTTP 302", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			h.m.postDo = nil
			calls := 0
			var body *countingReadCloser
			h.m.deps.ProviderHTTPClient = &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				body = &countingReadCloser{r: strings.NewReader(tc.body)}
				return &http.Response{
					StatusCode: tc.status,
					Header:     make(http.Header),
					Body:       body,
					Request:    req,
				}, nil
			})}
			cc := h.cc("vhd", ingest.MediaVideo, "")
			err := h.m.videoEnhanceCmd()(context.Background(), cc)
			note := vhdFailureNote(t, err)
			if !strings.Contains(note.Note, tc.wantNote) || !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("note=%q err=%q, want %q / %q", note.Note, err.Error(), tc.wantNote, tc.wantErrSub)
			}
			if body == nil {
				t.Fatal("provider response body was not captured")
			}
			if body.n > tc.wantMaxBytes {
				t.Fatalf("body read = %d bytes, want <= %d", body.n, tc.wantMaxBytes)
			}
			for _, leak := range []string{"secret-body", "fixture-key-LEAK", "sk-FIXTURE", "provider.invalid"} {
				if strings.Contains(note.Note, leak) || strings.Contains(err.Error(), leak) {
					t.Fatalf("error leaked %q: note=%q err=%q", leak, note.Note, err.Error())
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
		name     string
		postBody string
		fetch    func(rawURL string) ([]byte, error)
		wantNote string
	}{
		{
			name:     "invalid-result-url",
			postBody: `{"status":"done","video":{"url":"http://user:pass@cdn.example/out.mp4"}}`,
			fetch:    func(string) ([]byte, error) { return toolVideo(), nil },
			wantNote: "URL video yang tidak valid",
		},
		{
			name:     "result-download",
			postBody: `{"status":"done","video":{"url":"https://cdn.termai.cc/out.mp4"}}`,
			fetch: func(string) ([]byte, error) {
				return nil, &url.Error{Op: "Get", URL: "https://secret.example/key=sk-LEAK", Err: errors.New("dial failed")}
			},
			wantNote: "gagal diunduh",
		},
		{
			name:     "result-not-video",
			postBody: `{"status":"done","video":{"url":"https://cdn.termai.cc/out.mp4"}}`,
			fetch:    func(string) ([]byte, error) { return []byte("<html>not video secret</html>"), nil },
			wantNote: "bukan video",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			vhdFixtureFailureResponse(t, h, tc.postBody)
			h.m.u.ud.fetchGet = func(_ context.Context, rawURL string, _ int64, _ *regexp.Regexp) ([]byte, error) {
				return tc.fetch(rawURL)
			}
			cc := h.cc("vhd", ingest.MediaVideo, "")
			err := h.m.videoEnhanceCmd()(context.Background(), cc)
			note := vhdFailureNote(t, err)
			if !strings.Contains(note.Note, tc.wantNote) || !note.ExplainNoop {
				t.Fatalf("note = %+v, want %q with ExplainNoop", note, tc.wantNote)
			}
			for _, leak := range []string{"secret", "sk-LEAK", "user:pass", "https://"} {
				if strings.Contains(note.Note, leak) || strings.Contains(err.Error(), leak) {
					t.Fatalf("stage error leaked %q: note=%q err=%q", leak, note.Note, err.Error())
				}
			}
			if !cc.MediaFailed() || len(h.media.videos) != 0 || len(h.postBodies) != 1 {
				t.Fatalf("failed=%v videos=%d posts=%d, want media_failed, no send, one POST",
					cc.MediaFailed(), len(h.media.videos), len(h.postBodies))
			}
		})
	}
}

func TestVideoEnhanceSizeErrorPrecedence(t *testing.T) {
	postErr := videoEnhancePostFailure(fmt.Errorf("enhance stream exceeded limit: %w", media.AtLeast(513, 512)))
	requireNotUsage(t, postErr)
	var note *dispatch.FailureNote
	if errors.As(postErr, &note) {
		t.Fatalf("post SizeError must stay plain, got FailureNote %+v", note)
	}
	var size *media.SizeError
	if !errors.As(postErr, &size) || !size.Minimum || size.Size != 513 || size.Cap != 512 {
		t.Fatalf("post SizeError = %+v, want minimum 513 over 512", size)
	}
	if hint := size.Hint(); !strings.Contains(hint, "setidaknya") || !strings.Contains(hint, "513") || !strings.Contains(hint, "512") {
		t.Fatalf("post size hint = %q", hint)
	}

	for _, tc := range []struct {
		name    string
		err     error
		minimum bool
		want    []string
		ban     string
	}{
		{"result-exact", media.TooLarge(200000001, media.MaxDownloadBytes), false, []string{"200000001", "200 MB"}, "setidaknya"},
		{"result-minimum", media.AtLeast(200000001, media.MaxDownloadBytes), true, []string{"setidaknya", "200000001", "200 MB"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMediaToolsHarness(t)
			h.m.u.ud.fetchGet = func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
				return nil, tc.err
			}
			cc := h.cc("vhd", ingest.MediaVideo, "")
			err := h.m.videoEnhanceCmd()(context.Background(), cc)
			requireNotUsage(t, err)
			var resultNote *dispatch.FailureNote
			if errors.As(err, &resultNote) {
				t.Fatalf("result SizeError must stay plain, got FailureNote %+v", resultNote)
			}
			var got *media.SizeError
			if !errors.As(err, &got) || got.Minimum != tc.minimum {
				t.Fatalf("result SizeError = %+v, want Minimum=%v", got, tc.minimum)
			}
			hint := got.Hint()
			for _, want := range tc.want {
				if !strings.Contains(hint, want) {
					t.Fatalf("result size hint = %q, want %q", hint, want)
				}
			}
			if tc.ban != "" && strings.Contains(hint, tc.ban) {
				t.Fatalf("result size hint = %q, must not contain %q", hint, tc.ban)
			}
			if !cc.MediaFailed() || len(h.media.videos) != 0 {
				t.Fatalf("failed=%v videos=%d, want media_failed and no send", cc.MediaFailed(), len(h.media.videos))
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
