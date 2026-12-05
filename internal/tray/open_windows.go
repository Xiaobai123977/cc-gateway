//go:build windows

package tray

import (
	"errors"
	"fmt"
	"strings"
	"unsafe"
)

var shellExecute = shell32.NewProc("ShellExecuteW")

func OpenURL(address string) error {
	if strings.ContainsRune(address, 0) {
		return errors.New("invalid dashboard address")
	}
	result, _, _ := shellExecute.Call(0, uintptr(unsafe.Pointer(utf16Ptr("open"))), uintptr(unsafe.Pointer(utf16Ptr(address))), 0, 0, 1)
	if result <= 32 {
		return fmt.Errorf("open dashboard: ShellExecuteW returned %d", result)
	}
	return nil
}
