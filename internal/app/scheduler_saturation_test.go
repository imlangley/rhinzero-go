package app

// scheduler_saturation_test.go — a full control lane must never block the serial
// WA pump: the frame gets its bounded busy reply inline instead of waiting for a
// slot that may be minutes away, and the command itself is never run.

import (
	"context"
	"log/slog"
	"testing"
	"time"
)

func TestSchedulerControlSaturationServesBusyWithoutBlocking(t *testing.T) {
	s := newScheduler(context.Background(), slog.New(slog.DiscardHandler))
	defer s.close(context.Background())

	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	started := make(chan struct{})
	s.enqueue(s.control, func(context.Context) { close(started); <-release })
	<-started
	for i := 0; i < schedControlCap; i++ {
		s.enqueue(s.control, func(context.Context) {})
	}

	busyRan := make(chan struct{})
	jobRan := make(chan struct{})
	returned := make(chan struct{})
	go func() {
		s.submit(laneControl, "chat", func(context.Context) { close(jobRan) },
			func(context.Context) { close(busyRan) })
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("control submit blocked on a saturated lane")
	}
	select {
	case <-busyRan:
	default:
		t.Fatal("saturated control lane did not serve the busy reply")
	}
	select {
	case <-jobRan:
		t.Fatal("saturated control lane ran the dropped command")
	default:
	}
}
