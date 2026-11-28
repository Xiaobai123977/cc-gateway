package subprocess

import (
	"context"
	"errors"
	"os/exec"
)

// RunTree owns the command and its descendants until it returns.
func RunTree(ctx context.Context, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stop, err := startTree(cmd)
	if err != nil {
		return err
	}
	defer stop()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		stop()
		return errors.Join(ctx.Err(), <-done)
	}
}
