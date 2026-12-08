package diagnostics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	// ErrClosed is returned by Append/Sweep after Close.
	ErrClosed = errors.New("diagnostics: recorder closed")
	// ErrEventTooLarge is returned when one encoded event exceeds the segment
	// or total cap and therefore cannot be stored without breaching the cap.
	ErrEventTooLarge = errors.New("diagnostics: event too large")
	// ErrCapExceeded is returned when the total cap cannot be honored.
	ErrCapExceeded = errors.New("diagnostics: retention cap exceeded")
	// ErrUntrustedSegment is returned when an own-named entry is not a regular
	// file (e.g. a symlink); it is preserved but blocks cap enforcement.
	ErrUntrustedSegment = errors.New("diagnostics: untrusted segment")
	// errUnsafe marks a rejected path (symlink component, wrong type, empty).
	errUnsafe = errors.New("diagnostics: unsafe path")
)

// Recorder serializes writes to private JSONL segments under one directory.
// It is safe for concurrent use; Append/Sweep/Close take a mutex.
type Recorder struct {
	dir string

	mu        sync.Mutex
	f         *os.File
	curName   string
	curSize   int64
	createdAt time.Time
	closed    bool

	// Unexported knobs exist only so tests can exercise TTL/cap with small
	// fixtures; there is no user-facing tuning surface.
	now        func() time.Time
	maxSegment int64
	maxTotal   int64
	ttl        time.Duration
	seq        int
}

// Open prepares dir for recording. Ancestor symlink components, an existing
// symlink/wrong-type path, and (on Linux) insecure permissions are rejected or
// corrected. A missing directory is created 0700. No segment is created until
// the first Append.
func Open(path string) (*Recorder, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: empty directory", errUnsafe)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := rejectSymlinkComponents(abs); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(abs); err == nil {
		if !fi.IsDir() {
			return nil, fmt.Errorf("%w: %s is not a directory", errUnsafe, abs)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	} else if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, err
	}
	if err := ensurePrivate(abs); err != nil {
		return nil, err
	}
	return &Recorder{
		dir:        abs,
		now:        time.Now,
		maxSegment: DefaultSegmentBytes,
		maxTotal:   DefaultTotalBytes,
		ttl:        DefaultTTL,
	}, nil
}

// Dir reports the absolute diagnostics directory.
func (r *Recorder) Dir() string { return r.dir }

// Append sanitizes and writes one event as a single JSONL line. It enforces the
// total cap before every write (so the cap holds even without an external
// Sweep), rejects an event larger than the cap, and returns any write/short
// write/close/remove error to the caller. It never logs content and never
// changes the bot's outcome.
func (r *Recorder) Append(ctx context.Context, ev Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return ErrClosed
	}
	if ev.Time.IsZero() {
		ev.Time = r.now().UTC()
	}
	line, err := encodeEvent(ev)
	if err != nil {
		return err
	}
	n := int64(len(line))
	if n > r.maxSegment {
		return fmt.Errorf("%w: %d > segment cap %d", ErrEventTooLarge, n, r.maxSegment)
	}
	if n > r.maxTotal {
		return fmt.Errorf("%w: %d > total cap %d", ErrEventTooLarge, n, r.maxTotal)
	}
	now := r.now()
	if err := r.reconcileLocked(ctx, now, n); err != nil {
		return err
	}
	if r.f != nil && r.curSize > 0 && r.curSize+n > r.maxSegment {
		if err := r.rotateLocked(now); err != nil {
			return err
		}
	}
	if r.f == nil {
		if err := r.openSegmentLocked(now); err != nil {
			return err
		}
	}
	wrote, err := r.f.Write(line)
	r.curSize += int64(wrote)
	if err != nil {
		// Do not append after a torn write: close this segment so the next
		// Append starts a fresh file and the partial tail stays flagged.
		_ = r.closeActiveLocked()
		return err
	}
	if wrote != len(line) {
		_ = r.closeActiveLocked()
		return io.ErrShortWrite
	}
	return nil
}

