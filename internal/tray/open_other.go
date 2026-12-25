//go:build !windows

package tray

import (
	"fmt"
	"os/exec"
	"runtime"
)

// OpenURL opens a dashboard URL with the platform opener. The command is not
// waited on, so a slow browser never blocks the gateway.
func OpenURL(address string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	cmd := exec.Command(opener, address)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("open dashboard: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
