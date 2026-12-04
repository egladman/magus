//go:build unix

package sessions

import (
	"os/exec"
	"syscall"
)

// POSIX process groups require unix. js/wasm, wasip1 and plan9 also lack them.

// killGroup makes cmd killable as a whole process TREE rather than as one process.
//
// Setpgid puts the child in a group of its own, and Cancel then signals the negative pid,
// which is that whole group. Without both, the deadline reaches the direct child only and
// anything it backgrounded survives holding the output pipe, which is what kept Wait
// blocked forever; adapter.go's runAdapter has the full account.
func killGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
