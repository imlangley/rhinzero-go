//go:build !windows

package proctree

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return
	}
}

// TestConfigureKillsGrandchild proves the process-group path on !windows with
// the same re-exec self helper used on Windows. No skip on Unix CI.
func TestConfigureKillsGrandchild(t *testing.T) {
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
		var exitErr *exec.ExitError
		if !errors.Is(err, context.Canceled) && !errors.As(err, &exitErr) {
			t.Fatalf("Wait error = %v, want context.Canceled or ExitError", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return after cancel")
	}
	assertHeartbeatStable(t, beat, 600*time.Millisecond)
}

// TestStubbornHelperProcess is the Unix-only SIGTERM-ignoring child.
func TestStubbornHelperProcess(t *testing.T) {
	if os.Getenv(helperVar) != "stubborn" {
		return
	}
	signal.Ignore(syscall.SIGTERM)
	path := os.Getenv(heartbeatVar)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for range ticker.C {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
		if err != nil {
			return
		}
		_, _ = f.Write([]byte{'x'})
		_ = f.Close()
	}
}

func TestConfigureEscalatesToSIGKILL(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStubbornHelperProcess$")
	cmd.Env = append(os.Environ(),
		helperVar+"=stubborn",
		heartbeatVar+"="+filepath.Join(dir, "heartbeat"),
	)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	Configure(cmd, 100*time.Millisecond)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	beat := filepath.Join(dir, "heartbeat")
	waitHeartbeat(t, beat, 3)
	cancel()
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case err := <-waited:
		var exitErr *exec.ExitError
		if !errors.Is(err, context.Canceled) && !errors.As(err, &exitErr) {
			t.Fatalf("Wait error = %v, want context.Canceled or ExitError", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SIGTERM-ignoring child survived the grace period")
	}
	assertHeartbeatStable(t, beat, 600*time.Millisecond)
}
