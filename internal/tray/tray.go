// Package tray puts beam in the Windows notification area ("system tray"): an icon with a menu,
// and notifications when text or files arrive.
//
// The Windows implementation (tray_windows.go) uses raw Win32: a hidden window, its message loop
// on one locked OS thread, and Shell_NotifyIcon. On Windows 10/11 the tray's "balloon" notices
// are displayed as real toast notifications, which avoids the COM/WinRT machinery toasts
// otherwise need. Elsewhere Start returns ErrUnsupported and beam runs without a tray.
package tray

import "errors"

var ErrUnsupported = errors.New("tray not supported on this platform")

// Options configures the tray. Every callback runs on its OWN goroutine, never on the tray's
// thread, so a slow callback (copying to the clipboard, shutting the server down) can't freeze
// the icon or the menu.
type Options struct {
	Tooltip           string       // shown when hovering the icon (truncated to 127 characters)
	DownloadDir       string       // opened by "Open download folder" and by clicking the icon
	OnCopyFingerprint func() error // the tray confirms success or failure with a notification
	OnQuit            func()

	// "Start with Windows" menu item, shown only if both are set. AutostartEnabled is asked
	// every time the menu opens, so the tick always matches reality (including Task Manager).
	AutostartEnabled  func() bool
	OnToggleAutostart func(enable bool) error
}

// truncateUTF16 cuts s so it fits in a Windows fixed-size UTF-16 buffer of n units INCLUDING
// the terminating NUL, never splitting a surrogate pair (emoji are 2 UTF-16 units).
func truncateUTF16(units []uint16, n int) []uint16 {
	if len(units) < n {
		return units
	}
	cut := n - 1
	if cut > 0 && units[cut-1] >= 0xD800 && units[cut-1] <= 0xDBFF { // a high surrogate at the end
		cut--
	}
	return units[:cut]
}
