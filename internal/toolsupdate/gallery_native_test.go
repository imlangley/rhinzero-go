package toolsupdate

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// TestGalleryNativeUpdate is opt-in and uses an isolated stage, never the live
// tool. It proves the real Codeberg release flow: checksum, smoke test,
// promotion and a repeat up-to-date check.
func TestGalleryNativeUpdate(t *testing.T) {
	stage := os.Getenv("RHIN_GALLERY_UPDATE_STAGE")
	if stage == "" {
		t.Skip("requires RHIN_GALLERY_UPDATE_STAGE")
	}
	if runtime.GOOS == "windows" {
		t.Skip("POSIX seed script; run the Linux test binary")
	}
	if !filepath.IsAbs(stage) || filepath.Base(stage) != "gallery-managed-bin" {
		t.Fatal("stage must be an absolute isolated gallery-managed-bin directory")
	}
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(stage, ToolGalleryDL)
	seed := "#!/bin/sh\nprintf '1.32.21\\n'\n"
	if err := os.WriteFile(path, []byte(seed), 0o700); err != nil {
		t.Fatal(err)
	}
	u := New(Options{BinDir: stage, GalleryDLBinary: path, Logger: slog.New(slog.NewJSONHandler(os.Stdout, nil))})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	res, err := u.Update(ctx, ToolGalleryDL)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if !res.Updated || res.From != "1.32.21" || res.To == "" || res.Path != path {
		t.Fatalf("unexpected result: %+v", res)
	}
	t.Logf("verified managed update: from=%s to=%s path=%s", res.From, res.To, path)
	res, err = u.Update(ctx, ToolGalleryDL)
	if err != nil || !res.Skipped || res.Reason != "up_to_date" {
		t.Fatalf("repeat check: %+v %v", res, err)
	}
}
