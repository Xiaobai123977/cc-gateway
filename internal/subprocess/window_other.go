//go:build !windows

package subprocess

import "os/exec"

func HideWindow(*exec.Cmd) {}
