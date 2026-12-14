package media

import (
	"context"
	"errors"
	"io"
	"os"
)

// ReadBounded reads provider bodies without allocating a chain of growing
// slices for large or unknown responses. Never trust Content-Length alone.
func ReadBounded(ctx context.Context, src io.Reader, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 0 || limit > MaxDownloadBytes {
		return nil, errors.New("invalid buffered media limit")
	}
	r := io.LimitReader(src, limit+1)
	if limit <= StreamThresholdBytes {
		data, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		if int64(len(data)) > limit {
			return nil, AtLeast(uint64(len(data)), limit)
		}
		return data, nil
	}
	f, err := os.CreateTemp("", "rhz-body-*")
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}()
	n, err := io.Copy(f, r)
	if err != nil {
		return nil, err
	}
	if n > limit {
		return nil, AtLeast(uint64(n), limit)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data := make([]byte, n)
	if _, err := f.ReadAt(data, 0); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return data, nil
}
