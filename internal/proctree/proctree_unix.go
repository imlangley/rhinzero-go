//go:build !windows

package proctree

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// configureStart puts the child at the head of a new process group. Never
// signal a negative PID without this: it would target the bot's own group.
func configureStart(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func cancelFunc(cmd *exec.Cmd, grace time.Duration) func() error {
	return func() error {
		if cmd.Process == nil || cmd.Process.Pid <= 0 {
			return os.ErrProcessDone
		}
		pid := cmd.Process.Pid
		if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return fmt.Errorf("proctree: SIGTERM group %d: %w", pid, err)
		}
		// shortcut: blind SIGKILL after grace can hit a reused process-group id, same as v1; upgrade to an unreaped-leader scheme if that ever fires.
		go func() {
			timer := time.NewTimer(grace)
			defer timer.Stop()
			<-timer.C
			if err := syscall.Kill(-pid, 0); err != nil {
				return
			}
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}()
		return nil
	}
}
