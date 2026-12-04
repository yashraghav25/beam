//go:build windows && (amd64 || arm64)

package tray

import (
	"os"
	"testing"
	"time"
)

// TestTray_Live shows a real tray icon and a real notification for a few seconds. Opt-in, because
// it puts things on your screen:
//
//	$env:BEAM_TRAY_TEST=1; go test ./internal/tray/ -run Live -v -count=1; Remove-Item Env:BEAM_TRAY_TEST
//
// Watch for: the blue beam icon by the clock, then a notification "beam: tray test".
func TestTray_Live(t *testing.T) {
	if os.Getenv("BEAM_TRAY_TEST") != "1" {
		t.Skip("shows a tray icon and a notification; set BEAM_TRAY_TEST=1 to run")
	}
	tr, err := Start(Options{Tooltip: "beam tray test", DownloadDir: os.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Start(Options{}); err == nil {
		t.Error("a second tray in the same process should be refused")
	}

	tr.Notify("beam: tray test", "If you can read this, notifications work. Emoji 🚀 and हिंदी too.", "")
	time.Sleep(4 * time.Second)

	done := make(chan struct{})
	go func() { tr.Close(); tr.Close(); close(done) }() // Close must be safe to call twice
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Close hung: the message loop didn't exit")
	}

	// After Close, a new tray can start (the window class is reused, error 1410 tolerated).
	tr2, err := Start(Options{Tooltip: "beam tray test 2"})
	if err != nil {
		t.Fatalf("restart after Close: %v", err)
	}
	tr2.Close()
}
