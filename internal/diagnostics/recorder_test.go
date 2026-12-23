package diagnostics

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/observability"
)

func listSegments(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if isSegmentName(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}

func dirBytes(t *testing.T, dir string) int64 {
	t.Helper()
	var total int64
	for _, n := range listSegments(t, dir) {
		if info, err := os.Stat(filepath.Join(dir, n)); err == nil {
			total += info.Size()
		}
	}
	return total
}

func TestAppendReadChronological(t *testing.T) {
	dir := t.TempDir()
	rec, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	base := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	chat, user, bot := observability.HashSender("chat1"), observability.HashSender("user1"), observability.HashSender("bot")
	if err := rec.Append(ctx, Event{Time: base, Type: "inbound", Chat: chat, Sender: user, RequestID: "m1", Command: ".ss", Content: &Content{Text: "hello"}}); err != nil {
		t.Fatal(err)
	}
	if err := rec.Append(ctx, Event{Time: base.Add(time.Second), Type: "outbound", Chat: chat, Sender: bot, RequestID: "m1", MessageID: "s1", Outcome: "sent", Content: &Content{Text: "world"}}); err != nil {
		t.Fatal(err)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}

	res, err := Read(ctx, dir, Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Events) != 2 {
		t.Fatalf("events = %d, want 2", len(res.Events))
	}
	if res.Events[0].Type != "inbound" || res.Events[1].Type != "outbound" {
		t.Fatalf("order = %q,%q", res.Events[0].Type, res.Events[1].Type)
	}
	if res.Events[1].MessageID != "s1" || res.Events[1].RequestID != "m1" {
		t.Fatalf("correlation lost: %+v", res.Events[1])
	}
	if res.Coverage.Valid != 2 || res.Coverage.Retained != 2 || res.Coverage.Returned != 2 {
		t.Fatalf("coverage valid=%d retained=%d returned=%d", res.Coverage.Valid, res.Coverage.Retained, res.Coverage.Returned)
	}
}

func TestTruncationFlag(t *testing.T) {
	dir := t.TempDir()
	rec, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	big := strings.Repeat("a", MaxEventBytes)
	if err := rec.Append(ctx, Event{Time: time.Now().UTC(), Type: "inbound", Content: &Content{Text: big}}); err != nil {
		t.Fatal(err)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	names := listSegments(t, dir)
	if len(names) != 1 {
		t.Fatalf("segments = %v", names)
	}
	info, err := os.Stat(filepath.Join(dir, names[0]))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > MaxEventBytes {
		t.Fatalf("segment size %d exceeds cap %d", info.Size(), MaxEventBytes)
	}
	res, err := Read(ctx, dir, Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Events) != 1 || !res.Events[0].Truncated {
		t.Fatalf("expected one truncated event, got %+v", res.Events)
	}
}

// TestAppendEnforcesCapWithoutSweep proves the total cap holds after every write
// even when Sweep is never called.
func TestAppendEnforcesCapWithoutSweep(t *testing.T) {
	dir := t.TempDir()
	rec, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	rec.maxSegment = 800
	rec.maxTotal = 1500
	ctx := context.Background()
	text := strings.Repeat("x", 200)
	for i := 0; i < 40; i++ {
		if err := rec.Append(ctx, Event{Time: time.Now().UTC(), Type: "inbound", Content: &Content{Text: text}}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
		if total := dirBytes(t, dir); total > rec.maxTotal {
			t.Fatalf("cap exceeded at append %d: %d > %d", i, total, rec.maxTotal)
		}
	}
	if total := dirBytes(t, dir); total > rec.maxTotal {
		t.Fatalf("cap exceeded without sweep: %d > %d", total, rec.maxTotal)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSweepIdleTTL(t *testing.T) {
	dir := t.TempDir()
	rec, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-8 * 24 * time.Hour)
	rec.now = func() time.Time { return old }
	ctx := context.Background()
	if err := rec.Append(ctx, Event{Type: "inbound"}); err != nil {
		t.Fatal(err)
	}
	// No further writes: Sweep alone must expire the active segment by creation.
	if err := rec.Sweep(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := listSegments(t, dir); len(got) != 0 {
		t.Fatalf("idle active segment not evicted: %v", got)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSweepCapEvictsOldest(t *testing.T) {
	dir := t.TempDir()
	rec, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	rec.maxSegment = 800
	rec.maxTotal = 1 << 20 // large while appending
	ctx := context.Background()
	text := strings.Repeat("x", 200)
	for i := 0; i < 40; i++ {
		if err := rec.Append(ctx, Event{Time: time.Now().UTC(), Type: "inbound", Content: &Content{Text: text}}); err != nil {
			t.Fatal(err)
		}
	}
	before := dirBytes(t, dir)
	if before <= 1500 {
		t.Fatalf("fixture did not exceed cap: %d", before)
	}
	rec.maxTotal = 1500
	if err := rec.Sweep(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if after := dirBytes(t, dir); after > rec.maxTotal {
		t.Fatalf("cap not enforced by sweep: %d > %d", after, rec.maxTotal)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCloseAndCancel(t *testing.T) {
	dir := t.TempDir()
	rec, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rec.Append(context.Background(), Event{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("append after close = %v, want ErrClosed", err)
	}
	rec2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rec2.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := rec2.Append(ctx, Event{}); err == nil {
		t.Fatal("append with canceled context succeeded")
	}
}

func TestOpenRejectsSymlinkDir(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := Open(link); err == nil {
		t.Fatal("Open accepted a symlink directory")
	}
}

func TestOpenRejectsAncestorSymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := Open(filepath.Join(link, "child")); err == nil {
		t.Fatal("Open accepted a path under a symlink ancestor")
	}
}

func TestAppendWriteErrorReturnsError(t *testing.T) {
	dir := t.TempDir()
	rec, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	ctx := context.Background()
	if err := rec.Append(ctx, Event{Type: "inbound"}); err != nil {
		t.Fatal(err)
	}
	// Simulate an underlying write failure by closing the active handle.
	if err := rec.f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rec.Append(ctx, Event{Type: "inbound"}); err == nil {
		t.Fatal("write error was not propagated")
	}
}

func TestOpenRejectsFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(file); err == nil {
		t.Fatal("Open accepted a regular file as the directory")
	}
}

func TestPrivatePermsLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("permission enforcement is Linux-only")
	}
	base := t.TempDir()
	dir := filepath.Join(base, "diag")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	seg := filepath.Join(dir, "diag-1-0.jsonl")
	if err := os.WriteFile(seg, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	dfi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if dfi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("dir not private: mode=%v", dfi.Mode().Perm())
	}
	sfi, err := os.Stat(seg)
	if err != nil {
		t.Fatal(err)
	}
	if sfi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("segment not private: mode=%v", sfi.Mode().Perm())
	}
}

func TestUntrustedSymlinkFailsSafe(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.jsonl")
	if err := os.WriteFile(target, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "diag-2-0.jsonl")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	rec, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	err = rec.Append(context.Background(), Event{Type: "inbound", Content: &Content{Text: "x"}})
	if !errors.Is(err, ErrUntrustedSegment) {
		t.Fatalf("append with untrusted own-name symlink = %v, want ErrUntrustedSegment", err)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("symlink removed: %v", err)
	}
}
