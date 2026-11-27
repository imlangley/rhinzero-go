package download

import (
	"context"
	"errors"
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
		return ErrAccessChallenge
	})
	if !errors.Is(err, ErrAccessChallenge) {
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
