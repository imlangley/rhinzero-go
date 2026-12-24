package app

// ai_media_chain_auto_test.go — a delivered image/video producer opens one
// handoff round even when the model omits continue=true, so "jadiin stiker"
// after a search/download cannot stop at the gallery/video. The decision stays
// with the model; no runtime keyword matching. An explicit continue=false still
// ends the turn after the producer.

import (
	"context"
	"encoding/json"
	"os/exec"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// autoChainProvider emits the search without continue on round 1 and consumes
// the exposed artifact on round 2.
type autoChainProvider struct {
	reqs []ai.ChatRequest
}

func (p *autoChainProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	p.reqs = append(p.reqs, req)
	switch len(p.reqs) {
	case 1:
		return ai.ChatResponse{
			FinishReason: "tool_calls", Model: "test",
			ToolCalls: []ai.ToolCall{{ID: "1", Name: "action_image_search",
				Arguments: json.RawMessage(`{"source":"google","query":"kucing lucu"}`)}},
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

func TestAIMediaProducerAutoContinuesWithoutFlag(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable; search->sticker chain not proven")
	}
	a, _, base := bridgeApp(t)
	media := &chainMedia{bridgeMedia: base}
	a.pending.cmdDeps.Media = media
	a.pending.cmdDeps.DownloadMedia = (&waAdapter{}).downloadMedia
	tr := newSearchTransport(t)
	tr.attach(t, a)
	wirePassive(t, a, "unused", false)
	p := &autoChainProvider{}
	wireChainProvider(t, a, p)

	// No sticker/meme keyword: the handoff is driven by the produced media, not
	// by text matching.
	event := dmEvent("chain-auto-media", passiveUser, passiveUser, "cari gambar kucing lucu")
	bridgeDispatch(t, a, event)

	if len(p.reqs) != 2 {
		t.Fatalf("provider rounds=%d, want the gallery then the handoff", len(p.reqs))
	}
	if got := media.count(func(m *bridgeMedia) int { return m.stickers }); got != 1 {
		t.Fatalf("stickers sent=%d, want one", got)
	}
}

// stopChainProvider sets continue=false explicitly; the runtime must respect it
// and end the turn after the producer.
type stopChainProvider struct {
	reqs []ai.ChatRequest
}

func (p *stopChainProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	p.reqs = append(p.reqs, req)
	switch len(p.reqs) {
	case 1:
		return ai.ChatResponse{
			FinishReason: "tool_calls", Model: "test",
			ToolCalls: []ai.ToolCall{{ID: "1", Name: "action_image_search",
				Arguments: json.RawMessage(`{"source":"google","query":"kucing lucu","continue":false}`)}},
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

func TestAIMediaProducerExplicitFalseStops(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable; chain harness needs it")
	}
	a, _, base := bridgeApp(t)
	media := &chainMedia{bridgeMedia: base}
	a.pending.cmdDeps.Media = media
	a.pending.cmdDeps.DownloadMedia = (&waAdapter{}).downloadMedia
	tr := newSearchTransport(t)
	tr.attach(t, a)
	wirePassive(t, a, "unused", false)
	p := &stopChainProvider{}
	wireChainProvider(t, a, p)

	event := dmEvent("chain-stop-media", passiveUser, passiveUser, "cari gambar kucing lucu")
	bridgeDispatch(t, a, event)

	if len(p.reqs) != 1 {
		t.Fatalf("provider rounds=%d, want only the gallery", len(p.reqs))
	}
	if got := media.count(func(m *bridgeMedia) int { return m.stickers }); got != 0 {
		t.Fatalf("stickers sent=%d, want none", got)
	}
}
