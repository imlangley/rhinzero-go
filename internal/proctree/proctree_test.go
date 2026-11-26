package proctree

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

const (
	helperVar    = "RHIN_PROCTREE_HELPER"
	heartbeatVar = "RHIN_PROCTREE_HEARTBEAT"
	childPIDVar  = "RHIN_PROCTREE_CHILD_PID"
)

// TestProctreeHelperProcess is inert unless re-executed as a helper. "parent"
// spawns a grandchild that appends one byte to the heartbeat every 50ms.
func TestProctreeHelperProcess(t *testing.T) {
	switch os.Getenv(helperVar) {
	case "":
		return
	case "grandchild":
		grandchildHelper()
	case "parent":
		child := exec.Command(os.Args[0], "-test.run=^TestProctreeHelperProcess$")
		child.Env = append(os.Environ(),
			helperVar+"=grandchild",
			heartbeatVar+"="+os.Getenv(heartbeatVar),
			childPIDVar+"="+os.Getenv(childPIDVar),
		)
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		_ = os.WriteFile(os.Getenv(childPIDVar), []byte(strconv.Itoa(child.Process.Pid)), 0600)
		time.Sleep(30 * time.Second) // helper lifetime only; no assertion depends on this
	}
	os.Exit(0)
}

func grandchildHelper() {
	path := os.Getenv(heartbeatVar)
	pidPath := os.Getenv(childPIDVar)
	if path == "" || pidPath == "" {
		return
	}
	_ = os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())), 0600)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case <-ticker.C:
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
			if err != nil {
				return
			}
			_, _ = f.Write([]byte{'x'})
			_ = f.Close()
		case <-deadline.C:
			return
		}
	}
}

func helperCommand(ctx context.Context, mode, dir string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProctreeHelperProcess$")
	cmd.Env = append(os.Environ(),
		helperVar+"="+mode,
		heartbeatVar+"="+filepath.Join(dir, "heartbeat"),
		childPIDVar+"="+filepath.Join(dir, "child.pid"),
	)
	return cmd
}

func heartbeatSize(path string) int64 {
	if info, err := os.Stat(path); err == nil {
		return info.Size()
	}
	return 0
}

// waitHeartbeat polls for a precondition instead of sleeping a fixed time.
func waitHeartbeat(t *testing.T, path string, want int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		if heartbeatSize(path) >= want {
			return
		}
		<-ticker.C
	}
	t.Fatalf("heartbeat never reached %d bytes", want)
}

// assertHeartbeatStable polls the whole observation window; any growth fails.
func assertHeartbeatStable(t *testing.T, path string, d time.Duration) {
	t.Helper()
	start := heartbeatSize(path)
	deadline := time.Now().Add(d)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		<-ticker.C
		if got := heartbeatSize(path); got != start {
			t.Fatalf("heartbeat grew after kill: %d -> %d", start, got)
		}
	}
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

// TestCancelInvalidProcess guards the pid <= 0 path: signalling group 0 would
// target the bot itself. Reaching the assertions proves the bot survived.
func TestCancelInvalidProcess(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmd  *exec.Cmd
	}{
		{"nil process", &exec.Cmd{}},
		{"zero pid", &exec.Cmd{Process: &os.Process{Pid: 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := cancelFunc(tc.cmd, 10*time.Millisecond)(); !errors.Is(err, os.ErrProcessDone) {
				t.Fatalf("cancel error = %v, want os.ErrProcessDone", err)
			}
		})
	}
}
