//go:build windows

package tray

import (
	"fmt"
	"unsafe"
)

var shellExecute = shell32.NewProc("ShellExecuteW")

func OpenURL(address string) error {
	result, _, _ := shellExecute.Call(0, uintptr(unsafe.Pointer(utf16Ptr("open"))), uintptr(unsafe.Pointer(utf16Ptr(address))), 0, 0, 1)
	if result <= 32 {
		return fmt.Errorf("open dashboard: ShellExecuteW returned %d", result)
	}
	return nil
}
