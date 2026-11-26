package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestBootStartsToolAutoUpdate proves the boot hook: with a tool's auto-update
// on, Boot builds and starts the updater; Shutdown then stops it cleanly.
func TestBootStartsToolAutoUpdate(t *testing.T) {
	env := testEnv(t)
	env.YTDLPAutoUpdate = true
	env.GalleryDLAutoUpdate = false
	env.YTDLPAutoUpdateInitialSeconds = 3600 // never fires inside the test
	env.ToolBinDir = t.TempDir()
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", TempRoot: filepath.Join(env.AuthDir, "tmp")})

	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	if a.toolUpdater == nil {
		t.Fatal("Boot did not start the tool updater while auto-update was on")
	}
	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

// TestToolAutoUpdateDisabledStaysNil proves the env gate: both off -> no
// updater, so Boot and Shutdown never touch one.
func TestToolAutoUpdateDisabledStaysNil(t *testing.T) {
	env := testEnv(t)
	env.YTDLPAutoUpdate = false
	env.GalleryDLAutoUpdate = false
	a := New(Options{Env: env, SkipWhatsApp: true, BindAddr: "127.0.0.1:0", TempRoot: filepath.Join(env.AuthDir, "tmp")})

	if err := a.Boot(context.Background()); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	if a.toolUpdater != nil {
		t.Fatal("auto-update off must leave the tool updater nil")
	}
	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

// TestInitialDelayClamp proves huge values (either sign) cannot overflow the
// duration and that any negative selects a negative sentinel for the default.
func TestInitialDelayClamp(t *testing.T) {
	maxInt := int(^uint(0) >> 1)
	minInt := -maxInt - 1
	if got := initialDelay(maxInt); got != maxInitialSeconds*time.Second {
		t.Fatalf("max clamp = %v, want %v", got, maxInitialSeconds*time.Second)
	}
	if got := initialDelay(minInt); got != -time.Second {
		t.Fatalf("min sentinel = %v, want -1s", got)
	}
	if got := initialDelay(-1); got != -time.Second {
		t.Fatalf("negative sentinel = %v, want -1s", got)
	}
	if got := initialDelay(0); got != 0 {
		t.Fatalf("zero = %v, want 0", got)
	}
	if got := initialDelay(120); got != 120*time.Second {
		t.Fatalf("normal = %v", got)
	}
}
