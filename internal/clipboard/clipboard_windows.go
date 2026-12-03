//go:build windows

package clipboard

import (
	"context"
	"fmt"
	"io"
	"log/slog"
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

	procOpenClipboard              = user32.NewProc("OpenClipboard")
	procCloseClipboard             = user32.NewProc("CloseClipboard")
	procEmptyClipboard             = user32.NewProc("EmptyClipboard")
	procSetClipboardData           = user32.NewProc("SetClipboardData")
	procRegisterClipboardFormatW   = user32.NewProc("RegisterClipboardFormatW")
	procGetClipboardSequenceNumber = user32.NewProc("GetClipboardSequenceNumber")
	procGetClipboardOwner          = user32.NewProc("GetClipboardOwner")

	procGlobalAlloc   = kernel32.NewProc("GlobalAlloc")
	procGlobalLock    = kernel32.NewProc("GlobalLock")
	procGlobalUnlock  = kernel32.NewProc("GlobalUnlock")
	procGlobalFree    = kernel32.NewProc("GlobalFree")
	procRtlMoveMemory = kernel32.NewProc("RtlMoveMemory")
)

// Formats placed next to sensitive text. Windows' clipboard history (Win+V) and cloud clipboard
// honour the first three; "Clipboard Viewer Ignore" is the older convention many third-party
// clipboard managers check. This is the same set password managers use.
var sensitiveFormats = []struct {
	name  string
	value uint32
}{
	{"ExcludeClipboardContentFromMonitorProcessing", 0}, // presence is what counts
	{"CanIncludeInClipboardHistory", 0},                 // 0 = don't store in Win+V history
	{"CanUploadToCloudClipboard", 0},                    // 0 = don't sync to other devices
	{"Clipboard Viewer Ignore", 0},                      // presence is what counts
}

// Windows owns one goroutine that does ALL clipboard work, pinned to one OS thread.
//
// Why: Win32 ties clipboard and window state to the calling OS THREAD. Go normally moves goroutines
// between OS threads whenever it likes, so a goroutine could call OpenClipboard on thread A and
// CloseClipboard on thread B, leaving the clipboard stuck open for every program on the PC. The
// owner window (window_windows.go) also belongs to the thread that created it.
// runtime.LockOSThread pins the worker goroutine to its thread for its whole life.
//
// HTTP handlers never touch Win32; they send a request to the worker over a channel and wait.
// One worker also means clipboard writes, and the sensitive auto-clear timer, never race.
type Windows struct {
	reqs      chan request
	done      chan struct{}
	exited    chan struct{}
	closeOnce sync.Once
	useWindow bool // open the clipboard with our own hidden window instead of hwnd 0
	startErr  chan error
	formats   []uintptr // registered IDs for sensitiveFormats, same order
	log       *slog.Logger
}

type request struct {
	ctx  context.Context
	text string
	opt  Options
	resp chan error // buffered (size 1) so the worker's reply never blocks
}

// NewSystem starts the clipboard worker, with its own hidden owner window.
//
// Measured on Windows 11 (M2, 2x2 experiment: beam and another process each opening with
// no window vs their own window): with no window, beam could open the clipboard while another
// no-window program held it. With its own window, beam correctly waited in every case.
// See docs/DESIGN.md decision D1c. log may be nil.
func NewSystem(log *slog.Logger) (System, error) {
	return newWindows(true, log)
}

func newWindows(useWindow bool, log *slog.Logger) (*Windows, error) {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	// Resolve every function now, so a missing one fails at startup, not on the first share.
	for _, p := range []*syscall.LazyProc{
		procOpenClipboard, procCloseClipboard, procEmptyClipboard, procSetClipboardData,
		procRegisterClipboardFormatW, procGetClipboardSequenceNumber, procGetClipboardOwner,
		procGlobalAlloc, procGlobalLock, procGlobalUnlock, procGlobalFree, procRtlMoveMemory,
		procCreateWindowExW, procDestroyWindow, procPeekMessageW, procDispatchMessageW,
	} {
		if err := p.Find(); err != nil {
			return nil, fmt.Errorf("loading %s: %w", p.Name, err)
		}
	}
	// Custom clipboard formats are identified by name; Windows maps each name to a number that's
	// the same for every program until the next reboot.
	var formats []uintptr
	for _, f := range sensitiveFormats {
		name, _ := syscall.UTF16PtrFromString(f.name)
		id, _, e := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(name)))
		if id == 0 {
			return nil, fmt.Errorf("RegisterClipboardFormat(%s): %w", f.name, e)
		}
		formats = append(formats, id)
	}

	w := &Windows{
		reqs:      make(chan request), // unbuffered: a send completes only when the worker takes it
		done:      make(chan struct{}),
		exited:    make(chan struct{}),
		useWindow: useWindow,
		startErr:  make(chan error, 1),
		formats:   formats,
		log:       log,
	}
	go w.loop()
	// The window must be created ON the worker thread, so the worker reports whether it worked.
	if err := <-w.startErr; err != nil {
		<-w.exited
		return nil, err
	}
	return w, nil
}

