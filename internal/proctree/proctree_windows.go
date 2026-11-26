//go:build windows

package proctree

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// createNoWindow is Win32 CREATE_NO_WINDOW; syscall no longer exports it.
const createNoWindow = 0x08000000

// configureStart is a no-op on Windows: taskkill /T walks the tree by PID.
func configureStart(*exec.Cmd) {}

func cancelFunc(cmd *exec.Cmd, _ time.Duration) func() error {
	return func() error {
		if cmd.Process == nil || cmd.Process.Pid <= 0 {
			return os.ErrProcessDone
		}
		// Bound taskkill itself: os/exec waits for Cancel before Wait returns,
		// so an unbounded helper would defeat WaitDelay. Default Cancel kills
		// taskkill if it hangs; a failed/absent helper is not a cancellation error.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		kill := exec.CommandContext(ctx, "taskkill", "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F")
		kill.SysProcAttr = &syscall.SysProcAttr{
			HideWindow:    true,
			CreationFlags: createNoWindow,
		}
		_ = kill.Run()
		return nil
	}
}
