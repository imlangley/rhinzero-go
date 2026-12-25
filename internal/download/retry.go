package download

import (
	"context"
	"errors"
	"time"
)

// ChainBudget bounds one whole resolver chain: both local CLI attempts plus the
// RhinAPI resolve. It stays above one yt-dlp attempt (180s) so a single long
// video still completes, while a stacked retry tail cannot run.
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
// slower resolver may still succeed; the engine never re-runs the same stage
// after a subprocess timeout.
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
