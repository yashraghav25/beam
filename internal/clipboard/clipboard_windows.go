//go:build windows

package clipboard

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// Win32 constants (from WinUser.h / WinBase.h).
const (
	cfUnicodeText = 13     // CF_UNICODETEXT: UTF-16LE, NUL-terminated
	gmemMoveable  = 0x0002 // GMEM_MOVEABLE: required for clipboard memory
)

// We call Win32 directly through the standard library's syscall package (no cgo, no
// third-party module). user32.dll and kernel32.dll are "KnownDLLs": Windows always loads
// them from System32, so loading them by bare name can't be hijacked by a planted DLL.
var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procOpenClipboard    = user32.NewProc("OpenClipboard")
	procCloseClipboard   = user32.NewProc("CloseClipboard")
	procEmptyClipboard   = user32.NewProc("EmptyClipboard")
	procSetClipboardData = user32.NewProc("SetClipboardData")

	procGlobalAlloc   = kernel32.NewProc("GlobalAlloc")
	procGlobalLock    = kernel32.NewProc("GlobalLock")
	procGlobalUnlock  = kernel32.NewProc("GlobalUnlock")
	procGlobalFree    = kernel32.NewProc("GlobalFree")
	procRtlMoveMemory = kernel32.NewProc("RtlMoveMemory")
)

// Windows owns one goroutine that does ALL clipboard work, pinned to one OS thread.
//
// Why: Win32 ties clipboard and window state to the calling OS THREAD. Go normally moves goroutines
// between OS threads whenever it likes, so a goroutine could call OpenClipboard on thread A and
// CloseClipboard on thread B, leaving the clipboard stuck open for every program on the PC. The
// optional owner window (window_windows.go) also belongs to the thread that created it.
// runtime.LockOSThread pins the worker goroutine to its thread for its whole life.
//
// HTTP handlers never touch Win32; they send a request to the worker over a channel and wait.
// One worker also means clipboard writes are naturally done one at a time.
type Windows struct {
	reqs      chan request
	done      chan struct{}
	exited    chan struct{}
	closeOnce sync.Once
	useWindow bool // open the clipboard with our own hidden window instead of hwnd 0
	startErr  chan error
}

type request struct {
	ctx  context.Context
	text string
	resp chan error // buffered (size 1) so the worker's reply never blocks
}

// NewSystem starts the clipboard worker, with its own hidden owner window.
//
// Measured on Windows 11 (M2, 2x2 experiment: beam and another process each opening with
// no window vs their own window): with no window, beam could open the clipboard while another
// no-window program held it. With its own window, beam correctly waited in every case.
// See docs/DESIGN.md decision D1c.
func NewSystem() (System, error) {
	return newWindows(true)
}

func newWindows(useWindow bool) (*Windows, error) {
	// Resolve every function now, so a missing one fails at startup, not on the first share.
	for _, p := range []*syscall.LazyProc{
		procOpenClipboard, procCloseClipboard, procEmptyClipboard, procSetClipboardData,
		procGlobalAlloc, procGlobalLock, procGlobalUnlock, procGlobalFree, procRtlMoveMemory,
		procCreateWindowExW, procDestroyWindow, procPeekMessageW, procDispatchMessageW,
	} {
		if err := p.Find(); err != nil {
			return nil, fmt.Errorf("loading %s: %w", p.Name, err)
		}
	}
	w := &Windows{
		reqs:      make(chan request), // unbuffered: a send completes only when the worker takes it
		done:      make(chan struct{}),
		exited:    make(chan struct{}),
		useWindow: useWindow,
		startErr:  make(chan error, 1),
	}
	go w.loop()
	// The window must be created ON the worker thread, so the worker reports whether it worked.
	if err := <-w.startErr; err != nil {
		<-w.exited
		return nil, err
	}
	return w, nil
}

func (w *Windows) loop() {
	defer close(w.exited)
	// Never unlocked on purpose: when a goroutine exits while locked, Go destroys that OS thread
	// instead of reusing it, so no half-open clipboard state can leak to other goroutines.
	runtime.LockOSThread()

	var hwnd uintptr
	var tick <-chan time.Time // nil channel: never fires, so no pumping without a window
	if w.useWindow {
		var err error
		if hwnd, err = createMessageWindow(); err != nil {
			w.startErr <- err
			return
		}
		defer destroyWindow(hwnd)
		t := time.NewTicker(50 * time.Millisecond)
		defer t.Stop()
		tick = t.C
	}
	w.startErr <- nil

	for {
		select {
		case req := <-w.reqs:
			req.resp <- setText(req.ctx, req.text, hwnd)
			if hwnd != 0 {
				pumpMessages()
			}
		case <-tick:
			pumpMessages()
		case <-w.done:
			return
		}
	}
}

