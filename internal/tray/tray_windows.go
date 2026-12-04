//go:build windows && (amd64 || arm64)

package tray

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"github.com/yashraghav25/beam/internal/icon"
)

// All KnownDLLs (always loaded from System32), so loading them by bare name is safe (see D1a).
var (
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procRegisterClassExW       = user32.NewProc("RegisterClassExW")
	procCreateWindowExW        = user32.NewProc("CreateWindowExW")
	procDestroyWindow          = user32.NewProc("DestroyWindow")
	procDefWindowProcW         = user32.NewProc("DefWindowProcW")
	procGetMessageW            = user32.NewProc("GetMessageW")
	procTranslateMessage       = user32.NewProc("TranslateMessage")
	procDispatchMessageW       = user32.NewProc("DispatchMessageW")
	procPostMessageW           = user32.NewProc("PostMessageW")
	procPostQuitMessage        = user32.NewProc("PostQuitMessage")
	procRegisterWindowMessageW = user32.NewProc("RegisterWindowMessageW")
	procCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	procAppendMenuW            = user32.NewProc("AppendMenuW")
	procTrackPopupMenu         = user32.NewProc("TrackPopupMenu")
	procDestroyMenu            = user32.NewProc("DestroyMenu")
	procSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	procGetCursorPos           = user32.NewProc("GetCursorPos")
	procLoadIconW              = user32.NewProc("LoadIconW")
	procCreateIconIndirect     = user32.NewProc("CreateIconIndirect")
	procDestroyIcon            = user32.NewProc("DestroyIcon")
	procShellNotifyIconW       = shell32.NewProc("Shell_NotifyIconW")
	procCreateDIBSection       = gdi32.NewProc("CreateDIBSection")
	procCreateBitmap           = gdi32.NewProc("CreateBitmap")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procGetModuleHandleW       = kernel32.NewProc("GetModuleHandleW")
	procRtlMoveMemory          = kernel32.NewProc("RtlMoveMemory")
)

// Win32 constants (WinUser.h, ShellAPI.h, WinGDI.h).
const (
	wmNull         = 0x0000
	wmDestroy      = 0x0002
	wmClose        = 0x0010
	wmContextMenu  = 0x007B
	wmApp          = 0x8000
	wmTrayCallback = wmApp + 1 // the shell tells us about clicks with this message
	wmDrainNotices = wmApp + 2 // another goroutine queued a notice: show it

	ninSelect           = 0x0400 // left click (NOTIFYICON_VERSION_4)
	ninKeySelect        = 0x0401 // keyboard select
	ninBalloonUserClick = 0x0405 // the user clicked our notification

	nimAdd        = 0
	nimModify     = 1
	nimDelete     = 2
	nimSetVersion = 4

	nifMessage  = 0x01
	nifIcon     = 0x02
	nifTip      = 0x04
	nifInfo     = 0x10
	nifShowTip  = 0x80
	niifUser    = 0x04 // use our own icon in the notification
	niifLargeIc = 0x20

	notifyIconVersion4 = 4

	mfString    = 0x0000
	mfChecked   = 0x0008
	mfSeparator = 0x0800

	tpmRightButton = 0x0002
	tpmBottomAlign = 0x0020
	tpmNoNotify    = 0x0080
	tpmReturnCmd   = 0x0100

	idiApplication = 32512

	cmdOpenFolder      = 1
	cmdCopyFingerprint = 2
	cmdQuit            = 3
	cmdAutostart       = 4

	trayID = 1
)

// notifyIconData mirrors NOTIFYICONDATAW. Windows reads it by byte offsets, so the Go layout
// must match C's exactly, padding included. The two declarations under it are compile-time
// assertions: if the struct isn't exactly 976 bytes (its 64-bit size), one array gets a
// negative length and the build fails, long before a garbled struct can confuse the shell.
type notifyIconData struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32 // a union with uTimeout in C
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

var _ [976 - unsafe.Sizeof(notifyIconData{})]byte
var _ [unsafe.Sizeof(notifyIconData{}) - 976]byte

type wndClassEx struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

var _ [80 - unsafe.Sizeof(wndClassEx{})]byte
var _ [unsafe.Sizeof(wndClassEx{}) - 80]byte

type point struct{ X, Y int32 }

