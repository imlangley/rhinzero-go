// badword_repo_test.go — the global badword list through the real store:
// add/dedupe/delete/reopen, the rune bounds, and atomic cap enforcement.
package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestBadwordAddDedupDeleteReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bw.sqlite")
	db, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	// "b" is 1 rune → dropped; " bravo " is trimmed; "alpha" is deduped.
	added, err := db.AddBadwords(ctx, []string{"alpha", "alpha", "b", " bravo "})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if want := []string{"alpha", "bravo"}; !reflect.DeepEqual(added, want) {
		t.Fatalf("added = %v, want %v", added, want)
	}
	list, err := db.ListBadwords(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if want := []string{"alpha", "bravo"}; !reflect.DeepEqual(list, want) {
		t.Fatalf("list = %v, want %v", list, want)
	}

	// Re-adding is idempotent (no new rows, no error).
	if _, err := db.AddBadwords(ctx, []string{"alpha"}); err != nil {
		t.Fatalf("re-add: %v", err)
	}
	if got, _ := db.ListBadwords(ctx); len(got) != 2 {
		t.Fatalf("re-add changed list: %v", got)
	}

	if n, err := db.DeleteBadwords(ctx, []string{"alpha"}); err != nil || n != 1 {
		t.Fatalf("delete = (%d, %v), want (1, nil)", n, err)
	}
	if got, _ := db.ListBadwords(ctx); !reflect.DeepEqual(got, []string{"bravo"}) {
		t.Fatalf("after delete = %v", got)
	}

	// A sentinel row in an unrelated table must survive the reopen.
	if _, err := db.GetOrCreateProfile(ctx, "628100000001@s.whatsapp.net", "Keep"); err != nil {
		t.Fatalf("sentinel: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	reopened, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	if got, err := reopened.ListBadwords(ctx); err != nil || !reflect.DeepEqual(got, []string{"bravo"}) {
		t.Fatalf("reopened list = %v (err=%v)", got, err)
	}
	if _, err := reopened.GetProfile(ctx, "628100000001@s.whatsapp.net"); err != nil {
		t.Fatalf("sentinel row lost across reopen: %v", err)
	}
}

func TestBadwordBounds(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, Options{AppDataPath: filepath.Join(t.TempDir(), "bw.sqlite")})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	if _, ok := NormalizeBadword(strings.Repeat("a", MaxBadwordRunes)); !ok {
		t.Fatal("a word of exactly MaxBadwordRunes runes must be valid")
	}
	if _, ok := NormalizeBadword(strings.Repeat("a", MaxBadwordRunes+1)); ok {
		t.Fatal("a word over MaxBadwordRunes must be rejected")
	}
	if _, ok := NormalizeBadword("x"); ok {
		t.Fatal("a 1-rune word must be rejected")
	}

	// Only-invalid input is an error and writes nothing.
	if _, err := db.AddBadwords(ctx, []string{"x"}); !errors.Is(err, ErrBadwordInvalid) {
		t.Fatalf("invalid-only add = %v, want ErrBadwordInvalid", err)
	}
	if got, _ := db.ListBadwords(ctx); len(got) != 0 {
		t.Fatalf("invalid add wrote rows: %v", got)
	}
}

func TestBadwordCapIsAtomic(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, Options{AppDataPath: filepath.Join(t.TempDir(), "bw.sqlite")})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	// Fill to one under the cap.
	fill := make([]string, 0, MaxBadwords-1)
	for i := 0; i < MaxBadwords-1; i++ {
		fill = append(fill, fmt.Sprintf("w%04d", i))
	}
	if _, err := db.AddBadwords(ctx, fill); err != nil {
		t.Fatalf("fill: %v", err)
	}

	// First of the pair fits (reaches the cap), the second overflows → the whole
	// transaction rolls back, so no partial write lands.
	if _, err := db.AddBadwords(ctx, []string{"zz1", "zz2"}); !errors.Is(err, ErrBadwordFull) {
		t.Fatalf("overflow = %v, want ErrBadwordFull", err)
	}
	if got, err := db.ListBadwords(ctx); err != nil || len(got) != MaxBadwords-1 {
		t.Fatalf("partial write after overflow: count=%d err=%v", len(got), err)
	}
}
