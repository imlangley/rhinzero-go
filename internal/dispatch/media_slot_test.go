package dispatch

import (
	"context"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// An AI turn with a photo can think for minutes; the media slot must stay free
// for everyone else meanwhile.
func TestAITurnWithImageLeavesMediaSlotFree(t *testing.T) {
	spec := paidRoute(func(_ context.Context, cc *CommandContext) error {
		probe, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, release, err := media.AcquirePayload(probe)
		if err != nil {
			t.Errorf("another media job waits behind the AI turn: %v", err)
			return err
		}
		release()
		cc.MarkEffect()
		return nil
	})
	spec.Category = "ai"
	p := newPipeline(t, spec)
	p.grantCredits(t, 100)
	env := dmEnv("ai-photo", "paid")
	env.Media.Kind = ingest.MediaImage
	if got := p.d.Dispatch(context.Background(), env, time.Now()); got != ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
}
