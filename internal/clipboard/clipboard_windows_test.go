//go:build windows

package clipboard

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// These tests use the REAL Windows clipboard, so they overwrite whatever you had copied.
// They only run when you opt in:
//
//	$env:BEAM_CLIPBOARD_TEST=1; go test ./internal/clipboard/ -v -count=1; Remove-Item Env:BEAM_CLIPBOARD_TEST
func requireOptIn(t *testing.T) {
	t.Helper()
	if os.Getenv("BEAM_CLIPBOARD_TEST") != "1" {
		t.Skip("uses your real clipboard; set BEAM_CLIPBOARD_TEST=1 to run")
	}
}

var (
	procGetClipboardData       = user32.NewProc("GetClipboardData")
	procIsClipboardFormatAvail = user32.NewProc("IsClipboardFormatAvailable")
	procGlobalSize             = kernel32.NewProc("GlobalSize")
)

// ---------------------------------------------------------------- M2: basic copy and busy

func TestRoundTrip(t *testing.T) {
	requireOptIn(t)
	for _, mode := range []string{"hwnd0", "window"} {
		t.Run("beam="+mode, func(t *testing.T) { roundTrip(t, mode == "window") })
	}
}

func roundTrip(t *testing.T, useWindow bool) {
	c, err := newWindows(useWindow, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	for _, s := range []string{
		"hello from beam",
		"line one\nline two\n",
		"emoji 🚀 and हिंदी and 日本語",
		"https://example.com/a?b=c&d=e#frag",
	} {
		if err := setWithTimeout(c, s, Options{}, 2*time.Second); err != nil {
			t.Fatalf("SetText(%q): %v", s, err)
		}
		if got, want := mustRead(t), NormalizeNewlines(s); got != want {
			t.Fatalf("clipboard = %q, want %q", got, want)
		}
	}

	// Stopping beam destroys its owner window. Normal (non-sensitive) text must survive that:
	// you should be able to quit beam and still paste.
	const last = "survives shutdown"
	if err := setWithTimeout(c, last, Options{}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if got := mustRead(t); got != last {
		t.Fatalf("after Close, clipboard = %q, want %q", got, last)
	}
}

// TestBusy: while ANOTHER PROGRAM holds the clipboard, beam must give up with ErrBusy at its
// deadline instead of writing anyway or hanging, and must recover once the program lets go.
//
// The "other program" is this test binary re-run as a helper (TestHelperProcess). It holds the
// clipboard both ways real programs do: with no owner window, and with its own window.
//
// History: the first version held the clipboard from a goroutine in THIS process, tried only once
// and carried on silently if that failed, so it proved nothing. A 2x2 experiment then showed
// that beam with no owner window got in while a no-window program held the clipboard, so
// NewSystem now uses an owner window. This test enforces that (docs/DESIGN.md D1c).
func TestBusy(t *testing.T) {
	requireOptIn(t)
	for _, holderMode := range []string{"hwnd0", "window"} {
		t.Run("holder="+holderMode, func(t *testing.T) {
			c, err := NewSystem(nil)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()

			release := holdClipboardInOtherProcess(t, holderMode)
			start := time.Now()
			err = setWithTimeout(c, "should not land", Options{}, 300*time.Millisecond)
			elapsed := time.Since(start)
			release()

			if !errors.Is(err, ErrBusy) {
				t.Fatalf("while another program held the clipboard: err = %v, want ErrBusy", err)
			}
			if elapsed > time.Second {
				t.Fatalf("took %v to give up; deadline was 300ms", elapsed)
			}
			if err := setWithTimeout(c, "after release", Options{}, 2*time.Second); err != nil {
				t.Fatalf("after release: %v", err)
			}
			if got := mustRead(t); got != "after release" {
				t.Fatalf("after release, clipboard = %q", got)
			}
		})
	}
}

// ---------------------------------------------------------------- M3: sensitive mode

// TestSensitiveMarkers: sensitive text carries every "don't record this" format, with the right
// values. Normal text carries none of them.
func TestSensitiveMarkers(t *testing.T) {
	requireOptIn(t)
	c, err := NewSystem(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if err := setWithTimeout(c, "hunter2", Options{Sensitive: true}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t); got != "hunter2" {
		t.Fatalf("clipboard = %q, want hunter2", got)
	}
	for _, f := range sensitiveFormats {
		v, ok := readDWORD(t, f.name)
		if !ok {
			t.Errorf("sensitive text is missing format %q", f.name)
			continue
		}
		if v != f.value {
			t.Errorf("format %q = %d, want %d", f.name, v, f.value)
		}
	}

	if err := setWithTimeout(c, "ordinary text", Options{}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	for _, f := range sensitiveFormats {
		if _, ok := readDWORD(t, f.name); ok {
			t.Errorf("ordinary text should not carry %q", f.name)
		}
	}
}

// TestSensitiveAutoClear: left alone, sensitive text disappears after ClearAfter.
func TestSensitiveAutoClear(t *testing.T) {
	requireOptIn(t)
	c, err := NewSystem(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if err := setWithTimeout(c, "secret", Options{Sensitive: true, ClearAfter: 300 * time.Millisecond}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if got, ok := tryRead(t); !ok || got != "secret" {
		t.Fatalf("right after copy: clipboard = %q (has text: %v), want secret", got, ok)
	}
	time.Sleep(900 * time.Millisecond)
	if got, ok := tryRead(t); ok {
		t.Fatalf("after ClearAfter: clipboard still has %q, want it cleared", got)
	}
}

// TestSensitiveKeepsUsersNewerCopy: if ANOTHER PROGRAM copies something after the secret, the
// auto-clear must leave the user's newer copy alone. This is the rule that makes auto-clear safe.
func TestSensitiveKeepsUsersNewerCopy(t *testing.T) {
	requireOptIn(t)
	c, err := NewSystem(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if err := setWithTimeout(c, "secret", Options{Sensitive: true, ClearAfter: 400 * time.Millisecond}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	const users = "something the user copied afterwards"
	writeFromOtherProcess(t, users)
	time.Sleep(900 * time.Millisecond)
	if got := mustRead(t); got != users {
		t.Fatalf("clipboard = %q, want the user's newer copy %q", got, users)
	}
}

// TestSensitiveNewerBeamTextCancelsClear: a later normal share from the phone replaces the
// secret, so the pending clear must not wipe the new text.
func TestSensitiveNewerBeamTextCancelsClear(t *testing.T) {
	requireOptIn(t)
	c, err := NewSystem(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if err := setWithTimeout(c, "secret", Options{Sensitive: true, ClearAfter: 300 * time.Millisecond}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := setWithTimeout(c, "a normal link", Options{}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	time.Sleep(900 * time.Millisecond)
	if got := mustRead(t); got != "a normal link" {
		t.Fatalf("clipboard = %q, want the newer normal text", got)
	}
}

// TestSensitiveClearedOnShutdown: if beam stops while a secret is still pending, it clears it
// right away rather than leaving it on the clipboard forever.
func TestSensitiveClearedOnShutdown(t *testing.T) {
	requireOptIn(t)
	c, err := NewSystem(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := setWithTimeout(c, "secret", Options{Sensitive: true, ClearAfter: time.Hour}, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if got, ok := tryRead(t); ok {
		t.Fatalf("after shutdown: clipboard still has %q, want it cleared", got)
	}
}

// ---------------------------------------------------------------- helper process

// TestHelperProcess is not a real test. When BEAM_HELPER is set, this test binary acts as
// "another program" (the same trick Go's own os/exec tests use to fake a second process):
//
//	hold-hwnd0 / hold-window: open the clipboard (no window / own window), print "held", and
//	                          hold it until stdin closes
//	write:                    copy BEAM_HELPER_TEXT to the clipboard like a normal app, print "written"
func TestHelperProcess(t *testing.T) {
	mode := os.Getenv("BEAM_HELPER")
	if mode == "" {
		t.Skip("helper process for TestBusy / TestSensitiveKeepsUsersNewerCopy")
	}
	runtime.LockOSThread()
	fail := func(msg string, err error) {
		fmt.Println(msg, err)
		os.Exit(2)
	}

	var hwnd uintptr
	if mode != "hold-hwnd0" {
		var err error
		if hwnd, err = createMessageWindow(); err != nil {
			fail("window failed:", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := openWithRetry(ctx, hwnd); err != nil {
		fail("open failed:", err)
	}

	if mode == "write" {
		if r, _, e := procEmptyClipboard.Call(); r == 0 {
			fail("EmptyClipboard:", e)
		}
		u16, _ := syscall.UTF16FromString(os.Getenv("BEAM_HELPER_TEXT"))
		if err := setGlobal(cfUnicodeText, unsafe.Pointer(&u16[0]), uintptr(len(u16)*2)); err != nil {
			fail("set:", err)
		}
		procCloseClipboard.Call()
		fmt.Println("written")
		os.Exit(0)
	}

	fmt.Println("held")
	_, _ = io.Copy(io.Discard, os.Stdin) // returns when the parent closes our stdin
	procCloseClipboard.Call()
	os.Exit(0) // exit directly so the test framework prints nothing more
}

func helperCmd(mode string, extraEnv ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(append(os.Environ(), "BEAM_HELPER="+mode), extraEnv...)
	return cmd
}

// holdClipboardInOtherProcess starts a helper, waits until it REALLY holds the clipboard
// (a test must prove its own setup), and returns a function that makes it let go.
func holdClipboardInOtherProcess(t *testing.T, mode string) (release func()) {
	t.Helper()
	cmd := helperCmd("hold-" + mode)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if strings.TrimSpace(line) != "held" {
		stdin.Close()
		cmd.Wait()
		t.Fatalf("helper did not get the clipboard: %q (%v)", strings.TrimSpace(line), err)
	}

	done := false
	release = func() {
		if done {
			return
		}
		done = true
		stdin.Close() // helper's io.Copy returns, it closes the clipboard and exits
		if err := cmd.Wait(); err != nil {
			t.Errorf("helper exited badly: %v", err)
		}
	}
	t.Cleanup(release) // released even if the test fails halfway
	return release
}

// writeFromOtherProcess copies text to the clipboard from a separate process, like the user
// pressing Ctrl+C in some other app.
func writeFromOtherProcess(t *testing.T, text string) {
	t.Helper()
	out, err := helperCmd("write", "BEAM_HELPER_TEXT="+text).Output()
	if err != nil || strings.TrimSpace(string(out)) != "written" {
		t.Fatalf("helper write failed: %q (%v)", strings.TrimSpace(string(out)), err)
	}
}

// ---------------------------------------------------------------- reading the clipboard back

func setWithTimeout(c System, s string, opt Options, d time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return c.SetText(ctx, s, opt)
}

func mustRead(t *testing.T) string {
	t.Helper()
	s, ok := tryRead(t)
	if !ok {
		t.Fatal("clipboard has no text")
	}
	return s
}

// tryRead returns the clipboard's text, or ok=false if it holds no text.
func tryRead(t *testing.T) (string, bool) {
	t.Helper()
	data, ok := readFormat(t, cfUnicodeText)
	if !ok || len(data) < 2 {
		return "", false
	}
	u16 := make([]uint16, len(data)/2)
	for i := range u16 {
		u16[i] = uint16(data[2*i]) | uint16(data[2*i+1])<<8 // UTF-16 little-endian
	}
	return syscall.UTF16ToString(u16), true // stops at the NUL terminator
}

// readDWORD reads a registered 4-byte format by name.
func readDWORD(t *testing.T, name string) (uint32, bool) {
	t.Helper()
	n, _ := syscall.UTF16PtrFromString(name)
	id, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(n)))
	data, ok := readFormat(t, id)
	if !ok || len(data) < 4 {
		return 0, false
	}
	return uint32(data[0]) | uint32(data[1])<<8 | uint32(data[2])<<16 | uint32(data[3])<<24, true
}

// readFormat copies one clipboard format's bytes out, via RtlMoveMemory so we never convert a
// raw address into a Go pointer.
func readFormat(t *testing.T, format uintptr) ([]byte, bool) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if r, _, _ := procIsClipboardFormatAvail.Call(format); r == 0 {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := openWithRetry(ctx, 0); err != nil {
		t.Fatal(err)
	}
	defer procCloseClipboard.Call()

	h, _, _ := procGetClipboardData.Call(format)
	if h == 0 {
		return nil, false
	}
	size, _, _ := procGlobalSize.Call(h)
	ptr, _, e := procGlobalLock.Call(h)
	if ptr == 0 {
		t.Fatalf("GlobalLock: %v", e)
	}
	defer procGlobalUnlock.Call(h)

	buf := make([]byte, size)
	if size > 0 {
		procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), ptr, size)
	}
	return buf, true
}
