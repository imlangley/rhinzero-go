package download

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestWithChainBudgetSetsDeadline(t *testing.T) {
	prev := ChainBudget
	ChainBudget = 50 * time.Millisecond
	t.Cleanup(func() { ChainBudget = prev })

	ctx, cancel := WithChainBudget(context.Background())
	defer cancel()
	if _, ok := ctx.Deadline(); !ok {
		t.Fatal("chain context has no deadline")
	}
	<-ctx.Done()
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("ctx.Err() = %v, want deadline exceeded", ctx.Err())
	}
}

func TestIsRetryableErrorMatchesV1Policy(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{ErrNoMedia, true}, {ErrAccessChallenge, true}, {ErrTimeout, true},
		{ErrSubprocessFailed, true}, {ErrAPITransient, true},
		{fmt.Errorf("download: yt-dlp: %w", ErrSubprocessFailed), true},
		{ErrRateLimited, false}, {ErrUnavailable, false}, {ErrFileTooLarge, false},
		{ErrAlbumPartial, false}, {ErrMediaPartial, false}, {context.Canceled, false}, {context.DeadlineExceeded, false},
	} {
		if got := IsRetryableError(tc.err); got != tc.want {
			t.Errorf("IsRetryableError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}
