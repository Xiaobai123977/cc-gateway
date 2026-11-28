//go:build !windows

package runner

import (
	"os/exec"
	"syscall"
)

const sdkInterrupt = false

func resolve(path string) (string, error) {
	if path == "" {
		path = "claude"
	}
	return exec.LookPath(path)
}

func configureProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func softStop(cmd *exec.Cmd) { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGINT) }
func hardStop(cmd *exec.Cmd) { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
