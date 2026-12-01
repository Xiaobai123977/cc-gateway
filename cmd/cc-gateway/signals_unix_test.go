//go:build !windows

package main

import (
	"syscall"
	"testing"
)

func TestShutdownSignalsIncludeSIGHUP(t *testing.T) {
	for _, sig := range shutdownSignals() {
		if sig == syscall.SIGHUP {
			return
		}
	}
	t.Fatal("SIGHUP is not handled")
}
