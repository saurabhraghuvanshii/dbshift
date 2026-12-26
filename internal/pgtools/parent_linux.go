package pgtools

import (
	"os/exec"
	"syscall"
)

// dieWithParent keeps a program from working on after DBShift was killed.
func dieWithParent(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
