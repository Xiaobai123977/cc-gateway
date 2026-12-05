//go:build windows

package tray

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"os"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const Available = true

const (
	wmNull           = 0x0000
	wmClose          = 0x0010
	wmLButtonUp      = 0x0202
	wmRButtonUp      = 0x0205
	wmTray           = 0x8000 + 1
	nimAdd           = 0
	nimDelete        = 2
	nifMessage       = 1
	nifIcon          = 2
	nifTip           = 4
	tpmRightButton   = 0x0002
	tpmReturnCommand = 0x0100
	exitCommand      = 1
)

//go:embed icon.ico
var iconBytes []byte

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	registerClass       = user32.NewProc("RegisterClassExW")
	unregisterClass     = user32.NewProc("UnregisterClassW")
	createWindow        = user32.NewProc("CreateWindowExW")
	destroyWindow       = user32.NewProc("DestroyWindow")
	defaultWindowProc   = user32.NewProc("DefWindowProcW")
	registerMessage     = user32.NewProc("RegisterWindowMessageW")
	postMessage         = user32.NewProc("PostMessageW")
	getMessage          = user32.NewProc("GetMessageW")
	translateMessage    = user32.NewProc("TranslateMessage")
	dispatchMessage     = user32.NewProc("DispatchMessageW")
	systemMetrics       = user32.NewProc("GetSystemMetrics")
	createIcon          = user32.NewProc("CreateIconFromResourceEx")
	destroyIcon         = user32.NewProc("DestroyIcon")
	createPopupMenu     = user32.NewProc("CreatePopupMenu")
	destroyMenu         = user32.NewProc("DestroyMenu")
	endMenu             = user32.NewProc("EndMenu")
	appendMenu          = user32.NewProc("AppendMenuW")
	trackPopupMenu      = user32.NewProc("TrackPopupMenu")
	setForegroundWindow = user32.NewProc("SetForegroundWindow")
	getCursorPos        = user32.NewProc("GetCursorPos")
	notifyIcon          = shell32.NewProc("Shell_NotifyIconW")
	getModuleHandle     = kernel32.NewProc("GetModuleHandleW")
	attachConsole       = kernel32.NewProc("AttachConsole")

	windowsByHandle sync.Map
	windowCallback  = windows.NewCallback(windowProc)
)

// All window and icon operations run on the message loop's OS thread.
type trayWindow struct {
	hwnd, icon, taskbarCreated uintptr
	openDashboard              func()
	closing                    bool
}

type point struct{ X, Y int32 }

type message struct {
	Hwnd           uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	Pt             point
	Private        uint32
}

type windowClass struct {
	Size, Style                        uint32
	Proc                               uintptr
	ClassExtra, WindowExtra            int32
	Instance, Icon, Cursor, Background uintptr
	MenuName, ClassName                *uint16
	SmallIcon                          uintptr
}

type notifyIconData struct {
	Size                uint32
	Hwnd                uintptr
	ID, Flags, Callback uint32
	Icon                uintptr
	Tip                 [128]uint16
	State, StateMask    uint32
	Info                [256]uint16
	TimeoutOrVersion    uint32
	InfoTitle           [64]uint16
	InfoFlags           uint32
	Guid                windows.GUID
	BalloonIcon         uintptr
}

func Claim(addr string) (func(), bool, error) {
	hash := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(addr))))
	name := utf16Ptr(fmt.Sprintf(`Local\cc-gateway-%x`, hash[:16]))
	handle, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		_ = windows.CloseHandle(handle)
		return nil, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("create tray mutex: %w", err)
	}
	return func() { _ = windows.CloseHandle(handle) }, false, nil
}

// GUI-subsystem launches may have inherited stdio pipes. Attach to a
// parent's console only to recover missing streams.
func AttachConsole() {
	streams := []struct {
		file **os.File
		id   uint32
		name string
	}{
		{&os.Stdin, windows.STD_INPUT_HANDLE, "/dev/stdin"},
		{&os.Stdout, windows.STD_OUTPUT_HANDLE, "/dev/stdout"},
		{&os.Stderr, windows.STD_ERROR_HANDLE, "/dev/stderr"},
	}
	missing := make([]int, 0, 3)
	for i, stream := range streams {
		if _, err := (*stream.file).Stat(); err != nil {
			missing = append(missing, i)
		}
	}
	if len(missing) == 0 {
		return
	}
	result, _, _ := attachConsole.Call(uintptr(uint32(0xffffffff)))
	if result == 0 {
		return
	}
	for _, i := range missing {
		stream := streams[i]
		h, err := windows.GetStdHandle(stream.id)
		if err == nil && h != 0 && h != windows.InvalidHandle {
			*stream.file = os.NewFile(uintptr(h), stream.name)
		}
	}
	log.SetOutput(os.Stderr)
}

