// Package clipboard puts text on the operating system clipboard.
//
// Only Windows has a real implementation (clipboard_windows.go). On other systems NewSystem
// returns ErrUnsupported and beam falls back to Fake, so the rest of the program can still be
// developed and tested on Linux.
package clipboard

import (
	"context"
	"errors"
	"strings"
	"time"
)

var (
	// ErrBusy means another program held the clipboard for longer than the caller's deadline.
	// It's temporary: retrying a moment later usually works. The server maps it to 503.
	ErrBusy = errors.New("clipboard busy")

	ErrClosed      = errors.New("clipboard closed")
	ErrUnsupported = errors.New("system clipboard not supported on this OS")
)

// Options controls how a piece of text is placed on the clipboard.
type Options struct {
	// Sensitive marks the text so Windows keeps it out of clipboard history (Win+V) and cloud
	// clipboard sync, and asks well-behaved clipboard managers to ignore it.
	Sensitive bool
	// ClearAfter, if > 0 and Sensitive is set, clears the clipboard after this long, but ONLY if
	// it still holds this exact text. If you've copied anything since, it's left alone.
	ClearAfter time.Duration
}

// System is what beam needs from a clipboard.
type System interface {
	// SetText replaces the clipboard contents with text. It returns ErrBusy (possibly wrapped)
	// if it couldn't get the clipboard before ctx expired. text must not contain NUL bytes.
	SetText(ctx context.Context, text string, opt Options) error
	Close() error
}

// NormalizeNewlines converts every line ending to Windows' CRLF ("\r\n").
//
// Phones send "\n". Many Windows programs (Notepad before 2018, a lot of older and line-of-
// business apps) treat a bare "\n" as no line break at all, so pasted text would become one
// long line. Steps: first collapse everything to "\n" (so existing "\r\n" doesn't become
// "\r\r\n"), then expand.
func NormalizeNewlines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n") // lone "\r": old Mac line endings
	return strings.ReplaceAll(s, "\n", "\r\n")
}
