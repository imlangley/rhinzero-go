package commands

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

// threadsAPICall records the single RhinAPI request and media-fetch count so a
// test can prove one call, the canonical platform/url query, and no local CLI.
type threadsAPICall struct {
	api   atomic.Int32
	media atomic.Int32
	mu    sync.Mutex
	path  string
	query url.Values
	auth  string
}

// withThreadsAPI wires the shared RhinAPI client for download.social with a
// synthetic canonical body and media bytes, and overrides the API seam so the
// real download.APIClient materializes the body's items from the map.
func withThreadsAPI(t *testing.T, deps *Deps, body []byte, mediaByURL map[string][]byte) *threadsAPICall {
	t.Helper()
	call := &threadsAPICall{}
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		call.api.Add(1)
		call.mu.Lock()
		call.path, call.query, call.auth = r.URL.Path, r.URL.Query(), r.Header.Get("Authorization")
		call.mu.Unlock()
		return rhinAPIJSONResponse(r, http.StatusOK, string(body)), nil
	}))
	prev := newDownloadAPI
	newDownloadAPI = func(client *rhinapi.Client) downloadAPIResolver {
		return &download.APIClient{
			RhinAPI: client,
			Fetch: func(_ context.Context, raw string, _ int64) ([]byte, error) {
				call.media.Add(1)
				data, ok := mediaByURL[raw]
				if !ok {
					return nil, download.ErrAPINoMedia
				}
				return data, nil
			},
			LookupIP: func(context.Context, string) ([]net.IP, error) {
				return []net.IP{net.ParseIP("93.184.216.34")}, nil
			},
		}
	}
	t.Cleanup(func() { newDownloadAPI = prev })
	return call
}

func threadsItem(kind, format, rawURL string) map[string]any {
	return map[string]any{"type": kind, "format": format, "url": rawURL}
}

func threadsBody(t *testing.T, medias ...map[string]any) []byte {
	t.Helper()
	items := make([]any, len(medias))
	for i, m := range medias {
		items[i] = m
	}
	return canonicalDownloadJSON(t, map[string]any{
		"platform": "threads",
		"title":    "Threads Post",
		"medias":   items,
	})
}

var threadsTestMP4 = []byte("\x00\x00\x00\x18ftypmp42isommp42")

// TestRhinAPIThreadsAPIOnlyNoLocalCLI proves a Threads URL reaches the single
// RhinAPI download.social resolve with platform=threads and never spawns a
// local CLI, whose "success" could otherwise mask the real backend.
func TestRhinAPIThreadsAPIOnlyNoLocalCLI(t *testing.T) {
	exec := &engineExec{}
	media := &fakeMedia{}
	d := engineDeps(t, exec, nil, media, nil)
	const raw = "https://www.threads.net/@user/post/abc"
	call := withThreadsAPI(t, d,
		threadsBody(t, threadsItem("video", "mp4", "https://cdn.example/v.mp4")),
		map[string][]byte{"https://cdn.example/v.mp4": threadsTestMP4})

	if err := d.downloadAndSend(context.Background(), "chat", "m1", raw, planVideo); err != nil {
		t.Fatal(err)
	}
	if got := call.api.Load(); got != 1 {
		t.Fatalf("RhinAPI calls = %d, want 1", got)
	}
	if got := call.media.Load(); got != 1 {
		t.Fatalf("media fetches = %d, want 1", got)
	}
	if n := len(exec.snapshot()); n != 0 {
		t.Fatalf("local CLI calls = %d, want 0 (API-only)", n)
	}
	call.mu.Lock()
	path, query, auth := call.path, call.query, call.auth
	call.mu.Unlock()
	if path != "/v1/download/social" || query.Get("platform") != "threads" || query.Get("url") != raw {
		t.Fatalf("API request path=%q query=%v, want /v1/download/social platform=threads url=raw", path, query)
	}
	if query.Has("format") || query.Has("key") {
		t.Fatalf("unexpected query params: %v", query)
	}
	if auth == "" {
		t.Fatal("RhinAPI request missing Authorization header")
	}
	if len(media.videos) != 1 || len(media.images) != 0 || len(media.audios) != 0 {
		t.Fatalf("sends images=%d videos=%d audios=%d, want one video", len(media.images), len(media.videos), len(media.audios))
	}
}

