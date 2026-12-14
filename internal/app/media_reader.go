// media_reader.go — bounded inbound media fetch: one private temp file per
// download, capped while the bytes stream in, exact read afterwards.
package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/imlangley/rhinzero-go/internal/media"
	"go.mau.fi/whatsmeow"
)

// mediaTempDir is os.CreateTemp's directory ("" = the OS temp dir). Tests point
// it at a t.TempDir() to prove the file is removed; production never sets it.
var mediaTempDir = ""

// encryptedWireOverhead is the most WA encryption adds to a body on the wire:
// AES-CBC padding (1..16 bytes) plus the trailing 10-byte MAC. The wire cap
// allows it only for encrypted media; the plaintext limit is enforced again on
// the decrypted file, so the allowance can never widen the accepted payload.
// shortcut: fixed to whatsmeow's current CBC frame, revisit if it changes.
const encryptedWireOverhead = 16 + 10

// boundedMediaFile is the whatsmeow.File a download writes into: it keeps the
// full File surface of the temp file but refuses every wire byte past the cap,
// so a lying FileLength can never decide disk use or the RAM the read-back
// allocates. It is deliberately not *os.File, which also skips whatsmeow's
// fallocate fast path: a lying Content-Length must not preallocate the disk.
type boundedMediaFile struct {
	*os.File
	// limit is the plaintext ceiling; cap is the wire ceiling (limit plus the
	// encryption overhead when the leaf is encrypted).
	limit     int64
	cap       int64
	overhead  uint64
	remaining int64
	received  uint64
	over      bool
	// pendingReset marks a rewind (Seek back to zero). whatsmeow uses a zero
	// seek both for a retry body and for its hash/decrypt reads, so the file is
	// only truncated lazily: before the next Write, never on the seek itself.
	pendingReset bool
}

func (b *boundedMediaFile) Write(p []byte) (int, error) {
	if b.pendingReset {
		if err := b.reset(); err != nil {
			return 0, err
		}
	}
	if int64(len(p)) > b.remaining {
		// Lower bound on the wire size: everything accepted so far plus the
		// first byte that did not fit.
		b.received += uint64(b.remaining) + 1
		b.over = true
		return 0, fmt.Errorf("wa adapter: download media: payload exceeds the %d byte cap", b.limit)
	}
	n, err := b.File.Write(p)
	b.received += uint64(n)
	b.remaining -= int64(n)
	return n, err
}

// reset drops the previous body and restarts the wire budget.
func (b *boundedMediaFile) reset() error {
	b.pendingReset = false
	if _, err := b.File.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := b.Truncate(0); err != nil {
		return err
	}
	b.remaining, b.received, b.over = b.cap, 0, false
	return nil
}

// ReadFrom is called once per WA response body: the pinned downloader copies
// each host/retry response into the same file and does not always rewind first,
// so the previous attempt is dropped here. Hiding ReadFrom/WriteTo on the
// destination keeps io.Copy on the capped Write instead of the promoted
// *os.File fast path that would stream straight to disk.
func (b *boundedMediaFile) ReadFrom(r io.Reader) (int64, error) {
	if err := b.reset(); err != nil {
		return 0, err
	}
	return io.Copy(struct{ io.Writer }{b}, r)
}

// Seek only arms the lazy reset for a rewind; truncating here would destroy the
// data whatsmeow is about to hash or decrypt in place.
func (b *boundedMediaFile) Seek(offset int64, whence int) (int64, error) {
	n, err := b.File.Seek(offset, whence)
	if err == nil && n == 0 && whence != io.SeekCurrent {
		b.pendingReset = true
	}
	return n, err
}

// overflowError reports the smallest plaintext size the refused wire bytes
// prove: everything accepted plus the first refused byte, minus the encryption
// overhead.
func (b *boundedMediaFile) overflowError() error {
	atLeast := b.received
	if b.overhead > 0 && atLeast > b.overhead {
		atLeast -= b.overhead
	}
	return media.AtLeast(atLeast, b.limit)
}

// leafEncrypted mirrors whatsmeow's rule: a missing FileEncSHA256, or one equal
// to the plaintext hash, means the body is not encrypted.
func leafEncrypted(leaf whatsmeow.DownloadableMessage) bool {
	if leaf == nil {
		return false
	}
	enc := leaf.GetFileEncSHA256()
	return len(enc) > 0 && !bytes.Equal(enc, leaf.GetFileSHA256())
}

// fetchMedia downloads leaf into a private temp file and returns its exact
// plaintext bytes only when the real size fits limit. whatsmeow's in-memory
// Download is an unbounded ReadAll, so streaming to a capped file is the only
// way a declared FileLength (or a missing one) cannot be trusted. The temp file
// is always closed and removed; the returned slice is the only payload in RAM.
func (w *waAdapter) fetchMedia(ctx context.Context, leaf whatsmeow.DownloadableMessage, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if w.downloadToFile == nil {
		// Test seam only: the production adapter always binds DownloadToFile.
		if w.download == nil {
			return nil, errors.New("wa adapter: download media: no downloader bound")
		}
		data, err := w.download(ctx, leaf)
		if err != nil {
			return nil, err
		}
		// This seam has no writer cap, so the fetched length is the only guard.
		if int64(len(data)) > limit {
			return nil, media.TooLarge(uint64(len(data)), limit)
		}
		return data, nil
	}
	wireCap := limit
	var overhead uint64
	encrypted := leafEncrypted(leaf)
	if encrypted {
		wireCap += encryptedWireOverhead
		overhead = encryptedWireOverhead
	}
	f, err := os.CreateTemp(mediaTempDir, "rhinzero-media-*")
	if err != nil {
		return nil, fmt.Errorf("wa adapter: download media: temp file: %w", err)
	}
	name := f.Name()
	defer func() {
		_ = f.Close()
		if rmErr := os.Remove(name); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) && w.logger != nil {
			w.logger.Warn("media_temp_cleanup_failed", "err", rmErr)
		}
	}()
	bounded := &boundedMediaFile{
		File: f, limit: limit, cap: wireCap, overhead: overhead, remaining: wireCap,
	}
	if err := w.downloadToFile(ctx, leaf, bounded); err != nil {
		if bounded.over {
			return nil, bounded.overflowError()
		}
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("wa adapter: download media: stat temp: %w", err)
	}
	// The file is the decrypted plaintext here, so the wire allowance never
	// widens what the caller accepts.
	if st.Size() > limit {
		return nil, media.TooLarge(uint64(st.Size()), limit)
	}
	// A canceled turn must not hand bytes to the command layer.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data := make([]byte, st.Size())
	if _, err := io.ReadFull(io.NewSectionReader(f, 0, st.Size()), data); err != nil {
		return nil, fmt.Errorf("wa adapter: download media: read temp: %w", err)
	}
	// A cancel that lands during the read must not hand bytes back either.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return data, nil
}
