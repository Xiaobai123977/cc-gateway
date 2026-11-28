//go:build !windows

package subprocess

import (
	"os/exec"
	"sync"
	"syscall"
)

func Shell(command string) *exec.Cmd { return exec.Command("sh", "-c", command) }

func startTree(cmd *exec.Cmd) (func(), error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return sync.OnceFunc(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }), nil
}