// TestRhinAPIThreadsMixedFeed proves a mixed image/video carousel resolves once
// and delivers every item through the shared gallery path without a local CLI.
func TestRhinAPIThreadsMixedFeed(t *testing.T) {
	jpeg := apiJPEGBytes(t)
	exec := &engineExec{}
	media := &fakeMedia{}
	d := engineDeps(t, exec, nil, media, nil)
	const raw = "https://threads.com/@user/post/abc"
	call := withThreadsAPI(t, d,
		threadsBody(t,
			threadsItem("image", "jpg", "https://cdn.example/a.jpg"),
			threadsItem("video", "mp4", "https://cdn.example/b.mp4"),
			threadsItem("image", "jpg", "https://cdn.example/c.jpg"),
		),
		map[string][]byte{
			"https://cdn.example/a.jpg": jpeg,
			"https://cdn.example/b.mp4": threadsTestMP4,
			"https://cdn.example/c.jpg": jpeg,
		})

	if err := d.downloadAndSend(context.Background(), "chat", "m1", raw, planVideo); err != nil {
		t.Fatal(err)
	}
	if call.api.Load() != 1 || len(exec.snapshot()) != 0 {
		t.Fatalf("API calls=%d local calls=%d, want 1/0", call.api.Load(), len(exec.snapshot()))
	}
	if len(media.images) != 2 || len(media.videos) != 1 || len(media.audios) != 0 {
		t.Fatalf("sends images=%d videos=%d audios=%d, want 2/1/0", len(media.images), len(media.videos), len(media.audios))
	}
}

// TestRhinAPIThreadsLookalikeHostsFailClosed proves only threads.net/threads.com
// and their subdomains classify as Threads; lookalikes fail closed before any
// fetch, CLI call, or send.
func TestRhinAPIThreadsLookalikeHostsFailClosed(t *testing.T) {
	for _, raw := range []string{
		"https://threads.net.evil.example/@a/post/x",
		"https://threads.com.evil.example/@a/post/x",
		"https://notthreads.net/@a/post/x",
		"https://threads.net@evil.example/@a/post/x",
	} {
		t.Run(raw, func(t *testing.T) {
			exec := &engineExec{}
			media := &fakeMedia{}
			d := engineDeps(t, exec, nil, media, nil)
			call := withThreadsAPI(t, d, threadsBody(t), map[string][]byte{})
			err := d.downloadAndSend(context.Background(), "chat", "m1", raw, planVideo)
			if !errors.Is(err, download.ErrNoResolver) {
				t.Fatalf("err = %v, want ErrNoResolver", err)
			}
			if call.api.Load() != 0 || len(exec.snapshot()) != 0 ||
				len(media.images)+len(media.videos)+len(media.audios) != 0 {
				t.Fatalf("lookalike reached work: api=%d local=%d media=%d",
					call.api.Load(), len(exec.snapshot()), len(media.images)+len(media.videos)+len(media.audios))
			}
		})
	}
}

// TestRhinAPIThreadsUnconfiguredUsage proves a missing shared RhinAPI client is
// a served usage outcome (full refund, no charge, no replayable failure) rather
// than an operational error.
func TestRhinAPIThreadsUnconfiguredUsage(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	h.deps.RhinAPI = nil
	env := extraRedeliveryEnvelope("threads-unconfigured-1", "threadsdl", "https://www.threads.net/@a/post/x")
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want ResultOK (usage is a served outcome)", got)
	}
	if got := h.balance(t); got != 100 {
		t.Fatalf("balance = %d, want 100 (full refund)", got)
	}
	if got := h.commandCount(t); got != 0 {
		t.Fatalf("command count = %d, want 0 (usage is not counted)", got)
	}
	if rows := h.ledgerRows(t); rows != 1 {
		t.Fatalf("ledger rows = %d, want 1 (usage refund)", rows)
	}
}

