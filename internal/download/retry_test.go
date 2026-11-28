package download

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestRunAttemptsBackoffOnlyBetweenAttempts(t *testing.T) {
	var attempts, sleeps []int
	cfg := RetryConfig{Attempts: 3, Backoff: func(attempt int) time.Duration {
		sleeps = append(sleeps, attempt)
		return 0
	}}
	err := RunAttempts(context.Background(), cfg, "", func(_ context.Context, attempt int, useProxy bool) error {
		attempts = append(attempts, attempt)
		if useProxy {
			t.Fatal("no proxy configured but attempt used proxy")
		}
		return ErrNoMedia
	})
	if !errors.Is(err, ErrNoMedia) {
		t.Fatalf("err = %v", err)
	}
	if len(attempts) != 3 || attempts[0] != 1 || attempts[2] != 3 {
		t.Fatalf("attempts = %v, want 1/2/3", attempts)
	}
	if len(sleeps) != 2 || sleeps[0] != 1 || sleeps[1] != 2 {
		t.Fatalf("backoff calls = %v, want only between attempts", sleeps)
	}
}

func TestRunAttemptsPermanentAndRateLimitedFailFast(t *testing.T) {
	for _, cause := range []error{ErrUnavailable, ErrFileTooLarge, ErrRateLimited, context.Canceled, context.DeadlineExceeded} {
		calls := 0
		err := RunAttempts(context.Background(), RetryConfig{Attempts: 3}, "socks5://proxy.example:1080", func(context.Context, int, bool) error {
			calls++
			return cause
		})
		if !errors.Is(err, cause) || calls != 1 {
			t.Fatalf("cause=%v err=%v calls=%d, want one attempt and same cause", cause, err, calls)
		}
	}
}

func TestRunStageRetriesWholeProxyChainThenWholeDirectChain(t *testing.T) {
	type call struct {
		attempt  int
		useProxy bool
	}
	var calls []call
	var sleeps []int
	cfg := RetryConfig{Attempts: 3, Backoff: func(attempt int) time.Duration {
		sleeps = append(sleeps, attempt)
		return 0
	}}
	err := RunStage(context.Background(), cfg, "socks5://proxy.example:1080", func(_ context.Context, attempt int, useProxy bool) error {
		calls = append(calls, call{attempt: attempt, useProxy: useProxy})
		return ErrSubprocessFailed
	})
	if !errors.Is(err, ErrSubprocessFailed) {
		t.Fatalf("err = %v", err)
	}
	want := []call{{1, true}, {2, true}, {3, true}, {1, false}, {2, false}, {3, false}}
	if len(calls) != len(want) {
		t.Fatalf("calls = %+v, want %+v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("calls = %+v, want %+v", calls, want)
		}
	}
	if len(sleeps) != 4 || sleeps[0] != 1 || sleeps[1] != 2 || sleeps[2] != 1 || sleeps[3] != 2 {
		t.Fatalf("backoff calls = %v, want 1/2 per stage only", sleeps)
	}
}

func TestRunStagePermanentErrorHasNoDirectChain(t *testing.T) {
	for _, cause := range []error{ErrRateLimited, ErrUnavailable, ErrAPIBadResponse} {
		calls := 0
		err := RunStage(context.Background(), RetryConfig{Attempts: 3}, "socks5://proxy.example:1080", func(context.Context, int, bool) error {
			calls++
			return cause
		})
		if !errors.Is(err, cause) || calls != 1 {
			t.Fatalf("cause=%v err=%v calls=%d, want one proxied fail-fast call", cause, err, calls)
		}
	}
}

func TestRunAttemptsNoRetryAfterSubprocessTimeout(t *testing.T) {
	var attempts, backoffs int
	cfg := RetryConfig{Attempts: 3, Backoff: func(int) time.Duration {
		backoffs++
		return 0
	}}
	err := RunAttempts(context.Background(), cfg, "socks5://proxy.example:1080", func(context.Context, int, bool) error {
		attempts++
		return ErrTimeout
	})
	if !errors.Is(err, ErrTimeout) || attempts != 1 || backoffs != 0 {
		t.Fatalf("err=%v attempts=%d backoffs=%d, want one attempt and no backoff", err, attempts, backoffs)
	}
}

