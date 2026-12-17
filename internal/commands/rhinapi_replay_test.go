// rhinapi_replay_test.go — real-Dispatcher redelivery regressions for
// generative/upload commands: once an actual service attempt starts, a same
// MessageID redelivery must be dropped as ResultDuplicate instead of replaying
// the generative call. The fake service/editor sit behind the real
// Dispatcher, Deduper, credits ledger and SQLite store.
package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func rhinAPIReplayErrorJSON(code string) string {
	return fmt.Sprintf(`{"error":{"code":%q,"retryable":true,"outcome_unknown":true}}`, code)
}

func TestRhinAPIReplayUploadAmbiguousRedeliveryNoSecondPOST(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	var posts int
	h.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		posts++
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tools/tourl" {
			t.Errorf("upload request = %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.ReadAll(r.Body)
		return rhinAPIJSONResponse(r, http.StatusServiceUnavailable, rhinAPIReplayErrorJSON("upstream_unavailable")), nil
	}))
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return []byte("replay-upload-bytes"), "image/png", nil
	}
	env := ingest.Envelope{
		MessageID: "replay-tourl-1", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".",
		Command: "tourl", Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"},
	}
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch = %v, want ResultFailed", got)
	}
	if posts != 1 {
		t.Fatalf("posts after first = %d, want 1", posts)
	}
	rowsAfterFirst := h.ledgerRows(t)
	repliesAfterFirst := h.msgr.replies.Load()
	if rowsAfterFirst != 1 {
		t.Fatalf("ledger rows after first = %d, want 1", rowsAfterFirst)
	}
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate", got)
	}
	if posts != 1 {
		t.Fatalf("redelivery replayed upload: posts = %d, want 1", posts)
	}
	if rows := h.ledgerRows(t); rows != rowsAfterFirst {
		t.Fatalf("ledger rows after redelivery = %d, want %d (no second reservation)", rows, rowsAfterFirst)
	}
	if n := h.msgr.replies.Load(); n != repliesAfterFirst {
		t.Fatalf("redelivery sent feedback: replies = %d, want %d", n, repliesAfterFirst)
	}
}

func TestRhinAPIReplayUploadTimeoutRedeliveryNoSecondPOST(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	var posts int
	h.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		posts++
		return nil, errors.New("transport timeout")
	}))
	h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return []byte("timeout-upload-bytes"), "image/png", nil
	}
	env := ingest.Envelope{
		MessageID: "replay-tourl-timeout", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".",
		Command: "tourl", Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"},
	}
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch = %v, want ResultFailed", got)
	}
	if posts != 1 {
		t.Fatalf("posts after first = %d, want 1", posts)
	}
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate", got)
	}
	if posts != 1 {
		t.Fatalf("redelivery replayed upload: posts = %d, want 1", posts)
	}
}

func TestRhinAPIReplayVoice503RedeliveryNoSecondSynthesis(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 1000)
	var posts int
	h.deps.RhinAPI = newVoiceRhinAPIClient(t, func(r *http.Request) (*http.Response, error) {
		posts++
		if r.URL.Path != "/v1/ai/tts" {
			t.Errorf("tts path = %s", r.URL.Path)
		}
		return voiceJSONResponse(r, http.StatusServiceUnavailable, rhinAPIReplayErrorJSON("upstream_unavailable")), nil
	})
	env := ingest.Envelope{
		MessageID: "replay-voice-1", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".",
		Command: "voice", RawArgs: "bella halo dunia", Args: strings.Fields("bella halo dunia"),
	}
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch = %v, want ResultFailed", got)
	}
	if posts != 1 {
		t.Fatalf("synthesis calls after first = %d, want 1", posts)
	}
	rowsAfterFirst := h.ledgerRows(t)
	if rowsAfterFirst != 1 {
		t.Fatalf("ledger rows after first = %d, want 1", rowsAfterFirst)
	}
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate", got)
	}
	if posts != 1 {
		t.Fatalf("redelivery replayed synthesis: calls = %d, want 1", posts)
	}
	if rows := h.ledgerRows(t); rows != rowsAfterFirst {
		t.Fatalf("ledger rows after redelivery = %d, want %d (no second reservation)", rows, rowsAfterFirst)
	}
}

func TestRhinAPIReplayImageAmbiguousRedeliveryNoSecondGeneration(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 1000)
	editor := &recordingEditor{err: errors.New("ambiguous provider failure")}
	h.deps.ImageEditP = editor
	env := ingest.Envelope{
		MessageID: "replay-image-1", ChatJID: userJID, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, Prefix: ".",
		Command: "txt2img", RawArgs: "kucing oren lucu", Args: strings.Fields("kucing oren lucu"),
	}
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch = %v, want ResultFailed", got)
	}
	if editor.called != 1 {
		t.Fatalf("editor calls after first = %d, want 1", editor.called)
	}
	rowsAfterFirst := h.ledgerRows(t)
	if rowsAfterFirst != 1 {
		t.Fatalf("ledger rows after first = %d, want 1", rowsAfterFirst)
	}
	repliesAfterFirst := h.msgr.replies.Load()
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate", got)
	}
	if editor.called != 1 {
		t.Fatalf("redelivery replayed generation: calls = %d, want 1", editor.called)
	}
	if rows := h.ledgerRows(t); rows != rowsAfterFirst {
		t.Fatalf("ledger rows after redelivery = %d, want %d (no second reservation)", rows, rowsAfterFirst)
	}
	if n := h.msgr.replies.Load(); n != repliesAfterFirst {
		t.Fatalf("redelivery sent feedback: replies = %d, want %d", n, repliesAfterFirst)
	}
}

// Voice aliases are billed through the dispatcher's elevenlabs branch.