// TestRhinAPIThreadsChargeAndOwnerBypass proves the canonical Threads route
// charges 3 on the real ledger and that an owner bypass charges nothing, with
// the shared media path exercised for both.
func TestRhinAPIThreadsChargeAndOwnerBypass(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	jpeg := apiJPEGBytes(t)
	body := threadsBody(t, threadsItem("image", "jpg", "https://cdn.example/i.jpg"))
	withThreadsAPI(t, h.deps, body, map[string][]byte{"https://cdn.example/i.jpg": jpeg})

	env := extraRedeliveryEnvelope("threads-charge-1", "threadsdl", "https://www.threads.net/@a/post/x")
	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want ResultOK", got)
	}
	var txCost int64
	var txStatus string
	if err := h.db.QueryRow(`SELECT cost, status FROM credit_transactions LIMIT 1`).Scan(&txCost, &txStatus); err != nil {
		t.Fatalf("charge ledger: %v", err)
	}
	if txCost != 3 || txStatus != "committed" {
		t.Fatalf("charge ledger = cost:%d status:%s, want cost:3 status:committed", txCost, txStatus)
	}
	if rows := h.ledgerRows(t); rows != 1 {
		t.Fatalf("ledger rows = %d, want 1", rows)
	}
	balanceAfterMember := h.balance(t)

	h.d.Owner = func(string, string) bool { return true }
	ownerEnv := extraRedeliveryEnvelope("threads-owner-1", "threadsdl", "https://www.threads.net/@a/post/x")
	if got := h.d.Dispatch(context.Background(), ownerEnv, time.Now()); got != dispatch.ResultOK {
		t.Fatalf("owner dispatch = %v, want ResultOK", got)
	}
	if got := h.balance(t); got != balanceAfterMember {
		t.Fatalf("owner balance = %d, want unchanged %d (owner bypass)", got, balanceAfterMember)
	}
}

// threadsMedia mirrors the live adapter's markSendBoundary: an ambiguous send
// journals no-retry before returning so a redelivery cannot replay work.
type threadsMedia struct {
	*countingMedia
	mu    sync.Mutex
	sends int
	err   error
}

func (m *threadsMedia) SendImage(ctx context.Context, _, _, _ string, _ []byte) error {
	m.mu.Lock()
	m.sends++
	m.mu.Unlock()
	if m.err != nil {
		dispatch.MarkNoRetry(ctx)
		return m.err
	}
	dispatch.RecordEffect(ctx)
	return nil
}

func (m *threadsMedia) sendCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sends
}

// TestRhinAPIThreadsAmbiguousSendRedeliveryNoRetry proves the same MessageID
// redelivery is ResultDuplicate with no second RhinAPI call, media fetch, send,
// or lease reservation.
func TestRhinAPIThreadsAmbiguousSendRedeliveryNoRetry(t *testing.T) {
	h := newUsageHarness(t)
	h.fund(t, 100)
	out := &threadsMedia{countingMedia: &countingMedia{}, err: errors.New("ambiguous send")}
	h.deps.Media = out
	jpeg := apiJPEGBytes(t)
	body := threadsBody(t, threadsItem("image", "jpg", "https://cdn.example/i.jpg"))
	call := withThreadsAPI(t, h.deps, body, map[string][]byte{"https://cdn.example/i.jpg": jpeg})
	env := extraRedeliveryEnvelope("threads-redeliver-1", "threadsdl", "https://www.threads.net/@a/post/x")

	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultFailed {
		t.Fatalf("first dispatch = %v, want ResultFailed", got)
	}
	if call.api.Load() != 1 || call.media.Load() != 1 || out.sendCount() != 1 {
		t.Fatalf("after first: api=%d fetch=%d sends=%d, want 1/1/1", call.api.Load(), call.media.Load(), out.sendCount())
	}
	rowsAfterFirst := h.ledgerRows(t)
	if rowsAfterFirst != 1 {
		t.Fatalf("ledger rows after first = %d, want 1", rowsAfterFirst)
	}

	if got := h.d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery = %v, want ResultDuplicate", got)
	}
	if call.api.Load() != 1 || call.media.Load() != 1 || out.sendCount() != 1 {
		t.Fatalf("redelivery replayed work: api=%d fetch=%d sends=%d, want 1/1/1",
			call.api.Load(), call.media.Load(), out.sendCount())
	}
	if rows := h.ledgerRows(t); rows != rowsAfterFirst {
		t.Fatalf("ledger rows after redelivery = %d, want %d (no second reservation)", rows, rowsAfterFirst)
	}
}
