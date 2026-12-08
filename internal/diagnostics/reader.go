package diagnostics

import (
	"bufio"
	"container/heap"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	maxGaps      = 50
	maxLineBytes = MaxEventBytes + 4096
)

// errQuery marks an invalid Query (negative limit, since after until).
var errQuery = errors.New("diagnostics: invalid query")

// Read scans the diagnostics directory read-only and returns the most recent
// matching events plus honest coverage metadata. It streams with bounded memory
// (no full-history accumulation), works while a writer is active, never boots
// the app, reads env/config/session state or contacts the network, and never
// treats a partial tail or invalid JSON as valid history. Every returned event is
// re-sanitized so a tampered or hand-edited segment cannot leak a known secret.
func Read(ctx context.Context, path string, q Query) (*Result, error) {
	return readAt(ctx, path, q, time.Now())
}

func readAt(ctx context.Context, path string, q Query, now time.Time) (*Result, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: empty directory", errUnsafe)
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && q.Since.After(q.Until) {
		return nil, fmt.Errorf("%w: since is after until", errQuery)
	}
	if q.Limit < 0 {
		return nil, fmt.Errorf("%w: negative limit", errQuery)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := rejectSymlinkComponents(abs); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(abs)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s is a symlink", errUnsafe, abs)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%w: %s is not a directory", errUnsafe, abs)
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !isSegmentName(e.Name()) {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names) // diag-<unixnano>-... sorts chronologically

	limit := q.Limit
	if limit == 0 {
		limit = DefaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	cutoff := now.Add(-DefaultTTL)

	cov := Coverage{CapBytes: DefaultTotalBytes, TTL: DefaultTTL}
	h := &eventHeap{}
	heap.Init(h)
	var seq int64
	var retained int
	var retainedFrom, retainedTo time.Time
	var matching int

	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := filepath.Join(abs, name)
		info, err := os.Lstat(p)
		if err != nil {
			cov.Gaps = addGap(cov.Gaps, name+": stat unavailable")
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			cov.Gaps = addGap(cov.Gaps, name+": unsafe segment omitted")
			continue // reject untrusted own-named entries on read
		}
		cov.Segments++
		cov.TotalBytes += info.Size()
		onEvent := func(ev Event) {
			seq++
			cov.Valid++
			if ev.Time.Before(cutoff) {
				return // expired, not retained/shown
			}
			retained++
			if retainedFrom.IsZero() || ev.Time.Before(retainedFrom) {
				retainedFrom = ev.Time
			}
			if ev.Time.After(retainedTo) {
				retainedTo = ev.Time
			}
			if !q.Since.IsZero() && ev.Time.Before(q.Since) {
				return
			}
			if !q.Until.IsZero() && ev.Time.After(q.Until) {
				return
			}
			if q.Chat != "" && ev.Chat != q.Chat {
				return
			}
			if q.Sender != "" && ev.Sender != q.Sender {
				return
			}
			matching++
			pushBounded(h, ev, seq, limit)
		}
		if err := readSegment(ctx, p, info.Size(), &cov, onEvent); err != nil {
			return nil, err
		}
	}
	cov.AtCap = cov.TotalBytes >= cov.CapBytes
	cov.Retained = retained
	cov.Matching = matching
	cov.Limited = matching > limit
	cov.From = retainedFrom
	cov.To = retainedTo

	selected := make([]hEntry, h.Len())
	for i := len(selected) - 1; i >= 0; i-- {
		selected[i] = heap.Pop(h).(hEntry)
	}
	sort.Slice(selected, func(i, j int) bool { return entryLess(selected[i], selected[j]) })
	events := make([]Event, len(selected))
	for i, e := range selected {
		events[i] = sanitizeEvent(e.ev)
		if events[i].Truncated {
			cov.Truncated++
		}
	}
	cov.Returned = len(events)
	return &Result{Events: events, Coverage: cov}, nil
}