// Sweep enforces idle TTL (by segment creation time) and the total-size cap by
// removing oldest whole own segments, closing the active segment first if it
// itself expired. It never deletes unknown files, never follows symlinks and
// propagates stat/delete/close errors instead of silently ignoring them.
func (r *Recorder) Sweep(ctx context.Context, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return ErrClosed
	}
	return r.reconcileLocked(ctx, now, 0)
}

// Close closes the active segment. It is idempotent.
func (r *Recorder) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	return r.closeActiveLocked()
}

func (r *Recorder) openSegmentLocked(now time.Time) error {
	nano := now.UnixNano()
	for i := 0; i < 100; i++ {
		name := fmt.Sprintf("%s%d-%d%s", segmentPrefix, nano, r.seq, segmentSuffix)
		r.seq++
		p := filepath.Join(r.dir, name)
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		r.f, r.curName, r.curSize = f, name, 0
		r.createdAt = time.Unix(0, nano).UTC()
		return nil
	}
	return errors.New("diagnostics: could not create a unique segment")
}

func (r *Recorder) rotateLocked(now time.Time) error {
	if err := r.closeActiveLocked(); err != nil {
		return err
	}
	return r.openSegmentLocked(now)
}

func (r *Recorder) closeActiveLocked() error {
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	r.curName = ""
	r.curSize = 0
	r.createdAt = time.Time{}
	return err
}

type segInfo struct {
	name     string
	size     int64
	creation time.Time
	active   bool
}

// scanLocked lists own segments and their total size. An own-named entry that is
// not a regular file is preserved but reported as ErrUntrustedSegment so the cap
// is never silently ignored.
func (r *Recorder) scanLocked() ([]segInfo, int64, error) {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return nil, 0, err
	}
	var segs []segInfo
	var total int64
	for _, e := range entries {
		name := e.Name()
		if !isSegmentName(name) {
			continue // unknown files are user-owned: preserved, not counted
		}
		if r.f != nil && name == r.curName {
			segs = append(segs, segInfo{name: name, size: r.curSize, creation: r.createdAt, active: true})
			total += r.curSize
			continue
		}
		info, err := os.Lstat(filepath.Join(r.dir, name))
		if err != nil {
			return nil, 0, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, 0, fmt.Errorf("%w: %s", ErrUntrustedSegment, name)
		}
		ct, ok := creationTime(name)
		if !ok {
			return nil, 0, fmt.Errorf("%w: %s", ErrUntrustedSegment, name)
		}
		segs = append(segs, segInfo{name: name, size: info.Size(), creation: ct})
		total += info.Size()
	}
	return segs, total, nil
}