type winMsg struct {
	HWnd     uintptr
	Message  uint32
	WParam   uintptr
	LParam   uintptr
	Time     uint32
	Pt       point
	LPrivate uint32
}

var _ [48 - unsafe.Sizeof(winMsg{})]byte
var _ [unsafe.Sizeof(winMsg{}) - 48]byte

type iconInfo struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	HbmMask  uintptr
	HbmColor uintptr
}

type bitmapInfo struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
	Colors        [1]uint32 // RGBQUAD bmiColors[1]; unused for 32-bit BI_RGB
}

// Tray is the running tray icon. Its window and message loop live on ONE OS thread, like the
// clipboard worker: Win32 windows belong to the thread that created them, and only that thread
// receives their messages.
type Tray struct {
	opt            Options
	hwnd           uintptr // written before Start returns, read-only afterwards
	icon           uintptr
	ownIcon        bool
	taskbarCreated uint32

	mu    sync.Mutex
	queue []notice

	lastPath string // file to reveal when the newest notification is clicked (tray thread only)

	ready     chan error
	done      chan struct{}
	closeOnce sync.Once
}

type notice struct{ title, body, path string }

// The window procedure is a plain C callback, so it can't be a method; it finds the Tray through
// this pointer. beam has at most one tray.
var current atomic.Pointer[Tray]

var (
	wndProcOnce sync.Once
	wndProcPtr  uintptr
)

// Start creates the tray icon and returns once it's visible (or failed).
func Start(opt Options) (*Tray, error) {
	t := &Tray{opt: opt, ready: make(chan error, 1), done: make(chan struct{})}
	if !current.CompareAndSwap(nil, t) {
		return nil, errors.New("tray already running")
	}
	// syscall.NewCallback turns a Go func into a C function pointer. Windows can't free those,
	// and a process may only make a limited number, so make exactly one, ever.
	wndProcOnce.Do(func() { wndProcPtr = syscall.NewCallback(wndProc) })

	go t.run()
	if err := <-t.ready; err != nil {
		<-t.done
		current.Store(nil)
		return nil, err
	}
	return t, nil
}

// Notify shows a notification. Safe from any goroutine and never blocks: it queues the notice and
// pokes the tray thread with PostMessage (which only appends to the thread's message queue).
func (t *Tray) Notify(title, body, path string) {
	t.mu.Lock()
	if len(t.queue) < 32 { // a burst of shares shouldn't pile up unboundedly
		t.queue = append(t.queue, notice{title, body, path})
	}
	t.mu.Unlock()
	procPostMessageW.Call(t.hwnd, wmDrainNotices, 0, 0)
}

// Close removes the icon and stops the tray thread. Safe to call more than once.
func (t *Tray) Close() {
	t.closeOnce.Do(func() { procPostMessageW.Call(t.hwnd, wmClose, 0, 0) })
	<-t.done
	current.CompareAndSwap(t, nil)
}

func (t *Tray) run() {
	defer close(t.done)
	runtime.LockOSThread() // never unlocked: the thread dies with this goroutine (as in clipboard)

	hinst, _, _ := procGetModuleHandleW.Call(0)
	className := utf16Ptr("beamTrayWindow")
	wc := wndClassEx{
		CbSize:        uint32(unsafe.Sizeof(wndClassEx{})),
		LpfnWndProc:   wndProcPtr,
		HInstance:     hinst,
		LpszClassName: className,
	}
	// A second Start in the same process finds the class already registered (error 1410); fine.
	if r, _, e := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 && e != syscall.Errno(1410) {
		t.ready <- fmt.Errorf("RegisterClassEx: %w", e)
		return
	}

	// An ordinary top-level window that's simply never shown. NOT a message-only window: those
	// don't receive broadcast messages, and we need the "TaskbarCreated" broadcast below.
	hwnd, _, e := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(utf16Ptr("beam"))), 0, 0, 0, 0, 0, 0, 0, hinst, 0)
	if hwnd == 0 {
		t.ready <- fmt.Errorf("CreateWindowEx: %w", e)
		return
	}
	t.hwnd = hwnd
	t.icon, t.ownIcon = makeIcon()
	defer func() {
		if t.ownIcon {
			procDestroyIcon.Call(t.icon)
		}
	}()

	// Explorer broadcasts "TaskbarCreated" after it restarts (a crash, or killing it in Task
	// Manager). Every tray icon disappears then, and apps must add theirs again. Most hobby tray
	// apps miss this and silently vanish.
	r, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(utf16Ptr("TaskbarCreated"))))
	t.taskbarCreated = uint32(r)

	if err := t.addIcon(); err != nil {
		procDestroyWindow.Call(hwnd)
		t.ready <- err
		return
	}
	t.ready <- nil

	// The message loop: block until a message arrives, dispatch it to wndProc, repeat.
	// GetMessage returns 0 for WM_QUIT (posted by WM_DESTROY below) and -1 on error.
	var m winMsg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// wndProc runs on the tray thread for every message sent to our window.
func wndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	t := current.Load()
	if t == nil || hwnd != t.hwnd {
		r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
		return r
	}
	switch uint32(msg) {
	case wmTrayCallback:
		// With NOTIFYICON_VERSION_4, the low 16 bits of lParam say what happened.
		switch uint32(lParam & 0xFFFF) {
		case ninSelect, ninKeySelect:
			t.openFolder()
		case wmContextMenu:
			t.showMenu()
		case ninBalloonUserClick:
			if t.lastPath != "" {
				go reveal(t.lastPath)
			} else {
				t.openFolder()
			}
		}
		return 0
	case wmDrainNotices:
		t.drainNotices()
		return 0
	case wmClose:
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		t.removeIcon()
		procPostQuitMessage.Call(0)
		return 0
	}
	if t.taskbarCreated != 0 && uint32(msg) == t.taskbarCreated {
		t.addIcon() // Explorer restarted: put the icon back
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return r
}

func (t *Tray) baseData() notifyIconData {
	return notifyIconData{CbSize: uint32(unsafe.Sizeof(notifyIconData{})), HWnd: t.hwnd, UID: trayID}
}

func (t *Tray) addIcon() error {
	d := t.baseData()
	d.UFlags = nifMessage | nifIcon | nifTip | nifShowTip
	d.UCallbackMessage = wmTrayCallback
	d.HIcon = t.icon
	copyUTF16(d.SzTip[:], t.opt.Tooltip)
	if r, _, e := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&d))); r == 0 {
		return fmt.Errorf("Shell_NotifyIcon(add): %w", e)
	}
	// Opt in to the modern behaviour (NIN_SELECT, WM_CONTEXTMENU, tooltips only with NIF_SHOWTIP).
	d.UVersion = notifyIconVersion4
	procShellNotifyIconW.Call(nimSetVersion, uintptr(unsafe.Pointer(&d)))
	return nil
}

func (t *Tray) removeIcon() {
	d := t.baseData()
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&d)))
}

func (t *Tray) drainNotices() {
	t.mu.Lock()
	q := t.queue
	t.queue = nil
	t.mu.Unlock()
	for _, n := range q {
		d := t.baseData()
		d.UFlags = nifInfo
		copyUTF16(d.SzInfoTitle[:], n.title)
		copyUTF16(d.SzInfo[:], n.body)
		d.DwInfoFlags = niifUser | niifLargeIc
		d.HBalloonIcon = t.icon
		procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&d)))
		t.lastPath = n.path
	}
}