// pendingClear remembers the sensitive text that's waiting to be auto-cleared. We don't keep
// the text itself, only the clipboard's sequence number right after we wrote it.
type pendingClear struct {
	seq      uint32
	attempts int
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
		defer destroyWindow(hwnd) // runs AFTER the shutdown clear below: the clear needs the window
		t := time.NewTicker(50 * time.Millisecond)
		defer t.Stop()
		tick = t.C
	}
	w.startErr <- nil

	// The auto-clear timer lives on this goroutine too, so a clear can never interleave with a
	// write. clearC is nil (never fires) when nothing is pending.
	var pending *pendingClear
	clearTimer := time.NewTimer(time.Hour)
	clearTimer.Stop()
	defer clearTimer.Stop()
	var clearC <-chan time.Time
	arm := func(after time.Duration) {
		clearTimer.Reset(after) // Go >= 1.23 timers: Reset never delivers a stale tick
		clearC = clearTimer.C
	}
	disarm := func() {
		clearTimer.Stop()
		clearC = nil
		pending = nil
	}

	for {
		select {
		case req := <-w.reqs:
			seq, err := w.setText(req.ctx, req.text, req.opt.Sensitive, hwnd)
			req.resp <- err
			if err == nil {
				// Any successful write replaces whatever was pending: the old secret is gone.
				if req.opt.Sensitive && req.opt.ClearAfter > 0 {
					pending = &pendingClear{seq: seq}
					arm(req.opt.ClearAfter)
				} else {
					disarm()
				}
			}
			if hwnd != 0 {
				pumpMessages()
			}

		case <-clearC:
			clearC = nil
			switch result, why := clearIfUnchanged(hwnd, pending.seq); result {
			case clearDone:
				w.log.Info("sensitive text cleared from clipboard")
				pending = nil
			case clearSkipped:
				w.log.Info("sensitive text not cleared", "reason", why)
				pending = nil
			case clearBusy:
				pending.attempts++
				if pending.attempts < 5 {
					arm(time.Second) // someone is holding the clipboard right now; try again shortly
				} else {
					w.log.Warn("gave up clearing sensitive text", "reason", why)
					pending = nil
				}
			}

		case <-tick:
			pumpMessages()

		case <-w.done:
			// Shutting down with a secret still pending: clear it now instead of leaving it on the
			// clipboard forever. Same safety checks as the timer.
			if pending != nil {
				result, why := clearIfUnchanged(hwnd, pending.seq)
				w.log.Info("shutdown: pending sensitive text", "cleared", result == clearDone, "reason", why)
			}
			return
		}
	}
}