// reconcileLocked deletes segments older than the TTL window (closing the active
// segment first if it expired) and evicts the oldest whole segments until
// total+planned fits under the cap. It is used by both Append (planned>0) and
// Sweep (planned=0), so the cap holds even between sweeps.
func (r *Recorder) reconcileLocked(ctx context.Context, now time.Time, planned int64) error {
	cutoff := now.Add(-r.ttl)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		segs, total, err := r.scanLocked()
		if err != nil {
			return err
		}
		expired := false
		for _, s := range segs {
			if !s.creation.Before(cutoff) {
				continue
			}
			if s.active {
				if err := r.closeActiveLocked(); err != nil {
					return err
				}
			}
			if err := os.Remove(filepath.Join(r.dir, s.name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			expired = true
		}
		if expired {
			continue
		}
		if total+planned <= r.maxTotal {
			return nil
		}
		victim := -1
		for i := range segs {
			if segs[i].active {
				continue
			}
			if victim < 0 || segs[i].creation.Before(segs[victim].creation) {
				victim = i
			}
		}
		if victim >= 0 {
			if err := os.Remove(filepath.Join(r.dir, segs[victim].name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		// Only the active segment remains; rotate it so it becomes evictable.
		if r.f != nil && r.curSize > 0 {
			if err := r.rotateLocked(now); err != nil {
				return err
			}
			continue
		}
		return fmt.Errorf("%w: total=%d planned=%d cap=%d", ErrCapExceeded, total, planned, r.maxTotal)
	}
}

// rejectSymlinkComponents walks abs and its existing ancestors, refusing any
// symlink component (including abs itself).
func rejectSymlinkComponents(abs string) error {
	dir := abs
	for {
		fi, err := os.Lstat(dir)
		if err == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: symlink component %s", errUnsafe, dir)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

// ensurePrivate enforces private permissions on Linux: the directory 0700 and
// existing own segments 0600. A chmod failure is returned, not ignored. On other
// platforms permissions are advisory and skipped.
func ensurePrivate(dir string) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("diagnostics: chmod dir: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !isSegmentName(e.Name()) {
			continue
		}
		info, err := os.Lstat(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if info.Mode().Perm()&0o077 != 0 {
			if err := os.Chmod(filepath.Join(dir, e.Name()), 0o600); err != nil {
				return fmt.Errorf("diagnostics: chmod segment: %w", err)
			}
		}
	}
	return nil
}

// isSegmentName reports whether name matches diag-<digits>-<digits>.jsonl.
func isSegmentName(name string) bool {
	if !strings.HasPrefix(name, segmentPrefix) || !strings.HasSuffix(name, segmentSuffix) {
		return false
	}
	mid := strings.TrimSuffix(strings.TrimPrefix(name, segmentPrefix), segmentSuffix)
	parts := strings.Split(mid, "-")
	if len(parts) != 2 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return false
			}
		}
	}
	return true
}

// creationTime parses the unixnano creation stamp from a segment name.
func creationTime(name string) (time.Time, bool) {
	mid := strings.TrimSuffix(strings.TrimPrefix(name, segmentPrefix), segmentSuffix)
	i := strings.IndexByte(mid, '-')
	if i <= 0 {
		return time.Time{}, false
	}
	n, err := strconv.ParseInt(mid[:i], 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(0, n).UTC(), true
}

// encodeEvent sanitizes, caps and marshals one event to a single line ending in
// '\n'. If the combined fields exceed MaxEventBytes it shrinks the largest text
// (after redaction, so no secret prefix can leak) and sets Truncated.
func encodeEvent(ev Event) ([]byte, error) {
	ev = capFields(sanitizeEvent(ev))
	b, err := json.Marshal(ev)
	if err != nil {
		return nil, err
	}
	for len(b)+1 > MaxEventBytes {
		ev.Truncated = true
		if !shrinkOnce(&ev) {
			switch {
			case ev.Meta != nil:
				ev.Meta = nil
			case ev.Content != nil:
				ev.Content = nil
			default:
				return nil, fmt.Errorf("%w: cannot bound event", ErrEventTooLarge)
			}
		}
		if b, err = json.Marshal(ev); err != nil {
			return nil, err
		}
	}
	return append(b, '\n'), nil
}

// shrinkOnce halves the largest remaining text field or trims buttons. It
// returns false when there is nothing left to shrink.
func shrinkOnce(ev *Event) bool {
	if ev.Content == nil {
		return false
	}
	c := ev.Content
	if len(c.Buttons) > 8 {
		c.Buttons = c.Buttons[:len(c.Buttons)/2]
		return true
	}
	quoteLen := 0
	if c.Quote != nil {
		quoteLen = len(c.Quote.Text)
	}
	switch {
	case len(c.Text) >= len(c.Caption) && len(c.Text) >= quoteLen && len(c.Text) > 0:
		c.Text, _ = cutString(c.Text, len(c.Text)/2)
		return true
	case len(c.Caption) >= quoteLen && len(c.Caption) > 0:
		c.Caption, _ = cutString(c.Caption, len(c.Caption)/2)
		return true
	case c.Quote != nil && len(c.Quote.Text) > 0:
		c.Quote.Text, _ = cutString(c.Quote.Text, len(c.Quote.Text)/2)
		return true
	}
	return false
}
