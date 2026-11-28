//go:build windows

package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"cc-gateway/internal/subprocess"
)

// Windows cannot send os.Interrupt to another process. Claude's SDK control
// message provides interruption even when the daemon has no console.
const sdkInterrupt = true

func resolve(path string) (string, error) {
	if path == "" {
		path = "claude"
	}
	found, err := exec.LookPath(path)
	if err != nil {
		return "", err
	}
	if strings.EqualFold(filepath.Ext(found), ".exe") {
		return found, nil
	}
	native := filepath.Join(filepath.Dir(found), "node_modules", "@anthropic-ai", "claude-code", "bin", "claude.exe")
	if info, err := os.Stat(native); err == nil && !info.IsDir() {
		return native, nil
	}
	return "", fmt.Errorf("could not locate native Claude executable for %s; set --claude to claude.exe", found)
}

func configureProcess(cmd *exec.Cmd) { subprocess.HideWindow(cmd) }
func softStop(*exec.Cmd)             {}
func hardStop(cmd *exec.Cmd)         { _ = cmd.Process.Kill() }
