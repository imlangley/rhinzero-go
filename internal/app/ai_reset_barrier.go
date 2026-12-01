package app

// ai_reset_barrier.go - F1a bulk AI reset barrier.
//
// A reset must be the LAST thing that touches a chat's AI history: work already
// in flight or queued for that chat runs first, then the reset, and only then
// may newer turns run against the fresh history. The scheduler's per-chat FIFO
// gives that order; this file adds a bounded, error-aware way to place the
// reset marker and wait for its real completion instead of a fire-and-forget
// "scheduled" claim.
//
// The caller must not already occupy the same chat's AI lane: waiting there
// would deadlock on itself. ai_confirm is registered on the ordinary lane for
// exactly that reason.

import (
	"context"
	"errors"

	"github.com/imlangley/rhinzero-go/internal/commands"
)

// runAIResetBarrier queues one reset marker behind the chat's already queued AI
// jobs and waits for the marker to run. tryAI's bound/stopped check is the
// admission: false means nothing was queued and the caller must report failure.
func (s *scheduler) runAIResetBarrier(ctx context.Context, chat string, reset func(context.Context) error) error {
	if s == nil {
		return errors.New("app: scheduler unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	job := func(jobCtx context.Context) {
		// A caller that gave up before the marker ran must not reset behind its
		// back; the marker still releases the FIFO for newer work.
		if err := ctx.Err(); err != nil {
			done <- err
			return
		}
		// Share caller cancellation with the DB transaction: a cancel during the
		// reset must reach ResetAIChat, not only the queue wait.
		runCtx, cancel := context.WithCancel(jobCtx)
		defer cancel()
		stop := context.AfterFunc(ctx, cancel)
		defer stop()
		done <- reset(runCtx)
	}
	if !s.tryAI(chat, job) {
		return commands.ErrAIResetQueueFull
	}
	// A marker that already completed wins even if shutdown races it.
	select {
	case err := <-done:
		return err
	default:
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		// The scheduler joined and drained without running the marker: the
		// reset did not happen, so never report success.
		return errors.New("app: scheduler stopped before reset")
	}
}
