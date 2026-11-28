//go:build windows

package tray

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	openClipboard    = user32.NewProc("OpenClipboard")
	closeClipboard   = user32.NewProc("CloseClipboard")
	emptyClipboard   = user32.NewProc("EmptyClipboard")
	setClipboardData = user32.NewProc("SetClipboardData")
	globalAlloc      = kernel32.NewProc("GlobalAlloc")
	globalLock       = kernel32.NewProc("GlobalLock")
	globalUnlock     = kernel32.NewProc("GlobalUnlock")
	globalFree       = kernel32.NewProc("GlobalFree")
	moveMemory       = windows.NewLazySystemDLL("ntdll.dll").NewProc("RtlMoveMemory")
)

func copyText(owner uintptr, text string) error {
	const moveable, unicodeText = 0x0002, 13
	value, err := windows.UTF16FromString(text)
	if err != nil {
		return err
	}
	handle, _, err := globalAlloc.Call(moveable, uintptr(len(value)*2))
	if handle == 0 {
		return fmt.Errorf("allocate clipboard text: %w", err)
	}
	defer func() {
		if handle != 0 {
			globalFree.Call(handle)
		}
	}()
	buffer, _, err := globalLock.Call(handle)
	if buffer == 0 {
		return fmt.Errorf("lock clipboard text: %w", err)
	}
	moveMemory.Call(buffer, uintptr(unsafe.Pointer(&value[0])), uintptr(len(value)*2))
	globalUnlock.Call(handle)
	if ok, _, err := openClipboard.Call(owner); ok == 0 {
		return fmt.Errorf("open clipboard: %w", err)
	}
	defer closeClipboard.Call()
	if ok, _, err := emptyClipboard.Call(); ok == 0 {
		return fmt.Errorf("empty clipboard: %w", err)
	}
	if result, _, err := setClipboardData.Call(unicodeText, handle); result == 0 {
		return fmt.Errorf("set clipboard text: %w", err)
	}
	handle = 0 // Windows owns the handle after SetClipboardData succeeds.
	return nil
}
