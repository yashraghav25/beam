//go:build windows

package clipboard

import (
	"fmt"
	"syscall"
	"unsafe"
)

// A hidden "message-only" window to own the clipboard.
//
// Why it exists: on Windows 11, OpenClipboard(0) (no owner window) turned out NOT to be exclusive
// against another opener that also passed 0, even in another process. Windows appears to track
// "who has the clipboard open" by window handle, and "no window" matches "no window". With its
// own window, beam correctly waits for every other program (measured: docs/DESIGN.md D1c).
//
// A message-only window (parent HWND_MESSAGE) is invisible, has no taskbar entry, and only exists
// to have a handle and receive messages. It belongs to the thread that creates it, which is one
// more reason the worker must stay pinned to one OS thread.

var (
	procCreateWindowExW  = user32.NewProc("CreateWindowExW")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procPeekMessageW     = user32.NewProc("PeekMessageW")
	procDispatchMessageW = user32.NewProc("DispatchMessageW")
)

const (
	hwndMessage = ^uintptr(2) // HWND_MESSAGE is (HWND)-3; ^2 == -3 in two's complement
	pmRemove    = 0x0001      // PM_REMOVE
)

// winMsg mirrors Win32's MSG struct (64-bit layout). PeekMessage writes into it.
type winMsg struct {
	hwnd     uintptr
	message  uint32
	wParam   uintptr
	lParam   uintptr
	time     uint32
	pt       struct{ x, y int32 }
	lPrivate uint32
}

// createMessageWindow must be called on the thread that will use the window.
func createMessageWindow() (uintptr, error) {
	// "STATIC" is a built-in window class, so no RegisterClass call is needed.
	class, _ := syscall.UTF16PtrFromString("STATIC")
	title, _ := syscall.UTF16PtrFromString("beam-clipboard")
	hwnd, _, e := procCreateWindowExW.Call(
		0, // extended style
		uintptr(unsafe.Pointer(class)),
		uintptr(unsafe.Pointer(title)),
		0,          // style
		0, 0, 0, 0, // x, y, width, height
		hwndMessage, // parent: message-only
		0, 0, 0,     // menu, instance, param
	)
	if hwnd == 0 {
		return 0, fmt.Errorf("CreateWindowExW: %w", e)
	}
	return hwnd, nil
}

func destroyWindow(hwnd uintptr) {
	if hwnd != 0 {
		procDestroyWindow.Call(hwnd)
	}
}

// pumpMessages handles any messages waiting for this thread's windows, without blocking.
//
// Windows sends messages to the clipboard owner (e.g. WM_DESTROYCLIPBOARD when another app
// empties the clipboard). If a window's thread never reads its messages, a program that SENDS
// it a message can be left waiting. Our worker blocks on Go channels, not on GetMessage, so it
// calls this after every operation and on a short ticker.
func pumpMessages() {
	var m winMsg
	for {
		r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, pmRemove)
		if r == 0 {
			return
		}
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}
