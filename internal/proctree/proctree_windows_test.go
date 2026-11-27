//go:build windows

package proctree

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func killPIDFile(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return
	}
	kill := exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/T", "/F")
	_ = kill.Run()
}

func requireTaskkill(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("taskkill"); err != nil {
		t.Skip("taskkill not found on this host; cannot assert a Windows tree kill")
	}
}

func TestConfigureKillsGrandchild(t *testing.T) {
	requireTaskkill(t)
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := helperCommand(ctx, "parent", dir)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	Configure(cmd, 100*time.Millisecond)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { killPIDFile(filepath.Join(dir, "child.pid")) })

	beat := filepath.Join(dir, "heartbeat")
	waitHeartbeat(t, beat, 3)
	cancel()
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case err := <-waited:
		// taskkill /F makes the direct child exit non-zero; os/exec reports
		// ExitError. SystemExec joins ctx.Err() to keep timeout classification.
		var exitErr *exec.ExitError
		if !errors.Is(err, context.Canceled) && !errors.As(err, &exitErr) {
			t.Fatalf("Wait error = %v, want context.Canceled or ExitError", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return after cancel")
	}
	assertHeartbeatStable(t, beat, 600*time.Millisecond)
}

func TestDefaultCancelLeavesGrandchildAlive(t *testing.T) {
	requireTaskkill(t)
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := helperCommand(ctx, "parent", dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { killPIDFile(filepath.Join(dir, "child.pid")) })

	beat := filepath.Join(dir, "heartbeat")
	waitHeartbeat(t, beat, 3)
	cancel()
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case err := <-waited:
		_ = err // direct child killed by default Cancel exits non-zero
	case <-time.After(5 * time.Second):
		t.Fatal("direct child did not exit after cancel")
	}
	assertHeartbeatGrows(t, beat, heartbeatSize(beat), 600*time.Millisecond)
}

// assertHeartbeatGrows waits for a positive event with a bounded deadline.
func assertHeartbeatGrows(t *testing.T, path string, from int64, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		<-ticker.C
		if heartbeatSize(path) > from {
			return
		}
	}
	t.Fatalf("heartbeat stayed at %d bytes after the direct child died", from)
}
