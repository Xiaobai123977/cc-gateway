//go:build !windows

package tray

import (
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"runtime"
)

// OpenURL opens an http(s) dashboard URL with the platform opener. The
// command is not waited on, so a slow browser never blocks the gateway.
func OpenURL(address string) error {
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("invalid dashboard address")
	}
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
