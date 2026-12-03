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
//	$env:BEAM_CLIPBOARD_TEST=1; go test ./internal/clipboard/ -v; Remove-Item Env:BEAM_CLIPBOARD_TEST
func requireOptIn(t *testing.T) {
	t.Helper()
	if os.Getenv("BEAM_CLIPBOARD_TEST") != "1" {
		t.Skip("uses your real clipboard; set BEAM_CLIPBOARD_TEST=1 to run")
	}
}

var (
	procGetClipboardData = user32.NewProc("GetClipboardData")
	procGlobalSize       = kernel32.NewProc("GlobalSize")
)

func TestRoundTrip(t *testing.T) {
	requireOptIn(t)
	for _, mode := range []string{"hwnd0", "window"} {
		t.Run("beam="+mode, func(t *testing.T) { roundTrip(t, mode == "window") })
	}
}

func roundTrip(t *testing.T, useWindow bool) {
	c, err := newWindows(useWindow)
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
		if err := setWithTimeout(c, s, 2*time.Second); err != nil {
			t.Fatalf("SetText(%q): %v", s, err)
		}
		if got, want := readClipboard(t), NormalizeNewlines(s); got != want {
			t.Fatalf("clipboard = %q, want %q", got, want)
		}
	}

	// Stopping beam destroys its owner window. The copied text must survive that: you should be
	// able to quit beam and still paste.
	const last = "survives shutdown"
	if err := setWithTimeout(c, last, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if got := readClipboard(t); got != last {
		t.Fatalf("after Close, clipboard = %q, want %q", got, last)
	}
}

// TestBusy: while ANOTHER PROGRAM holds the clipboard, beam must give up with ErrBusy at its
// deadline instead of writing anyway or hanging, and must recover once the program lets go.
//
// The "other program" is this test binary re-run as a helper (TestHelperHoldClipboard). It holds
// the clipboard both ways real programs do: with no owner window, and with its own window.
//
// History: the first version held the clipboard from a goroutine in THIS process, tried only once
// and carried on silently if that failed, so it proved nothing. A 2x2 experiment then showed
// that beam with no owner window got in while a no-window program held the clipboard, so
// NewSystem now uses an owner window. This test enforces that (docs/DESIGN.md D1c).
func TestBusy(t *testing.T) {
	requireOptIn(t)
	for _, holderMode := range []string{"hwnd0", "window"} {
		t.Run("holder="+holderMode, func(t *testing.T) {
			c, err := NewSystem()
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()

			release := holdClipboardInOtherProcess(t, holderMode)
			start := time.Now()
			err = setWithTimeout(c, "should not land", 300*time.Millisecond)
			elapsed := time.Since(start)
			release()

			if !errors.Is(err, ErrBusy) {
				t.Fatalf("while another program held the clipboard: err = %v, want ErrBusy", err)
			}
			if elapsed > time.Second {
				t.Fatalf("took %v to give up; deadline was 300ms", elapsed)
			}
			if err := setWithTimeout(c, "after release", 2*time.Second); err != nil {
				t.Fatalf("after release: %v", err)
			}
			if got := readClipboard(t); got != "after release" {
				t.Fatalf("after release, clipboard = %q", got)
			}
		})
	}
}

// TestDiagnoseSameProcessHold never fails. It answers a question about Windows itself: does
// a second thread in the SAME process, opening with no owner window (hwnd 0), get blocked by the
// first? It logs the answer. Run with -v to see it.
func TestDiagnoseSameProcessHold(t *testing.T) {
	requireOptIn(t)
	held := make(chan bool)
	release := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := openWithRetry(ctx, 0); err != nil {
			held <- false
			return
		}
		held <- true
		<-release
		procCloseClipboard.Call()
	}()
	if !<-held {
		t.Skip("could not open the clipboard from the holder thread")
	}

	runtime.LockOSThread()
	r, _, _ := procOpenClipboard.Call(0)
	if r != 0 {
		procCloseClipboard.Call()
	}
	runtime.UnlockOSThread()
	close(release)

	if r != 0 {
		t.Log("RESULT: a second thread in the same process COULD open the clipboard while the first held it (hwnd 0 opens are not exclusive within one process)")
	} else {
		t.Log("RESULT: a second thread in the same process was BLOCKED (hwnd 0 opens are exclusive per thread)")
	}
}

// TestHelperHoldClipboard is not a real test. When BEAM_HOLD_CLIPBOARD is "hwnd0" or "window"
// it acts as the "other program" for TestBusy: open the clipboard (with no window, or with
// its own hidden window like a normal app), print "held", and hold until stdin closes.
// This re-run-the-test-binary trick is how Go's own os/exec tests fake a second process.
func TestHelperHoldClipboard(t *testing.T) {
	mode := os.Getenv("BEAM_HOLD_CLIPBOARD")
	if mode == "" {
		t.Skip("helper process for TestBusy")
	}
	runtime.LockOSThread()
	var hwnd uintptr
	if mode == "window" {
		var err error
		if hwnd, err = createMessageWindow(); err != nil {
			fmt.Println("window failed:", err)
			os.Exit(2)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := openWithRetry(ctx, hwnd); err != nil {
		fmt.Println("open failed:", err)
		os.Exit(2)
	}
	fmt.Println("held")
	_, _ = io.Copy(io.Discard, os.Stdin) // returns when the parent closes our stdin
	procCloseClipboard.Call()
	os.Exit(0) // exit directly so the test framework prints nothing more
}

// holdClipboardInOtherProcess starts the helper, waits until it really holds the clipboard, and
// returns a function that makes it let go and waits for it to exit.
func holdClipboardInOtherProcess(t *testing.T, mode string) (release func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldClipboard$")
	cmd.Env = append(os.Environ(), "BEAM_HOLD_CLIPBOARD="+mode)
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

func setWithTimeout(c System, s string, d time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return c.SetText(ctx, s)
}

// readClipboard reads CF_UNICODETEXT back, copying through RtlMoveMemory so we never convert a
// raw address into a Go pointer.
func readClipboard(t *testing.T) string {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := openWithRetry(ctx, 0); err != nil {
		t.Fatal(err)
	}
	defer procCloseClipboard.Call()

	h, _, e := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		t.Fatalf("GetClipboardData: %v", e)
	}
	size, _, _ := procGlobalSize.Call(h)
	ptr, _, e := procGlobalLock.Call(h)
	if ptr == 0 {
		t.Fatalf("GlobalLock: %v", e)
	}
	defer procGlobalUnlock.Call(h)

	buf := make([]uint16, size/2)
	if len(buf) == 0 {
		return ""
	}
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), ptr, size)
	return syscall.UTF16ToString(buf) // stops at the NUL terminator
}