// readSegment parses one segment snapshot (bounded to size) and calls onEvent for
// each well-formed event. A segment whose last snapshot byte is not '\n' has a
// partial tail: its final token is discarded (not counted). Invalid JSON, unknown
// fields, missing/unknown Type and oversized lines become gaps.
func readSegment(ctx context.Context, path string, size int64, cov *Coverage, onEvent func(Event)) error {
	f, err := os.Open(path)
	if err != nil {
		cov.Gaps = addGap(cov.Gaps, fmt.Sprintf("%s: open: %v", filepath.Base(path), err))
		return nil
	}
	defer f.Close()

	partial := false
	if size > 0 {
		var b [1]byte
		if _, err := f.ReadAt(b[:], size-1); err != nil {
			partial = true // snapshot changed under us; distrust the tail
			cov.Gaps = addGap(cov.Gaps, fmt.Sprintf("%s: snapshot changed", filepath.Base(path)))
		} else if b[0] != '\n' {
			partial = true
		}
	}

	sc := bufio.NewScanner(io.NewSectionReader(f, 0, size))
	sc.Buffer(make([]byte, 0, 64<<10), maxLineBytes)
	lineNo := 0
	var pending string
	havePending := false
	flush := func() { processLine(pending, lineNo, path, cov, onEvent) }
	for sc.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if havePending {
			flush()
		}
		pending = sc.Text()
		havePending = true
		lineNo++
	}
	if scanErr := sc.Err(); scanErr != nil {
		// pending is a complete line (it had a newline); the oversized/unread
		// tail is the partial part, so do not discard the pending line.
		if havePending {
			flush()
		}
		cov.PartialTail = true
		cov.Gaps = addGap(cov.Gaps, fmt.Sprintf("%s: scan: %v", filepath.Base(path), scanErr))
		return nil
	}
	if havePending {
		if partial {
			cov.PartialTail = true
			cov.Gaps = addGap(cov.Gaps, fmt.Sprintf("%s: partial tail (no newline) not counted", filepath.Base(path)))
		} else {
			flush()
		}
	}
	return nil
}

func processLine(line string, lineNo int, path string, cov *Coverage, onEvent func(Event)) {
	if strings.TrimSpace(line) == "" {
		return
	}
	var ev Event
	dec := json.NewDecoder(strings.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ev); err != nil {
		cov.Gaps = addGap(cov.Gaps, fmt.Sprintf("%s:%d invalid json", filepath.Base(path), lineNo))
		return
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		cov.Gaps = addGap(cov.Gaps, fmt.Sprintf("%s:%d trailing data", filepath.Base(path), lineNo))
		return
	}
	if ev.Time.IsZero() {
		cov.Gaps = addGap(cov.Gaps, fmt.Sprintf("%s:%d missing timestamp", filepath.Base(path), lineNo))
		return
	}
	if ev.Type != "inbound" && ev.Type != "outbound" && ev.Type != "runtime" {
		cov.Gaps = addGap(cov.Gaps, fmt.Sprintf("%s:%d unknown type", filepath.Base(path), lineNo))
		return
	}
	onEvent(ev)
}

func addGap(gaps []string, msg string) []string {
	if len(gaps) > maxGaps {
		return gaps
	}
	if len(gaps) == maxGaps {
		return append(gaps, "... (more gaps truncated)")
	}
	return append(gaps, msg)
}

// hEntry carries a read-order tie-breaker so equal timestamps stay deterministic.
type hEntry struct {
	ev  Event
	seq int64
}

func entryLess(a, b hEntry) bool {
	if a.ev.Time.Equal(b.ev.Time) {
		return a.seq < b.seq
	}
	return a.ev.Time.Before(b.ev.Time)
}

// eventHeap is a min-heap of the most recent entries, bounded to the read limit.
type eventHeap []hEntry

func (h eventHeap) Len() int           { return len(h) }
func (h eventHeap) Less(i, j int) bool { return entryLess(h[i], h[j]) }
func (h eventHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *eventHeap) Push(x any)        { *h = append(*h, x.(hEntry)) }
func (h *eventHeap) Pop() any {
	old := *h
	n := len(old)
	e := old[n-1]
	*h = old[:n-1]
	return e
}

func pushBounded(h *eventHeap, ev Event, seq int64, limit int) {
	if h.Len() < limit {
		heap.Push(h, hEntry{ev: ev, seq: seq})
		return
	}
	if h.Len() == 0 {
		return
	}
	if entryLess((*h)[0], hEntry{ev: ev, seq: seq}) {
		heap.Pop(h)
		heap.Push(h, hEntry{ev: ev, seq: seq})
	}
}
