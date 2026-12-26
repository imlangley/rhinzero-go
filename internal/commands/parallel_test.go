package commands

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
)

func TestInParallelBoundsWorkersAndKeepsArtifactOrder(t *testing.T) {
	reg := ai.NewArtifactRegistry("chat@g.us", "user@s.whatsapp.net", "m1", time.Minute)
	ctx := ai.WithArtifactCapture(ai.WithArtifactRegistry(context.Background(), reg), []string{"image"})
	ctx = ai.WithArtifactBatch(ctx)
	var running, peak atomic.Int32
	out := make([]int, 7)
	inParallel(ctx, 3, len(out), func(ctx context.Context, i int) {
		n := running.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(time.Duration(len(out)-i) * 3 * time.Millisecond) // later ones finish first
		ai.StageArtifactMedia(ctx, ai.ArtifactImage, []byte{byte('0' + i)}, "image/png")
		out[i] = i + 1
		running.Add(-1)
	})
	for i, v := range out {
		if v != i+1 {
			t.Fatalf("item %d did not run: %v", i, out)
		}
	}
	if peak.Load() != 3 {
		t.Fatalf("ran %d at once, want 3", peak.Load())
	}
	ai.CommitArtifactBatch(ctx, time.Now())
	for i := range out {
		art, ok := reg.Take(reg.Unused("chat@g.us", "user@s.whatsapp.net", time.Now())[0].ID, "chat@g.us", "user@s.whatsapp.net", time.Now())
		if !ok || string(art.Bytes) != string(byte('0'+i)) {
			t.Fatalf("picture %d = %q, want them in card order", i, art.Bytes)
		}
	}
}

type slowReact struct {
	dispatch.ReplyMessenger
	gate chan struct{}
	mu   sync.Mutex
	got  []string
}

func (s *slowReact) React(_ context.Context, _, _, emoji string) error {
	if emoji == download.ReactPending {
		<-s.gate
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, emoji)
	return nil
}

// The download starts while WhatsApp is still confirming the waiting reaction,
// and the final reaction never overtakes it.
func TestReactPendingDoesNotHoldTheWork(t *testing.T) {
	reply := &slowReact{gate: make(chan struct{})}
	react := reactPending(context.Background(), &dispatch.CommandContext{Reply: reply}) // returns while the gate is shut
	close(reply.gate)
	react(download.ReactSuccess)
	if len(reply.got) != 2 || reply.got[0] != download.ReactPending || reply.got[1] != download.ReactSuccess {
		t.Fatalf("reactions = %q", reply.got)
	}
}
