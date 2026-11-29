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

// ChainBudget bounds one whole resolver chain: proxy attempts, the
// proxy→direct fallback and the cross-resolver/API fallback. It stays above one
// yt-dlp attempt (180s) so a single long video still completes, while the
// stacked retry tail (~18 min worst case) cannot run.
var ChainBudget = 5 * time.Minute

// WithChainBudget puts the whole chain under one deadline.
func WithChainBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, ChainBudget)
}

// IsRetryableError excludes v1's permanent kinds. types.js:105-144 marks
// invalid/unsupported URL, too-large, private/removed AND rate-limited as
// permanent; explicit 429 must fail fast, not retry within seconds.
//
// ErrTimeout stays "retryable" here only in the cross-resolver/API sense: a
// slower resolver may still succeed. RunAttempts itself never re-runs the same
// stage after it (see there), because a subprocess that burned its whole
// deadline is deterministically slow and only pays its startup again.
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

// IsTransportError reports a failure a proxy-less attempt could plausibly fix.
// Only the generic subprocess/network failure qualifies: typed causes (no
// media, access challenge, timeout, rate limit) are provider-side or
// deterministically slow, so a second chain would only add latency.
func IsTransportError(err error) bool {
	return errors.Is(err, ErrSubprocessFailed) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// RunAttempts is single-mode: proxyURL only decides the useProxy flag passed
// to fn. It never mixes direct calls into a proxied chain. Backoff runs only
// between attempts; no sleep follows the final failure. A subprocess timeout
// ends the stage immediately: a retry would re-pay startup for a run that
// already proved slow.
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
		if attempt == cfg.Attempts || !IsRetryableError(err) || errors.Is(err, ErrTimeout) {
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
// transport cause, run the SAME stage once more with proxy forced off. The
// direct chain gets its own bounded attempts, never an interleaved per-attempt
// double hit. Deterministic failures (no media, challenge, timeout, oversized)
// skip the direct chain: it would only repeat the same answer.
func RunStage(ctx context.Context, cfg RetryConfig, proxyURL string, fn func(ctx context.Context, attempt int, useProxy bool) error) error {
	err := RunAttempts(ctx, cfg, proxyURL, fn)
	if err == nil || proxyURL == "" || !IsTransportError(err) {
		return err
	}
	directErr := RunAttempts(ctx, cfg, "", fn)
	if directErr == nil {
		return nil
	}
	return errors.Join(err, directErr)
}