// SetText hands the text to the worker and waits for the result.
func (w *Windows) SetText(ctx context.Context, text string) error {
	req := request{ctx: ctx, text: text, resp: make(chan error, 1)}
	select {
	case w.reqs <- req:
	case <-ctx.Done():
		// The worker is still busy with an earlier request (stuck retrying a held clipboard).
		return fmt.Errorf("%w: waiting for clipboard worker", ErrBusy)
	case <-w.done:
		return ErrClosed
	}
	// Once the worker has the request we ALWAYS wait for its answer. The worker checks ctx
	// itself while retrying, so this can't hang. Returning early here could tell the phone
	// "503, failed" while the worker then puts the text on the clipboard anyway.
	return <-req.resp
}

// Close stops the worker. Safe to call more than once.
func (w *Windows) Close() error {
	w.closeOnce.Do(func() { close(w.done) })
	<-w.exited
	return nil
}

// setText runs on the locked worker thread only.
func setText(ctx context.Context, text string, hwnd uintptr) error {
	// Go strings are UTF-8; CF_UNICODETEXT is UTF-16 with a NUL terminator, which
	// UTF16FromString appends. It fails if text contains a NUL (the handler rejects those).
	u16, err := syscall.UTF16FromString(NormalizeNewlines(text))
	if err != nil {
		return err
	}

	if err := openWithRetry(ctx, hwnd); err != nil {
		return err
	}
	defer procCloseClipboard.Call() // ALWAYS close, or the clipboard stays locked for everyone

	// EmptyClipboard both clears it and makes us the clipboard's owner, which is required
	// before SetClipboardData.
	if r, _, e := procEmptyClipboard.Call(); r == 0 {
		return fmt.Errorf("EmptyClipboard: %w", e)
	}

	// Clipboard data must live in memory from GlobalAlloc(GMEM_MOVEABLE), not Go memory:
	// other programs read it long after this function returns.
	size := uintptr(len(u16) * 2) // 2 bytes per UTF-16 unit, terminator included
	h, _, e := procGlobalAlloc.Call(gmemMoveable, size)
	if h == 0 {
		return fmt.Errorf("GlobalAlloc: %w", e)
	}
	ptr, _, e := procGlobalLock.Call(h) // movable memory must be locked to get an address
	if ptr == 0 {
		procGlobalFree.Call(h)
		return fmt.Errorf("GlobalLock: %w", e)
	}
	// Copy Go's buffer into the Windows buffer. Doing the copy in Win32 (RtlMoveMemory) means we
	// never turn a raw uintptr address back into a Go pointer, which go vet rightly flags.
	procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&u16[0])), size)
	procGlobalUnlock.Call(h)

	if r, _, e := procSetClipboardData.Call(cfUnicodeText, h); r == 0 {
		procGlobalFree.Call(h) // failed: the memory is still ours, so we must free it
		return fmt.Errorf("SetClipboardData: %w", e)
	}
	// Success: Windows now OWNS h. Freeing it here would be a use-after-free in every app that
	// pastes afterwards. This ownership hand-off is the classic clipboard bug.
	return nil
}

// openWithRetry opens the clipboard, retrying while another program holds it.
//
// Clipboard managers, RDP, Office and password managers often hold the clipboard for a few
// milliseconds. Back-off: 5, 10, 20, 40, 80, 100, 100... ms until ctx expires.
//
// hwnd is the owner window, or 0 for none. Measured on Windows 11 (M2): with hwnd 0, opening is
// NOT exclusive against another hwnd-0 opener, even in another process, which is why beam
// uses its own window by default. hwnd 0 remains for the tests' helper code.
func openWithRetry(ctx context.Context, hwnd uintptr) error {
	delay := 5 * time.Millisecond
	for {
		if r, _, _ := procOpenClipboard.Call(hwnd); r != 0 {
			return nil
		}
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return fmt.Errorf("%w: another program is holding the clipboard", ErrBusy)
		case <-t.C:
		}
		delay = min(delay*2, 100*time.Millisecond)
	}
}
