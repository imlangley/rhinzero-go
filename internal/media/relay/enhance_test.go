// enhance_test.go — offline parser/bounder proofs for the v1 video-enhance
// NDJSON/SSE stream: exact event split, url pick order, failure classification,
// humanized errors, byte bound, and cancel/EOF truthfulness. No network, no
// ffmpeg.
package relay

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestParseEnhanceStreamChunkSplitsLines(t *testing.T) {
	// Complete line followed by an incomplete trailing fragment: one event,
	// fragment returned as the carry for the next chunk.
	events, rest := ParseEnhanceStreamChunk("{\"status\":\"processing\"}\n{\"stat", "")
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if rest != `{"stat` {
		t.Fatalf("rest = %q", rest)
	}
	// The carry glued to the next chunk plus its newline completes it.
	events, rest = ParseEnhanceStreamChunk("us\":\"done\"}\n", rest)
	if len(events) != 1 || rest != "" {
		t.Fatalf("completed events = %d rest=%q", len(events), rest)
	}
	// SSE data: prefix and comments.
	events, _ = ParseEnhanceStreamChunk(": keepalive\ndata: {\"url\":\"https://a/b.mp4\"}\n\n", "")
	if len(events) != 1 || PickEnhanceVideoURL(events[0]) != "https://a/b.mp4" {
		t.Fatalf("sse events = %v", events)
	}
	// [DONE] sentinel dropped, non-JSON noise dropped.
	events, _ = ParseEnhanceStreamChunk("[DONE]\nnot-json\n", "")
	if len(events) != 0 {
		t.Fatalf("noise events = %v", events)
	}
}

func TestPickEnhanceVideoURLCandidateOrder(t *testing.T) {
	if got := PickEnhanceVideoURL(map[string]any{"video": map[string]any{"url": "https://1/v.mp4"}}); got != "https://1/v.mp4" {
		t.Fatalf("video.url = %q", got)
	}
	if got := PickEnhanceVideoURL(map[string]any{"data": map[string]any{"video": map[string]any{"url": "https://2/v.mp4"}}}); got != "https://2/v.mp4" {
		t.Fatalf("data.video.url = %q", got)
	}
	if got := PickEnhanceVideoURL(map[string]any{"output": map[string]any{"url": "https://3/v.mp4"}}); got != "https://3/v.mp4" {
		t.Fatalf("output.url = %q", got)
	}
	if got := PickEnhanceVideoURL(map[string]any{"url": "javascript:alert(1)"}); got != "" {
		t.Fatalf("non-http url must be refused, got %q", got)
	}
	if got := PickEnhanceVideoURL(map[string]any{}); got != "" {
		t.Fatalf("empty = %q", got)
	}
}

func TestEnhanceFailureClassification(t *testing.T) {
	failures := []map[string]any{
		{"status": "failed"},
		{"task_status": "error"},
		{"ok": false},
		{"success": false},
		{"status": float64(500)},
		{"cloudflare_error": true},
		{"msg": "wink tokens exhausted, quota habis"},
		{"error": "unauthorized: invalid key denied"},
	}
	for i, ev := range failures {
		if !IsEnhanceFailure(ev) {
			t.Errorf("case %d: want failure, got none: %v", i, ev)
		}
	}
	ok := []map[string]any{
		{"status": "processing", "progress": float64(40)},
		{"status": "done", "url": "https://x/v.mp4"},
		{"msg": "just a progress note"},
	}
	for i, ev := range ok {
		if IsEnhanceFailure(ev) {
			t.Errorf("case %d: wrongly classified failure: %v", i, ev)
		}
	}
}

func TestEnhanceCompleteClassification(t *testing.T) {
	for _, ev := range []map[string]any{
		{"status": "completed"},
		{"task_status": "done"},
		{"url": "https://x/v.mp4"},
	} {
		if !IsEnhanceComplete(ev) {
			t.Errorf("want complete: %v", ev)
		}
	}
	if IsEnhanceComplete(map[string]any{"status": "processing"}) {
		t.Error("processing must not read complete")
	}
}

func TestHumanizeEnhanceError(t *testing.T) {
	if got := HumanizeEnhanceError("Wink token are exhausted: add new meitu/wink"); !strings.Contains(got, "kuota layanan edit video") {
		t.Fatalf("wink humanize = %q", got)
	}
	if got := HumanizeEnhanceError("cloudflare 524 timeout"); !strings.Contains(got, "layanan edit video timeout") {
		t.Fatalf("524 humanize = %q", got)
	}
	if got := HumanizeEnhanceError("something else"); strings.Contains(got, "something else") || !strings.Contains(got, "detail disembunyikan") {
		t.Fatalf("unknown must be a safe generic label, got %q", got)
	}
	// An unknown failure carries only the safe generic label.
	leak := "ea4ff-key-SECRET private prompt"
	if got := HumanizeEnhanceError(leak); strings.Contains(got, "SECRET") || strings.Contains(got, "ea4ff-key") {
		t.Fatalf("humanize leaked provider body: %q", got)
	}
	if got := HumanizeEnhanceError("wink tokens are exhausted"); strings.Contains(strings.ToLower(got), "ganti api key") {
		t.Fatalf("wink note must not tell the user to replace the API key: %q", got)
	}
	for _, raw := range []string{
		"Wink token are exhausted: add new meitu/wink",
		"cloudflare 524 timeout",
		"stream putus",
		"something else",
	} {
		got := strings.ToLower(HumanizeEnhanceError(raw))
		for _, banned := range []string{"provider", "termai", "meitu", "wink", "cloudflare"} {
			if strings.Contains(got, banned) {
				t.Fatalf("humanize(%q) leaked %q: %q", raw, banned, got)
			}
		}
	}
}

