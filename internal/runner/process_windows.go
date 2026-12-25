//go:build windows

package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"cc-gateway/internal/subprocess"
)

var npmShimPattern = regexp.MustCompile(`"%_prog%"\s+"%dp0%\\([^"]+)"\s+%\*`)

func resolveCommand(argv []string) (string, []string, error) {
	found, err := exec.LookPath(argv[0])
	if err != nil {
		return "", nil, fmt.Errorf("locate ACP agent %q: %w", argv[0], err)
	}
	ext := strings.ToLower(filepath.Ext(found))
	if ext == ".cmd" || ext == ".bat" {
		if nodeExe, script, ok := resolveNPMShim(found); ok {
			return nodeExe, append([]string{script}, argv[1:]...), nil
		}
		comspec := os.Getenv("ComSpec")
		if comspec == "" {
			comspec = "cmd.exe"
		}
		args := append([]string{"/D", "/S", "/C", found}, argv[1:]...)
		return comspec, args, nil
	}
	return found, argv[1:], nil
}

func resolveNPMShim(cmdPath string) (string, string, bool) {
	data, err := os.ReadFile(cmdPath)
	if err != nil {
		return "", "", false
	}
	match := npmShimPattern.FindStringSubmatch(string(data))
	if len(match) < 2 {
		return "", "", false
	}
	dir := filepath.Dir(cmdPath)
	script := filepath.Join(dir, filepath.FromSlash(strings.ReplaceAll(match[1], `\`, "/")))
	if info, err := os.Stat(script); err != nil || info.IsDir() {
		return "", "", false
	}
	nodeExe := filepath.Join(dir, "node.exe")
	if info, err := os.Stat(nodeExe); err != nil || info.IsDir() {
		foundNode, err := exec.LookPath("node")
		if err != nil {
			return "", "", false
		}
		nodeExe = foundNode
	}
	return nodeExe, script, true
}

func configureProcess(cmd *exec.Cmd) { subprocess.HideWindow(cmd) }
func softStop(*exec.Cmd)             {}
func hardStop(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
