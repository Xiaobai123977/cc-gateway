//go:build !windows

package subprocess

import (
	"os/exec"
	"sync"
	"syscall"
)

// StartTree starts cmd in its own process group. The returned stop function is
// idempotent and sends SIGKILL to the entire process group.
func StartTree(cmd *exec.Cmd) (func(), error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	pid := cmd.Process.Pid
	return sync.OnceFunc(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) }), nil
}