func TestRunStageDirectChainOnlyAfterTransportFailure(t *testing.T) {
	// Transport failure: whole proxied chain, then the whole direct chain.
	calls := 0
	err := RunStage(context.Background(), RetryConfig{Attempts: 3, Backoff: func(int) time.Duration { return 0 }},
		"socks5://proxy.example:1080", func(context.Context, int, bool) error {
			calls++
			return ErrSubprocessFailed
		})
	if !errors.Is(err, ErrSubprocessFailed) || calls != 6 {
		t.Fatalf("err=%v calls=%d, want 6 (3 proxy + 3 direct)", err, calls)
	}
	// Deterministic/provider-side failures never pay a second chain; only a
	// subprocess timeout also stops the stage retries.
	for _, tc := range []struct {
		cause   error
		proxied int
	}{
		{ErrNoMedia, 3}, {ErrAccessChallenge, 3},
		{ErrTimeout, 1}, {fmt.Errorf("download: yt-dlp: %w", ErrTimeout), 1},
	} {
		calls := 0
		err := RunStage(context.Background(), RetryConfig{Attempts: 3, Backoff: func(int) time.Duration { return 0 }},
			"socks5://proxy.example:1080", func(context.Context, int, bool) error {
				calls++
				return tc.cause
			})
		if !errors.Is(err, tc.cause) || calls != tc.proxied {
			t.Fatalf("cause=%v err=%v calls=%d, want %d proxied attempts only", tc.cause, err, calls, tc.proxied)
		}
	}
}

func TestRunStageWithoutProxyNeverRunsDirectChain(t *testing.T) {
	var seen []bool
	err := RunStage(context.Background(), RetryConfig{Attempts: 3, Backoff: func(int) time.Duration { return 0 }}, "",
		func(_ context.Context, _ int, useProxy bool) error {
			seen = append(seen, useProxy)
			return ErrSubprocessFailed
		})
	if !errors.Is(err, ErrSubprocessFailed) || len(seen) != 3 {
		t.Fatalf("err=%v calls=%v, want the 3 attempted proxied=false chain", err, seen)
	}
	for _, proxied := range seen {
		if proxied {
			t.Fatalf("no proxy configured but attempt used proxy: %v", seen)
		}
	}
}

func TestChainBudgetStopsChainBeforeNextAttempt(t *testing.T) {
	prev := ChainBudget
	ChainBudget = 50 * time.Millisecond
	t.Cleanup(func() { ChainBudget = prev })

	ctx, cancel := WithChainBudget(context.Background())
	defer cancel()
	var attempts int
	err := RunAttempts(ctx, RetryConfig{Attempts: 3, Backoff: func(int) time.Duration { return 10 * time.Second }},
		"socks5://proxy.example:1080", func(context.Context, int, bool) error {
			attempts++
			return ErrNoMedia
		})
	if !errors.Is(err, ErrNoMedia) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v, want ErrNoMedia joined with the budget deadline", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts=%d, want the budget to stop before attempt 2", attempts)
	}
}

func TestIsTransportErrorOnlyForGenericSubprocessFailure(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{ErrSubprocessFailed, true},
		{fmt.Errorf("download: yt-dlp: %w", ErrSubprocessFailed), true},
		{ErrTimeout, false}, {ErrNoMedia, false}, {ErrAccessChallenge, false},
		{fmt.Errorf("%w: %w", ErrSubprocessFailed, context.Canceled), false},
	} {
		if got := IsTransportError(tc.err); got != tc.want {
			t.Errorf("IsTransportError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestIsRetryableErrorMatchesV1Policy(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{ErrNoMedia, true}, {ErrAccessChallenge, true}, {ErrTimeout, true},
		{ErrSubprocessFailed, true}, {ErrAPITransient, true},
		{ErrRateLimited, false}, {ErrUnavailable, false}, {ErrFileTooLarge, false},
		{ErrAlbumPartial, false}, {ErrMediaPartial, false}, {context.Canceled, false}, {context.DeadlineExceeded, false},
	} {
		if got := IsRetryableError(tc.err); got != tc.want {
			t.Errorf("IsRetryableError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}
