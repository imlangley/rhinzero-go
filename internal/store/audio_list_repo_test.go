// audio_list_repo_test.go — v1 Data.audio persistence, bounded and atomic.
package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestAudioListAppendSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "audio.sqlite")
	db, err := Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.AppendAudioURL(ctx, WelcomeAudioList, "https://cdn.example/welcome.mp3"); err != nil {
		t.Fatalf("append welcome: %v", err)
	}
	if err := db.AppendAudioURL(ctx, LeaveAudioList, "https://cdn.example/leave.mp3"); err != nil {
		t.Fatalf("append leave: %v", err)
	}
	for _, bad := range []struct {
		list, url string
		want      error
	}{
		{"menu", "https://cdn.example/x.mp3", ErrAudioListInvalid},
		{"", "https://cdn.example/x.mp3", ErrAudioListInvalid},
		{WelcomeAudioList, "", ErrAudioURLInvalid},
		{WelcomeAudioList, "ftp://cdn.example/x.mp3", ErrAudioURLInvalid},
		{WelcomeAudioList, "https://user:pass@cdn.example/x.mp3", ErrAudioURLInvalid},
		{WelcomeAudioList, "https://cdn.example/x.mp3 bad", ErrAudioURLInvalid},
	} {
		if err := db.AppendAudioURL(ctx, bad.list, bad.url); !errors.Is(err, bad.want) {
			t.Fatalf("append(%q,%q) err = %v, want %v", bad.list, bad.url, err, bad.want)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	db, err = Open(ctx, Options{AppDataPath: path})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db.Close()
	welcome, err := db.ListAudioURLs(ctx, WelcomeAudioList)
	if err != nil || len(welcome) != 1 || welcome[0] != "https://cdn.example/welcome.mp3" {
		t.Fatalf("welcome after reopen = %v, err = %v", welcome, err)
	}
	leave, err := db.ListAudioURLs(ctx, LeaveAudioList)
	if err != nil || len(leave) != 1 || leave[0] != "https://cdn.example/leave.mp3" {
		t.Fatalf("leave after reopen = %v, err = %v", leave, err)
	}
}

func TestAudioListCapIsAtomic(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, Options{AppDataPath: filepath.Join(t.TempDir(), "cap.sqlite")})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	for i := 0; i < MaxAudioListEntries; i++ {
		if err := db.AppendAudioURL(ctx, WelcomeAudioList, "https://cdn.example/a.mp3"); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	if err := db.AppendAudioURL(ctx, WelcomeAudioList, "https://cdn.example/over.mp3"); !errors.Is(err, ErrAudioListFull) {
		t.Fatalf("append past cap err = %v, want ErrAudioListFull", err)
	}
	got, err := db.ListAudioURLs(ctx, WelcomeAudioList)
	if err != nil || len(got) != MaxAudioListEntries {
		t.Fatalf("list = %d rows, err = %v, want %d", len(got), err, MaxAudioListEntries)
	}
}

func TestAudioListDeleteExactDuplicatesAndClear(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, Options{AppDataPath: filepath.Join(t.TempDir(), "delete.sqlite")})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	const first = "https://cdn.example/a.mp3"
	const second = "https://cdn.example/b.mp3"
	const leaveURL = "https://cdn.example/leave.mp3"
	for _, url := range []string{first, second, first} {
		if err := db.AppendAudioURL(ctx, WelcomeAudioList, url); err != nil {
			t.Fatalf("append welcome %s: %v", url, err)
		}
	}
	if err := db.AppendAudioURL(ctx, LeaveAudioList, leaveURL); err != nil {
		t.Fatalf("append leave: %v", err)
	}
	got, err := db.ListAudioURLs(ctx, WelcomeAudioList)
	if err != nil || len(got) != 3 || got[0] != first || got[1] != second || got[2] != first {
		t.Fatalf("insertion order = %v, err = %v", got, err)
	}

	removed, err := db.DeleteAudioURLs(ctx, WelcomeAudioList, first)
	if err != nil || removed != 2 {
		t.Fatalf("delete duplicates: removed=%d err=%v, want 2", removed, err)
	}
	got, err = db.ListAudioURLs(ctx, WelcomeAudioList)
	if err != nil || len(got) != 1 || got[0] != second {
		t.Fatalf("after delete = %v, err = %v", got, err)
	}
	removed, err = db.DeleteAudioURLs(ctx, WelcomeAudioList, "https://cdn.example/missing.mp3")
	if err != nil || removed != 0 {
		t.Fatalf("delete missing: removed=%d err=%v, want 0", removed, err)
	}
	if removed, err := db.DeleteAudioURLs(ctx, "menu", first); !errors.Is(err, ErrAudioListInvalid) || removed != 0 {
		t.Fatalf("delete bad list: removed=%d err=%v", removed, err)
	}
	if removed, err := db.DeleteAudioURLs(ctx, WelcomeAudioList, "ftp://cdn.example/x.mp3"); !errors.Is(err, ErrAudioURLInvalid) || removed != 0 {
		t.Fatalf("delete bad URL: removed=%d err=%v", removed, err)
	}

	removed, err = db.ClearAudioList(ctx, WelcomeAudioList)
	if err != nil || removed != 1 {
		t.Fatalf("clear welcome: removed=%d err=%v, want 1", removed, err)
	}
	welcome, err := db.ListAudioURLs(ctx, WelcomeAudioList)
	if err != nil || len(welcome) != 0 {
		t.Fatalf("welcome after clear = %v, err = %v", welcome, err)
	}
	leave, err := db.ListAudioURLs(ctx, LeaveAudioList)
	if err != nil || len(leave) != 1 || leave[0] != leaveURL {
		t.Fatalf("leave list changed: %v, err = %v", leave, err)
	}
}
