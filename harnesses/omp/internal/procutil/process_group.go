//go:build unix

package procutil

import (
	"os"
	"os/exec"
	"syscall"
)

// ConfigureProcessGroup starts command in its own process group, so the
// signals below reach every process it spawns.
func ConfigureProcessGroup(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// TerminateProcessGroup terminates the process group.
func TerminateProcessGroup(process *os.Process) error {
	return syscall.Kill(-process.Pid, syscall.SIGTERM)
}

// KillProcessGroup kills the process group.
func KillProcessGroup(process *os.Process) error {
	return syscall.Kill(-process.Pid, syscall.SIGKILL)
}