// SetText hands the text to the worker and waits for the result.
func (w *Windows) SetText(ctx context.Context, text string, opt Options) error {
	req := request{ctx: ctx, text: text, opt: opt, resp: make(chan error, 1)}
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

// Close stops the worker. If sensitive text is still waiting to be auto-cleared, it's cleared
// first. Safe to call more than once.
func (w *Windows) Close() error {
	w.closeOnce.Do(func() { close(w.done) })
	<-w.exited
	return nil
}

// setText writes the clipboard and returns its sequence number afterwards. Runs on the locked
// worker thread only.
func (w *Windows) setText(ctx context.Context, text string, sensitive bool, hwnd uintptr) (uint32, error) {
	// Go strings are UTF-8; CF_UNICODETEXT is UTF-16 with a NUL terminator, which
	// UTF16FromString appends. It fails if text contains a NUL (the handler rejects those).
	u16, err := syscall.UTF16FromString(NormalizeNewlines(text))
	if err != nil {
		return 0, err
	}
	if err := w.writeLocked(ctx, u16, sensitive, hwnd); err != nil {
		return 0, err
	}
	// Read the sequence number AFTER CloseClipboard (writeLocked closes it), so any increment
	// caused by closing is already included. If another program sneaks in a copy between our
	// close and this read, the owner check at clear time catches it.
	return clipboardSeq(), nil
}

func (w *Windows) writeLocked(ctx context.Context, u16 []uint16, sensitive bool, hwnd uintptr) error {
	if err := openWithRetry(ctx, hwnd); err != nil {
		return err
	}
	defer procCloseClipboard.Call() // ALWAYS close, or the clipboard stays locked for everyone

	// EmptyClipboard both clears it and makes our window the clipboard's owner, which is
	// required before SetClipboardData.
	if r, _, e := procEmptyClipboard.Call(); r == 0 {
		return fmt.Errorf("EmptyClipboard: %w", e)
	}
	if err := setGlobal(cfUnicodeText, unsafe.Pointer(&u16[0]), uintptr(len(u16)*2)); err != nil {
		return err
	}
	if sensitive {
		// All formats go in during the SAME open/close, so no program ever sees the text without
		// its "don't record this" markers.
		for i, f := range sensitiveFormats {
			v := f.value
			if err := setGlobal(w.formats[i], unsafe.Pointer(&v), 4); err != nil {
				// Don't leave a secret on the clipboard without its protections.
				procEmptyClipboard.Call()
				return fmt.Errorf("marking text as sensitive (%s): %w", f.name, err)
			}
		}
	}
	return nil
}

// setGlobal copies size bytes from src into a fresh GlobalAlloc block and hands it to the
// clipboard under the given format. The clipboard must already be open and emptied.
//
// src is an unsafe.Pointer (not a uintptr) so the Go garbage collector keeps the source buffer
// alive; it becomes a uintptr only inside the Call argument list, which Go explicitly allows.
func setGlobal(format uintptr, src unsafe.Pointer, size uintptr) error {
	// Clipboard data must live in memory from GlobalAlloc(GMEM_MOVEABLE), not Go memory:
	// other programs read it long after this function returns.
	h, _, e := procGlobalAlloc.Call(gmemMoveable, size)
	if h == 0 {
		return fmt.Errorf("GlobalAlloc: %w", e)
	}
	ptr, _, e := procGlobalLock.Call(h) // movable memory must be locked to get an address
	if ptr == 0 {
		procGlobalFree.Call(h)
		return fmt.Errorf("GlobalLock: %w", e)
	}
	// Copying with Win32's RtlMoveMemory means we never turn a raw address back into a Go
	// pointer, which go vet rightly flags.
	procRtlMoveMemory.Call(ptr, uintptr(src), size)
	procGlobalUnlock.Call(h)

	if r, _, e := procSetClipboardData.Call(format, h); r == 0 {
		procGlobalFree.Call(h) // failed: the memory is still ours, so we must free it
		return fmt.Errorf("SetClipboardData: %w", e)
	}
	// Success: Windows now OWNS h. Freeing it here would be a use-after-free in every app that
	// pastes afterwards. This ownership hand-off is the classic clipboard bug.
	return nil
}

type clearResult int

const (
	clearDone    clearResult = iota // we emptied the clipboard
	clearSkipped                    // the clipboard changed since; leave it alone
	clearBusy                       // couldn't open it right now
)

// clearIfUnchanged empties the clipboard only if it still holds what beam wrote.
//
// Two independent checks, both made while WE hold the clipboard open (so nothing can change in
// between the check and the clear):
//   - Sequence number: Windows increments it on every clipboard change. Different from what we
//     recorded means someone (another program, or beam itself) has copied something since.
//   - Owner: whoever last emptied the clipboard owns it. Not our window means another program
//     wrote to it. This also covers the tiny gap between our write and reading the sequence.
//
// The owner check is only meaningful because beam has its own window (D1c): with hwnd 0, "no
// owner" would also match any other no-window program.
func clearIfUnchanged(hwnd uintptr, seq uint32) (clearResult, string) {
	if clipboardSeq() != seq { // cheap check before we bother opening it
		return clearSkipped, "clipboard changed since the sensitive text was copied"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := openWithRetry(ctx, hwnd); err != nil {
		return clearBusy, err.Error()
	}
	defer procCloseClipboard.Call()

	if clipboardSeq() != seq {
		return clearSkipped, "clipboard changed since the sensitive text was copied"
	}
	if hwnd != 0 {
		if owner, _, _ := procGetClipboardOwner.Call(); owner != hwnd {
			return clearSkipped, "another program owns the clipboard now"
		}
	}
	if r, _, e := procEmptyClipboard.Call(); r == 0 {
		return clearBusy, fmt.Sprintf("EmptyClipboard: %v", e)
	}
	return clearDone, ""
}

func clipboardSeq() uint32 {
	r, _, _ := procGetClipboardSequenceNumber.Call()
	return uint32(r)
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
