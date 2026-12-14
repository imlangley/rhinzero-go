package media

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// ErrPayloadTooLarge reports a body whose declared or actual size exceeds the
// caller's cap. Callers map it to their own download/usage error.
var ErrPayloadTooLarge = errors.New("media: payload too large")

// ReadPayload uses a single preallocated buffer when possible. contentLength
// is the reader's declared length (-1 when unknown):
//
//   - known: a declared length over maxBytes is refused before any read; a
//     short read is a truncation error; a byte past the declared length is a
//     protocol violation.
//   - unknown: stage large bodies to disk before allocating the exact slice;
//     small caps use a single maxBytes+1 buffer.
//
// A canceled ctx is honored before and after the read; a blocking read is
// governed by the reader (net/http honors the request context).
func ReadPayload(ctx context.Context, r io.Reader, contentLength, maxBytes int64) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxBytes <= 0 {
		return nil, fmt.Errorf("media: maxBytes must be positive, got %d", maxBytes)
	}
	if maxBytes > MaxDownloadBytes {
		maxBytes = MaxDownloadBytes
	}
	if contentLength >= 0 {
		if contentLength > maxBytes {
			return nil, fmt.Errorf("%w: %w", ErrPayloadTooLarge, TooLarge(uint64(contentLength), maxBytes))
		}
		// One buffer with a spare trailing byte proves the reader did not grow
		// past its declared length without a second allocation or copy.
		buf := make([]byte, contentLength+1)
		n, err := io.ReadFull(r, buf[:contentLength])
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, fmt.Errorf("media: truncated payload: %d of %d bytes: %w", n, contentLength, io.ErrUnexpectedEOF)
		}
		if err != nil {
			return nil, readPayloadErr(ctx, err)
		}
		if extra, eerr := io.ReadFull(r, buf[contentLength:]); extra > 0 {
			if contentLength == maxBytes {
				return nil, fmt.Errorf("%w: %w", ErrPayloadTooLarge, AtLeast(uint64(contentLength+1), maxBytes))
			}
			return nil, fmt.Errorf("media: payload grew past declared length %d", contentLength)
		} else if eerr != nil && !errors.Is(eerr, io.EOF) && !errors.Is(eerr, io.ErrUnexpectedEOF) {
			return nil, readPayloadErr(ctx, eerr)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return buf[:contentLength], nil
	}

	if maxBytes > StreamThresholdBytes {
		body, err := ReadBounded(ctx, r, maxBytes)
		var size *SizeError
		if errors.As(err, &size) {
			return nil, fmt.Errorf("%w: %w", ErrPayloadTooLarge, size)
		}
		if err != nil {
			return nil, readPayloadErr(ctx, err)
		}
		return body, nil
	}
	buf := make([]byte, maxBytes+1)
	n, err := io.ReadFull(r, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, readPayloadErr(ctx, err)
	}
	if int64(n) > maxBytes {
		return nil, fmt.Errorf("%w: %w", ErrPayloadTooLarge, AtLeast(uint64(n), maxBytes))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return buf[:n], nil
}

// readPayloadErr preserves a cancellation over the reader's own error.
func readPayloadErr(ctx context.Context, err error) error {
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	return fmt.Errorf("media: read payload: %w", err)
}
