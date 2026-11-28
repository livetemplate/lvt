package testing

import (
	"os/exec"
	"syscall"
)

// setServerProcAttr makes the kernel kill the server when the test process
// dies, which covers a `go test -timeout` panic where t.Cleanup never runs.
func setServerProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
