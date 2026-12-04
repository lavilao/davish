//go:build !windows && !linux

package conn

import (
	"os/exec"
	"syscall"
)

// ensureSubreaper does nothing here: macOS and the BSDs hand an orphan to
// launchd or init, which collects it, so a killed group leaves no zombie
// behind for us to reap.
func ensureSubreaper() {}

// killGroup ends every process in the command's group.
func killGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) //nolint:errcheck,gosec // the group may be gone already
}
