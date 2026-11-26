package download

import (
	"context"
	"errors"
	"time"
)

// RetryConfig mirrors v1 resolverChain.js:58-59,229-249: three attempts with
// 1s then 2s backoff between attempts only. Backoff is injectable so tests
// never sleep.
type RetryConfig struct {
	Attempts int
	Backoff  func(attempt int) time.Duration
}

// DefaultRetryConfig returns the production retry policy (v1's 3/1s/2s).
func DefaultRetryConfig() RetryConfig {
	return RetryConfig{Attempts: 3, Backoff: DefaultRetryBackoff}
}

// DefaultRetryBackoff returns 1s after attempt 1 and 2s after attempt 2.
func DefaultRetryBackoff(attempt int) time.Duration {
	if attempt <= 1 {
		return time.Second
	}
	return 2 * time.Second
}

// IsRetryableError excludes v1's permanent kinds. types.js:105-144 marks
// invalid/unsupported URL, too-large, private/removed AND rate-limited as
// permanent; explicit 429 must fail fast, not retry within seconds.
func IsRetryableError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrOutputTruncated) || errors.Is(err, ErrAlbumPartial) || errors.Is(err, ErrMediaPartial) {
		return false
	}
	for _, permanent := range []error{
		ErrURLRejected, ErrNoResolver, ErrUnsupportedURL, ErrFileTooLarge,
		ErrUnavailable, ErrDependencyMissing, ErrRateLimited,
		ErrAPIBadResponse, ErrAPINoMedia, ErrAPIMediaRejected, ErrAPINoEndpoint,
	} {
		if errors.Is(err, permanent) {
			return false
		}
	}
	for _, retryable := range []error{
		ErrNoMedia, ErrAccessChallenge, ErrTimeout, ErrSubprocessFailed, ErrAPITransient,
	} {
		if errors.Is(err, retryable) {
			return true
		}
	}
	return false
}

// RunAttempts is single-mode: proxyURL only decides the useProxy flag passed
// to fn. It never mixes direct calls into a proxied chain. Backoff runs only
// between attempts; no sleep follows the final failure.
func RunAttempts(ctx context.Context, cfg RetryConfig, proxyURL string, fn func(ctx context.Context, attempt int, useProxy bool) error) error {
	proxied := proxyURL != ""
	if cfg.Attempts <= 1 {
		return fn(ctx, 1, proxied)
	}
	var err error
	for attempt := 1; attempt <= cfg.Attempts; attempt++ {
		err = fn(ctx, attempt, proxied)
		if err == nil {
			return nil
		}
		if attempt == cfg.Attempts || !IsRetryableError(err) {
			return err
		}
		if err := ctx.Err(); err != nil {
			return errors.Join(err, context.Cause(ctx))
		}
		delay := DefaultRetryBackoff(attempt)
		if cfg.Backoff != nil {
			delay = cfg.Backoff(attempt)
		}
		if delay <= 0 {
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return errors.Join(err, ctx.Err())
		case <-timer.C:
		}
	}
	return err
}

// RunStage mirrors v1 resolveDirectUrlDownload (resolverChain.js:100-132):
// run the whole staged chain with proxy; only if that chain fails on a
// retryable cause, run the SAME stage once more with proxy forced off. The
// direct chain gets its own bounded attempts, never an interleaved per-attempt
// double hit.
func RunStage(ctx context.Context, cfg RetryConfig, proxyURL string, fn func(ctx context.Context, attempt int, useProxy bool) error) error {
	err := RunAttempts(ctx, cfg, proxyURL, fn)
	if err == nil || proxyURL == "" || !IsRetryableError(err) {
		return err
	}
	directErr := RunAttempts(ctx, cfg, "", fn)
	if directErr == nil {
		return nil
	}
	return errors.Join(err, directErr)
}
