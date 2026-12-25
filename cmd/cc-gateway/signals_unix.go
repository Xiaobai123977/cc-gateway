//go:build !windows

package main

import (
	"os"
	"syscall"
)

// shutdownSignals includes SIGHUP so closing the terminal runs the same
// graceful stop as Ctrl+C and leaves no orphaned ACP agent process groups.
func shutdownSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}
}