func Run(ctx context.Context, openDashboard func(), autoOpen bool) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	icon, err := loadIcon()
	if err != nil {
		return err
	}
	defer destroyIcon.Call(icon)
	module, _, callErr := getModuleHandle.Call(0)
	if module == 0 {
		return fmt.Errorf("get application module: %w", callErr)
	}
	name := utf16Ptr("cc-gateway.TrayWindow")
	class := windowClass{Style: 0, Proc: windowCallback, Instance: module, Icon: icon, ClassName: name, SmallIcon: icon}
	class.Size = uint32(unsafe.Sizeof(class))
	if result, _, err := registerClass.Call(uintptr(unsafe.Pointer(&class))); result == 0 {
		return fmt.Errorf("register tray window class: %w", err)
	}
	defer func() { unregisterClass.Call(uintptr(unsafe.Pointer(name)), module) }()
	// A hidden top-level window receives Explorer's TaskbarCreated broadcast.
	hwnd, _, err := createWindow.Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, 0, 0, 0, module, 0)
	if hwnd == 0 {
		return fmt.Errorf("create tray window: %w", err)
	}
	taskbarCreated, _, _ := registerMessage.Call(uintptr(unsafe.Pointer(utf16Ptr("TaskbarCreated"))))
	w := trayWindow{hwnd: hwnd, icon: icon, taskbarCreated: taskbarCreated, openDashboard: openDashboard}
	windowsByHandle.Store(hwnd, &w)
	defer func() {
		w.updateIcon(nimDelete)
		windowsByHandle.Delete(hwnd)
		destroyWindow.Call(hwnd)
	}()

	finished, watcher := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watcher)
		select {
		case <-ctx.Done():
			postMessage.Call(hwnd, wmClose, 0, 0)
		case <-finished:
		}
	}()
	defer func() { close(finished); <-watcher }()
	w.updateIcon(nimAdd)
	if autoOpen && ctx.Err() == nil {
		openDashboard()
	}
	for !w.closing {
		var msg message
		got, _, err := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(got) == -1 {
			return fmt.Errorf("get tray window message: %w", err)
		}
		if got == 0 {
			break
		}
		translateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
	}
	return nil
}

func windowProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	if value, exists := windowsByHandle.Load(hwnd); exists {
		w := value.(*trayWindow)
		switch msg {
		case wmClose:
			w.closing = true
			endMenu.Call()
			return 0
		case wmTray:
			switch lParam {
			case wmLButtonUp:
				w.openDashboard()
			case wmRButtonUp:
				w.popup()
			}
			return 0
		}
		if w.taskbarCreated != 0 && uintptr(msg) == w.taskbarCreated {
			w.updateIcon(nimAdd)
			return 0
		}
	}
	ret, _, _ := defaultWindowProc.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func (w *trayWindow) updateIcon(operation uintptr) {
	data := notifyIconData{Hwnd: w.hwnd, ID: 1, Flags: nifIcon | nifMessage | nifTip, Callback: wmTray, Icon: w.icon}
	data.Size = uint32(unsafe.Sizeof(data))
	copy(data.Tip[:], windows.StringToUTF16("cc-gateway"))
	result, _, err := notifyIcon.Call(operation, uintptr(unsafe.Pointer(&data)))
	if operation == nimAdd && result == 0 {
		log.Printf("add tray icon: %v", err)
	}
}

func (w *trayWindow) popup() {
	menu, _, _ := createPopupMenu.Call()
	if menu == 0 {
		return
	}
	defer destroyMenu.Call(menu)
	if ok, _, _ := appendMenu.Call(menu, 0, exitCommand, uintptr(unsafe.Pointer(utf16Ptr("退出")))); ok == 0 {
		return
	}
	var position point
	if ok, _, _ := getCursorPos.Call(uintptr(unsafe.Pointer(&position))); ok == 0 {
		return
	}
	setForegroundWindow.Call(w.hwnd)
	action, _, _ := trackPopupMenu.Call(menu, tpmReturnCommand|tpmRightButton, uintptr(position.X), uintptr(position.Y), 0, w.hwnd, 0)
	postMessage.Call(w.hwnd, wmNull, 0, 0)
	if action == exitCommand {
		w.closing = true
	}
}

func loadIcon() (uintptr, error) {
	if len(iconBytes) < 6 || binary.LittleEndian.Uint16(iconBytes[2:]) != 1 {
		return 0, errors.New("invalid tray ICO")
	}
	count := int(binary.LittleEndian.Uint16(iconBytes[4:]))
	size, _, _ := systemMetrics.Call(49) // SM_CXSMICON
	bestDistance := 1024
	var best []byte
	for i := range count {
		start := 6 + i*16
		if start+16 > len(iconBytes) {
			break
		}
		entry := iconBytes[start : start+16]
		width := int(entry[0])
		if width == 0 {
			width = 256
		}
		dist := max(width-int(size), int(size)-width)
		length := uint64(binary.LittleEndian.Uint32(entry[8:]))
		offset := uint64(binary.LittleEndian.Uint32(entry[12:]))
		if dist < bestDistance && length > 0 && offset+length <= uint64(len(iconBytes)) {
			bestDistance, best = dist, iconBytes[offset:offset+length]
		}
	}
	if len(best) == 0 {
		return 0, errors.New("tray ICO contains no usable image")
	}
	icon, _, err := createIcon.Call(uintptr(unsafe.Pointer(&best[0])), uintptr(len(best)), 1, 0x00030000, size, size, 0)
	if icon == 0 {
		return 0, fmt.Errorf("load tray icon: %w", err)
	}
	return icon, nil
}

func utf16Ptr(s string) *uint16 {
	p, _ := windows.UTF16PtrFromString(s)
	return p
}
