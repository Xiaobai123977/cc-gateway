//go:build !windows

package tray

import (
	"context"
	"errors"
)

const Available = false

var errUnsupported = errors.New("system tray is available on Windows")

func AttachConsole()                          {}
func Claim(string) (func(), bool, error)      { return nil, false, errUnsupported }
func Run(context.Context, func(), bool) error { return errUnsupported }