func (t *Tray) showMenu() {
	m, _, _ := procCreatePopupMenu.Call()
	if m == 0 {
		return
	}
	defer procDestroyMenu.Call(m)
	appendMenu(m, mfString, cmdOpenFolder, "Open download folder")
	if t.opt.OnCopyFingerprint != nil {
		appendMenu(m, mfString, cmdCopyFingerprint, "Copy TLS fingerprint")
	}
	autostartOn := false
	if t.opt.AutostartEnabled != nil && t.opt.OnToggleAutostart != nil {
		autostartOn = t.opt.AutostartEnabled()
		flags := uintptr(mfString)
		if autostartOn {
			flags |= mfChecked
		}
		appendMenu(m, flags, cmdAutostart, "Start with Windows")
	}
	appendMenu(m, mfSeparator, 0, "")
	appendMenu(m, mfString, cmdQuit, "Quit beam")

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	// Two classic Win32 quirks (Microsoft KB135788): the window must be in the foreground or the
	// menu won't close when you click elsewhere, and a dummy message afterwards makes a second
	// right-click work properly.
	procSetForegroundWindow.Call(t.hwnd)
	cmd, _, _ := procTrackPopupMenu.Call(m, tpmReturnCmd|tpmNoNotify|tpmRightButton|tpmBottomAlign,
		uintptr(pt.X), uintptr(pt.Y), 0, t.hwnd, 0)
	procPostMessageW.Call(t.hwnd, wmNull, 0, 0)

	switch cmd {
	case cmdOpenFolder:
		t.openFolder()
	case cmdCopyFingerprint:
		go func() {
			if err := t.opt.OnCopyFingerprint(); err != nil {
				t.Notify("beam", "Couldn't copy the fingerprint: "+err.Error(), "")
				return
			}
			t.Notify("beam", "TLS fingerprint copied to the clipboard.", "")
		}()
	case cmdAutostart:
		enable := !autostartOn
		go func() {
			if err := t.opt.OnToggleAutostart(enable); err != nil {
				t.Notify("beam", "Couldn't change Start with Windows: "+err.Error(), "")
				return
			}
			if enable {
				t.Notify("beam", "beam will start when you sign in to Windows.", "")
			} else {
				t.Notify("beam", "beam won't start with Windows anymore.", "")
			}
		}()
	case cmdQuit:
		if t.opt.OnQuit != nil {
			go t.opt.OnQuit()
		}
	}
}

func (t *Tray) openFolder() {
	if t.opt.DownloadDir != "" {
		go exec.Command("explorer.exe", t.opt.DownloadDir).Run() // explorer's exit code is meaningless
	}
}

// reveal opens Explorer with the file selected. explorer.exe parses its command line its own way
// and wants /select,"C:\path with spaces\file.jpg". Go's normal argument quoting would wrap the
// whole /select,... argument in quotes, which Explorer misreads, so we write the line ourselves.
func reveal(path string) {
	cmd := exec.Command("explorer.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `explorer.exe /select,"` + path + `"`}
	cmd.Run()
}

// makeIcon builds the icon from icon.Pixels. If anything fails, it falls back to the stock
// application icon (ownIcon=false: stock icons must not be destroyed).
func makeIcon() (hicon uintptr, owned bool) {
	px := icon.Pixels()
	bi := bitmapInfo{
		Size: 40, Width: icon.Size,
		Height:   -icon.Size, // negative = rows go top to bottom, matching icon.Pixels
		Planes:   1,
		BitCount: 32,
	}
	var bits uintptr
	color, _, _ := procCreateDIBSection.Call(0, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if color != 0 && bits != 0 {
		defer procDeleteObject.Call(color)
		// 0xAARRGGBB in little-endian memory is the bytes B,G,R,A: exactly a 32-bit DIB's layout.
		procRtlMoveMemory.Call(bits, uintptr(unsafe.Pointer(&px[0])), uintptr(len(px)*4))
		mask := make([]byte, icon.Size*icon.Size/8) // 1 bit per pixel, all 0; alpha does the work
		hbmMask, _, _ := procCreateBitmap.Call(icon.Size, icon.Size, 1, 1, uintptr(unsafe.Pointer(&mask[0])))
		if hbmMask != 0 {
			defer procDeleteObject.Call(hbmMask)
			ii := iconInfo{FIcon: 1, HbmMask: hbmMask, HbmColor: color}
			if h, _, _ := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii))); h != 0 {
				return h, true // CreateIconIndirect copied the bitmaps; the defers free ours
			}
		}
	}
	h, _, _ := procLoadIconW.Call(0, idiApplication)
	return h, false
}

func appendMenu(m uintptr, flags, id uintptr, text string) {
	var p uintptr
	if text != "" {
		p = uintptr(unsafe.Pointer(utf16Ptr(text)))
	}
	procAppendMenuW.Call(m, flags, id, p)
}

// copyUTF16 writes s into a fixed-size, NUL-terminated WCHAR buffer, truncating safely.
func copyUTF16(dst []uint16, s string) {
	u := truncateUTF16(utf16.Encode([]rune(s)), len(dst))
	copy(dst, u)
	dst[len(u)] = 0
}

func utf16Ptr(s string) *uint16 {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil { // only if s contains NUL, which our fixed strings never do
		p, _ = syscall.UTF16PtrFromString("?")
	}
	return p
}