// TestEnhanceFailureIsTypedSafe proves terminal provider failures carry a
// whitelisted Note via a typed error (including status-only 524 and stream cut)
// while Error() preserves the safe cause and never echoes provider text.
func TestEnhanceFailureIsTypedSafe(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantNote   string
		wantErrSub string
	}{
		{"status-524", `{"status":524}` + "\n", "layanan edit video timeout", "layanan edit video timeout"},
		{"unknown-secret", `{"status":"failed","msg":"secret-key https://provider.invalid"}` + "\n", "detail disembunyikan", "detail disembunyikan"},
		{"stream-cut", `{"status":"processing","progress":10}` + "\n", "putus koneksi", "without result"},
		{"completed-no-url", `{"status":"done"}` + "\n", "detail disembunyikan", "without video url"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ScanEnhanceStream(context.Background(), strings.NewReader(tc.body), 1<<20)
			var ef *EnhanceFailure
			if !errors.As(err, &ef) {
				t.Fatalf("err = %v, want typed *EnhanceFailure", err)
			}
			if !strings.Contains(ef.Note, tc.wantNote) {
				t.Fatalf("note = %q, want %q", ef.Note, tc.wantNote)
			}
			if !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("err.Error = %q, want %q", err.Error(), tc.wantErrSub)
			}
			for _, leak := range []string{"secret-key", "provider.invalid"} {
				if strings.Contains(ef.Note, leak) || strings.Contains(err.Error(), leak) {
					t.Fatalf("typed failure leaked %q: note=%q err=%q", leak, ef.Note, err.Error())
				}
			}
		})
	}
}

func TestScanEnhanceStreamSuccess(t *testing.T) {
	body := strings.NewReader(`{"status":"preparing","progress":0}
{"status":"enhancing","progress":50}
{"status":"completed","video":{"url":"https://cdn.termai.cc/out.mp4"}}
`)
	u, err := ScanEnhanceStream(context.Background(), body, 1<<20)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if u != "https://cdn.termai.cc/out.mp4" {
		t.Fatalf("url = %q", u)
	}
}

func TestScanEnhanceStreamWholeBodyJSONNoNewlines(t *testing.T) {
	u, err := ScanEnhanceStream(context.Background(), strings.NewReader(`{"url":"https://c/v.mp4","status":"done"}`), 1<<20)
	if err != nil || u != "https://c/v.mp4" {
		t.Fatalf("whole-body json = (%q,%v)", u, err)
	}
}

func TestScanEnhanceStreamFailureEventWins(t *testing.T) {
	_, err := ScanEnhanceStream(context.Background(), strings.NewReader("{\"status\":\"failed\",\"msg\":\"wink tokens are exhausted\"}\n"), 1<<20)
	if err == nil || !strings.Contains(err.Error(), "kuota layanan edit video") {
		t.Fatalf("err = %v, want humanized wink failure", err)
	}
}

func TestScanEnhanceStreamByteBoundIsAnError(t *testing.T) {
	big := strings.Repeat(`{"status":"processing","progress":1}`+"\n", 100)
	_, err := ScanEnhanceStream(context.Background(), strings.NewReader(big), 512)
	if err == nil || !strings.Contains(err.Error(), "exceeded") || !strings.Contains(err.Error(), "513") || !strings.Contains(err.Error(), "512") {
		t.Fatalf("err = %v, want byte-bound error", err)
	}
}

func TestScanEnhanceStreamCanceledBeforeRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	slow := &neverReader{}
	if _, err := ScanEnhanceStream(ctx, slow, 1<<20); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

type neverReader struct{}

func (neverReader) Read([]byte) (int, error) { return 0, io.ErrNoProgress }

// cancelOnRead wraps a reader so the first Read cancels ctx, simulating a job
// whose result arrived only after the caller's deadline passed. The terminal
// result must NOT be returned as success.
type cancelOnRead struct {
	r      io.Reader
	cancel context.CancelFunc
	did    bool
}

func (c *cancelOnRead) Read(p []byte) (int, error) {
	if !c.did {
		c.did = true
		c.cancel()
	}
	return c.r.Read(p)
}

func TestScanEnhanceStreamCanceledDuringReadIsHonored(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := &cancelOnRead{r: strings.NewReader(`{"status":"done","url":"https://c/v.mp4"}`), cancel: cancel}
	if _, err := ScanEnhanceStream(ctx, r, 1<<20); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled (result must not win after cancel)", err)
	}
}

func TestScanEnhanceStreamEOFWithoutResult(t *testing.T) {
	_, err := ScanEnhanceStream(context.Background(), strings.NewReader(""), 1<<20)
	if err == nil || !strings.Contains(err.Error(), "without result") {
		t.Fatalf("err = %v, want honest no-result error", err)
	}
}
