package diagnostics

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/observability"
)

func writeSegment(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPartialTailAndInvalidPreserved(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	valid, err := json.Marshal(Event{Time: now, Type: "inbound", Content: &Content{Text: "ok"}})
	if err != nil {
		t.Fatal(err)
	}
	partial, err := json.Marshal(Event{Time: now, Type: "outbound", Content: &Content{Text: "partial"}})
	if err != nil {
		t.Fatal(err)
	}
	body := string(valid) + "\n" + `{"bad":` + "\n" + string(partial) // no trailing newline
	p := writeSegment(t, dir, "diag-100-0.jsonl", body)

	res, err := Read(context.Background(), dir, Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Events) != 1 || res.Events[0].Content.Text != "ok" {
		t.Fatalf("valid events = %+v", res.Events)
	}
	if !res.Coverage.PartialTail {
		t.Fatal("partial tail not flagged")
	}
	if res.Coverage.Valid != 1 {
		t.Fatalf("valid count = %d, want 1", res.Coverage.Valid)
	}
	if len(res.Coverage.Gaps) < 2 {
		t.Fatalf("gaps not recorded: %v", res.Coverage.Gaps)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("reader removed the segment: %v", err)
	}
}

func TestReadSkipsSymlink(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	valid, err := json.Marshal(Event{Time: now, Type: "inbound", Content: &Content{Text: "ok"}})
	if err != nil {
		t.Fatal(err)
	}
	writeSegment(t, dir, "diag-1-0.jsonl", string(valid)+"\n")
	target := filepath.Join(dir, "target.jsonl")
	if err := os.WriteFile(target, []byte(string(valid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "diag-2-0.jsonl")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	res, err := Read(context.Background(), dir, Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Events) != 1 {
		t.Fatalf("symlink was followed or counted: %+v", res.Events)
	}
	if len(res.Coverage.Gaps) == 0 {
		t.Fatal("unsafe segment omission was not reported")
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("symlink removed: %v", err)
	}
}

func TestReadFiltersAndLimit(t *testing.T) {
	dir := t.TempDir()
	rec, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	chatA, chatB, senderX := observability.HashSender("A"), observability.HashSender("B"), observability.HashSender("X")
	for i := 0; i < 5; i++ {
		ch := chatA
		if i%2 == 0 {
			ch = chatB
		}
		if err := rec.Append(ctx, Event{Time: base.Add(time.Duration(i) * time.Minute), Type: "inbound", Chat: ch, Sender: senderX}); err != nil {
			t.Fatal(err)
		}
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}

	res, err := Read(ctx, dir, Query{Chat: chatA})
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range res.Events {
		if ev.Chat != chatA {
			t.Fatalf("chat filter leaked %q", ev.Chat)
		}
	}
	if res.Coverage.Matching != 2 || res.Coverage.Returned != 2 {
		t.Fatalf("chat filter coverage matching=%d returned=%d", res.Coverage.Matching, res.Coverage.Returned)
	}

	res2, err := Read(ctx, dir, Query{Since: base.Add(time.Minute), Until: base.Add(3 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Events) != 3 {
		t.Fatalf("range returned %d, want 3", len(res2.Events))
	}

	res3, err := Read(ctx, dir, Query{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(res3.Events) != 2 || !res3.Coverage.Limited || res3.Coverage.Matching != 5 {
		t.Fatalf("limit result len=%d limited=%v matching=%d", len(res3.Events), res3.Coverage.Limited, res3.Coverage.Matching)
	}
	if !res3.Events[1].Time.Equal(base.Add(4 * time.Minute)) {
		t.Fatalf("limit kept wrong tail: %v", res3.Events[1].Time)
	}
}

func TestReadExpiredNotShown(t *testing.T) {
	dir := t.TempDir()
	rec, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := rec.Append(ctx, Event{Time: time.Now().UTC().Add(-8 * 24 * time.Hour), Type: "inbound", Content: &Content{Text: "old"}}); err != nil {
		t.Fatal(err)
	}
	if err := rec.Append(ctx, Event{Time: time.Now().UTC(), Type: "inbound", Content: &Content{Text: "new"}}); err != nil {
		t.Fatal(err)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	res, err := Read(ctx, dir, Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Events) != 1 || res.Events[0].Content.Text != "new" {
		t.Fatalf("expired event not filtered: %+v", res.Events)
	}
	if res.Coverage.Valid != 2 || res.Coverage.Retained != 1 {
		t.Fatalf("coverage valid=%d retained=%d, want 2/1", res.Coverage.Valid, res.Coverage.Retained)
	}
}

func TestReadBoundedLimitCoverage(t *testing.T) {
	dir := t.TempDir()
	rec, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	for i := 0; i < 10; i++ {
		if err := rec.Append(ctx, Event{Time: base.Add(time.Duration(i) * time.Minute), Type: "inbound", Content: &Content{Text: "e"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	res, err := Read(ctx, dir, Query{Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if res.Coverage.Valid != 10 || res.Coverage.Retained != 10 || res.Coverage.Matching != 10 {
		t.Fatalf("coverage valid=%d retained=%d matching=%d", res.Coverage.Valid, res.Coverage.Retained, res.Coverage.Matching)
	}
	if res.Coverage.Returned != 3 || !res.Coverage.Limited {
		t.Fatalf("returned=%d limited=%v", res.Coverage.Returned, res.Coverage.Limited)
	}
	if !res.Events[0].Time.Equal(base.Add(7*time.Minute)) || !res.Events[2].Time.Equal(base.Add(9*time.Minute)) {
		t.Fatalf("wrong most-recent window: %v..%v", res.Events[0].Time, res.Events[2].Time)
	}
}

func TestReadQueryValidation(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	if _, err := Read(context.Background(), dir, Query{Limit: -1}); err == nil {
		t.Fatal("negative limit accepted")
	}
	if _, err := Read(context.Background(), dir, Query{Since: now.Add(time.Hour), Until: now}); err == nil {
		t.Fatal("since after until accepted")
	}
}

func TestReadRejectsUnknownTypeAndFields(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	valid, err := json.Marshal(Event{Time: now, Type: "inbound", Content: &Content{Text: "ok"}})
	if err != nil {
		t.Fatal(err)
	}
	unknownType, _ := json.Marshal(map[string]any{"ts": now, "type": "bogus"})
	unknownField, _ := json.Marshal(map[string]any{"ts": now, "type": "inbound", "nope": 1})
	missingType, _ := json.Marshal(map[string]any{"ts": now})
	body := string(valid) + "\n" + string(unknownType) + "\n" + string(unknownField) + "\n" + string(missingType) + "\n"
	writeSegment(t, dir, "diag-1-0.jsonl", body)

	res, err := Read(context.Background(), dir, Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Events) != 1 || res.Coverage.Valid != 1 {
		t.Fatalf("invalid records counted: events=%d valid=%d", len(res.Events), res.Coverage.Valid)
	}
	if len(res.Coverage.Gaps) < 3 {
		t.Fatalf("gaps not recorded: %v", res.Coverage.Gaps)
	}
}

func TestReadPartialSnapshotOversizedLine(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	valid, err := json.Marshal(Event{Time: now, Type: "inbound", Content: &Content{Text: "ok"}})
	if err != nil {
		t.Fatal(err)
	}
	huge := strings.Repeat("a", maxLineBytes+100) // no trailing newline
	writeSegment(t, dir, "diag-1-0.jsonl", string(valid)+"\n"+huge)

	res, err := Read(context.Background(), dir, Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Events) != 1 || res.Coverage.Valid != 1 {
		t.Fatalf("pending valid line lost: events=%d valid=%d", len(res.Events), res.Coverage.Valid)
	}
	if !res.Coverage.PartialTail {
		t.Fatal("oversized tail not flagged")
	}
}

func TestReadSanitizesOnRead(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	raw, err := json.Marshal(Event{Time: now, Type: "inbound", Content: &Content{Text: "token=abc123secret"}})
	if err != nil {
		t.Fatal(err)
	}
	writeSegment(t, dir, "diag-1-0.jsonl", string(raw)+"\n")

	res, err := Read(context.Background(), dir, Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Events) != 1 {
		t.Fatalf("events = %d", len(res.Events))
	}
	if strings.Contains(res.Events[0].Content.Text, "abc123secret") {
		t.Fatalf("reader emitted a stored secret: %q", res.Events[0].Content.Text)
	}
}
