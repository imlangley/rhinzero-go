package app

// ai_image_chain_test.go — operator 2026-12-09 requirement: an explicit
// multi-stage request ("cari X lalu jadiin stiker") executes the search stage
// with continue=true and the consumer stage (sticker) with ref=artifact:<id> in
// the SAME AI turn, one AI lease plus each child once. The artifact is the real
// bytes captured at the outbound ACK; the consumer never re-downloads and never
// re-runs the search.

import (
	"context"
	"encoding/json"
	"os/exec"
	"regexp"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
)

var artifactHandleRe = regexp.MustCompile(`artifact:([A-Za-z0-9_-]+)`)

func artifactHandle(msgs []ai.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if m := artifactHandleRe.FindStringSubmatch(msgs[i].Text); m != nil {
			return m[1]
		}
	}
	return ""
}

// chainProvider emits the search call on round 1 and, on round 2, a sticker
// call that consumes the artifact handle the engine exposed. A third round would
// fail the test: the consumer is terminal.
type chainProvider struct {
	reqs []ai.ChatRequest
}

func (p *chainProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	p.reqs = append(p.reqs, req)
	switch len(p.reqs) {
	case 1:
		return ai.ChatResponse{
			FinishReason: "tool_calls", Model: "test",
			ToolCalls: []ai.ToolCall{{ID: "1", Name: "action_googleimage",
				Arguments: json.RawMessage(`{"query":"sakura","continue":true}`)}},
		}, nil
	case 2:
		handle := artifactHandle(req.Messages)
		if handle == "" {
			return ai.ChatResponse{Text: "no produced handle", FinishReason: "stop", Model: "test"}, nil
		}
		args, _ := json.Marshal(map[string]string{"ref": "artifact:" + handle})
		return ai.ChatResponse{
			FinishReason: "tool_calls", Model: "test",
			ToolCalls: []ai.ToolCall{{ID: "2", Name: "action_sticker", Arguments: args}},
		}, nil
	}
	return ai.ChatResponse{Text: "must not synthesize", FinishReason: "stop", Model: "test"}, nil
}

// chainMedia emulates the production ACK capture: the exact bytes SendImage just
// delivered become the turn's image artifact, so a same-turn consumer can read
// them instead of re-downloading.
type chainMedia struct {
	*bridgeMedia
}

func (m *chainMedia) SendImage(ctx context.Context, chatJID, quotedID, caption string, data []byte) error {
	captureTurnMedia(ctx, wapkg.MediaSpec{Kind: wapkg.MediaKindImage, MimeType: "image/jpeg", Data: data})
	return m.bridgeMedia.SendImage(ctx, chatJID, quotedID, caption, data)
}

func wireChainProvider(t *testing.T, a *App, p ai.Provider) {
	t.Helper()
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	deps.AI.Provider = p
	cache, err := composer.NewPersonaCache("../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	deps.AI.Prompt.Cache = cache
}

func TestAIImageSearchContinuesToStickerOneTurn(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable; search->sticker chain not proven")
	}
	a, replies, base := bridgeApp(t)
	media := &chainMedia{bridgeMedia: base}
	a.pending.cmdDeps.Media = media
	// The consumer reads the produced bytes through the real adapter seam so the
	// in-turn artifact (not a re-download) is what the sticker stage converts.
	a.pending.cmdDeps.DownloadMedia = (&waAdapter{}).downloadMedia
	tr := newSearchTransport(t)
	a.pending.search.Fetch = tr.fetch
	wirePassive(t, a, "unused", false)
	p := &chainProvider{}
	wireChainProvider(t, a, p)

	event := dmEvent("chain-search-sticker", passiveUser, passiveUser, "cari gambar sakura lalu jadiin stiker")
	bridgeDispatch(t, a, event)

	if len(p.reqs) != 2 {
		t.Fatalf("provider rounds=%d, want the search then the sticker (no synthesis)", len(p.reqs))
	}
	if got := media.count(func(m *bridgeMedia) int { return m.images }); got != 1 {
		t.Fatalf("images sent=%d, want the one-image AI default", got)
	}
	if got := media.count(func(m *bridgeMedia) int { return m.stickers }); got != 1 {
		t.Fatalf("stickers sent=%d, want one", got)
	}
	if got := tr.param("/api/search/google-image", "query"); got != "sakura" {
		t.Fatalf("search query=%q, want sakura", got)
	}
	if len(replies.texts) != 0 {
		t.Fatalf("chain emitted extra text: %q", replies.texts)
	}
	rows := passiveLedger(t, a)
	// The AI lease plus the charged search stage; the sticker consumer is free,
	// so it leaves no credit row (only the two charged stages are recorded).
	want := []struct {
		command string
		cost    int64
	}{{"rhin", 1}, {"gis", 2}}
	if len(rows) != len(want) {
		t.Fatalf("ledger=%+v, want the AI lease plus the charged search child", rows)
	}
	for i, w := range want {
		if rows[i].Command != w.command || rows[i].Cost != w.cost || rows[i].Status != "committed" {
			t.Fatalf("ledger[%d]=%+v, want %s cost %d committed", i, rows[i], w.command, w.cost)
		}
	}

	// Replay: no second provider call, no second send, no extra charge.
	fetches := tr.total()
	if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
		t.Fatalf("replay=%v", got)
	}
	if tr.total() != fetches || media.count(func(m *bridgeMedia) int { return m.images + m.stickers }) != 2 || len(passiveLedger(t, a)) != 2 {
		t.Fatal("replayed chain refetched, resent, or recharged")
	}
}
