// Package proctree installs tree-wide cancellation on os/exec commands.
//
// exec.CommandContext cancels only the direct child by default. Downloaders
// and ffmpeg spawn helpers that would otherwise survive as orphans; Configure
// replaces the command's Cancel hook with a whole-process-tree kill.
package proctree

import (
	"os/exec"
	"time"
)

// DefaultGrace matches v1: a SIGTERM-first Unix kill waits 3s before SIGKILL.
const DefaultGrace = 3 * time.Second

// Configure must be called after exec.CommandContext and before Start. It
// replaces cmd.Cancel with a tree kill and bounds Wait so inherited pipes
// cannot hold the caller forever. A grace <= 0 selects DefaultGrace.
func Configure(cmd *exec.Cmd, grace time.Duration) {
	if cmd == nil {
		return
	}
	if grace <= 0 {
		grace = DefaultGrace
	}
	configureStart(cmd)
	cmd.Cancel = cancelFunc(cmd, grace)
	cmd.WaitDelay = grace + 5*time.Second
}
