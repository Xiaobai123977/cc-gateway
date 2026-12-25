//go:build !windows

package runner

import (
	"fmt"
	"os/exec"
	"syscall"
)

func resolveCommand(argv []string) (string, []string, error) {
	found, err := exec.LookPath(argv[0])
	if err != nil {
		return "", nil, fmt.Errorf("locate ACP agent %q: %w", argv[0], err)
	}
	return found, argv[1:], nil
}

func configureProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func softStop(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
	}
}

func hardStop(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
