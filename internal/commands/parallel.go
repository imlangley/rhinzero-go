package commands

import (
	"context"
	"sync"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// mediaWorkers is how many pictures one command fetches or uploads at once; the
// wait is almost all network, and three decoded pictures fit the server's RAM.
const mediaWorkers = 3

// inParallel runs fn for 0..n-1, workers at a time, and waits for all of them.
// An internal stage records media in call order, so it runs one by one.
func inParallel(ctx context.Context, workers, n int, fn func(ctx context.Context, i int)) {
	if ai.IsInternalStage(ctx) {
		workers = 1
	}
	forks, join := ai.ForkArtifactBatch(ctx, n)
	defer join()
	if workers < 2 || n < 2 {
		for i, fork := range forks {
			fn(fork, i)
		}
		return
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, workers)
	for i, fork := range forks {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			fn(fork, i)
		})
	}
	wg.Wait()
}
