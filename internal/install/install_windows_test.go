//go:build windows

package install

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yashraghav25/beam/internal/winreg"
)

// TestInstallUninstall_Sandboxed runs a real install and uninstall against a SANDBOX layout:
// temporary folders for the program and the shortcut, and registry keys under
// HKCU\Software\beam-test-<pid> instead of the real Uninstall / Run keys. No firewall step.
// Opt-in because it starts PowerShell (to create a .lnk):
//
//	$env:BEAM_INSTALL_TEST=1; go test ./internal/install/ -v -count=1; Remove-Item Env:BEAM_INSTALL_TEST
func TestInstallUninstall_Sandboxed(t *testing.T) {
	if os.Getenv("BEAM_INSTALL_TEST") != "1" {
		t.Skip("runs PowerShell and writes test registry keys; set BEAM_INSTALL_TEST=1 to run")
	}
	root := fmt.Sprintf(`Software\beam-test-%d`, os.Getpid())
	t.Cleanup(func() { winreg.DeleteTree(root) })
	tmp := t.TempDir()
	l := Layout{
		InstallDir:   filepath.Join(tmp, "Programs", "beam"),
		StartMenuLnk: filepath.Join(tmp, "StartMenu", "beam.lnk"),
		UninstallKey: root + `\Uninstall\beam`,
		RunKey:       root + `\Run`,
		ApprovedKey:  root + `\StartupApproved\Run`,
		RunValue:     "beam",
		LogFile:      filepath.Join(tmp, "Local", "beam", "beam.jsonl"),
	}
	src := filepath.Join(tmp, "zip")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, ConsoleExe), []byte("console build"), 0o755)
	os.WriteFile(filepath.Join(src, TrayExe), []byte("tray build"), 0o755)

	var out bytes.Buffer
	if err := Install(Options{Layout: l, SourceDir: src, Version: "v9.9.9", Port: 53318, Out: &out}); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	t.Log("\n" + out.String())

	for _, f := range []string{ConsoleExe, TrayExe, IconFile} {
		if _, err := os.Stat(filepath.Join(l.InstallDir, f)); err != nil {
			t.Errorf("%s not installed: %v", f, err)
		}
	}
	if _, err := os.Stat(l.StartMenuLnk); err != nil {
		t.Errorf("shortcut not created: %v", err)
	}
	if v, err := winreg.GetString(l.UninstallKey, "DisplayVersion"); err != nil || v != "v9.9.9" {
		t.Errorf("DisplayVersion = %q, %v", v, err)
	}
	if v, _ := winreg.GetString(l.UninstallKey, "UninstallString"); !strings.HasSuffix(v, `beam.exe" uninstall -pause`) {
		t.Errorf("UninstallString = %q", v)
	}

	// Autostart: off by default, on/off round trip, and Task Manager's "disabled" is respected.
	if on, _, _ := AutostartStatus(l); on {
		t.Error("autostart must be OFF after install")
	}
	if err := SetAutostart(l, true, filepath.Join(l.InstallDir, ConsoleExe)); err != nil {
		t.Fatal(err)
	}
	on, cmd, _ := AutostartStatus(l)
	if !on || !strings.Contains(cmd, TrayExe) || !strings.Contains(cmd, "-log-file") {
		t.Errorf("autostart on=%v cmd=%q; want the no-console build with -log-file", on, cmd)
	}
	winreg.SetBinary(l.ApprovedKey, l.RunValue, []byte{3, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}) // as Task Manager "Disable" does
	if on, _, _ := AutostartStatus(l); on {
		t.Error("disabled in Task Manager must read as OFF")
	}
	SetAutostart(l, true, filepath.Join(l.InstallDir, ConsoleExe))
	if on, _, _ := AutostartStatus(l); !on {
		t.Error("enabling in beam must override Task Manager's disable")
	}

	// Re-install = upgrade in place, keeping the autostart choice.
	os.WriteFile(filepath.Join(src, ConsoleExe), []byte("console build v2"), 0o755)
	out.Reset()
	if err := Install(Options{Layout: l, SourceDir: src, Version: "v9.9.10", Port: 53318, Out: &out}); err != nil {
		t.Fatalf("re-install: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(l.InstallDir, ConsoleExe)); string(b) != "console build v2" {
		t.Error("upgrade didn't replace the program")
	}
	if on, _, _ := AutostartStatus(l); !on {
		t.Error("upgrade must keep 'start with Windows' on")
	}

	// A file of the user's own in the install folder must survive uninstall.
	mine := filepath.Join(l.InstallDir, "my-notes.txt")
	os.WriteFile(mine, []byte("mine"), 0o644)
	purge := filepath.Join(tmp, "Roaming", "beam")
	os.MkdirAll(purge, 0o700)
	os.WriteFile(filepath.Join(purge, "config.json"), []byte("{}"), 0o600)

	out.Reset()
	if err := Uninstall(UninstallOptions{Layout: l, Port: 53318, PurgeDirs: []string{purge, tmp}, Out: &out}); err == nil {
		t.Error("purging a folder not named \"beam\" must be refused (reported as a problem)")
	}
	t.Log("\n" + out.String())
	for _, f := range []string{ConsoleExe, TrayExe, IconFile} {
		if _, err := os.Stat(filepath.Join(l.InstallDir, f)); err == nil {
			t.Errorf("%s still installed after uninstall", f)
		}
	}
	if _, err := os.Stat(mine); err != nil {
		t.Error("uninstall deleted a file it didn't create")
	}
	if _, err := os.Stat(l.StartMenuLnk); err == nil {
		t.Error("shortcut still there")
	}
	if winreg.KeyExists(l.UninstallKey) {
		t.Error("Settings > Apps entry still there")
	}
	if on, _, _ := AutostartStatus(l); on {
		t.Error("autostart still on after uninstall")
	}
	if _, err := os.Stat(purge); err == nil {
		t.Error("-purge didn't remove the beam data folder")
	}
	if _, err := os.Stat(tmp); err != nil {
		t.Error("-purge removed a folder NOT named beam!")
	}
}

// TestSelfDelete_WaitsForTheProcess reproduces the v1.5.0 bug: the uninstaller window stays open
// (beam still running) longer than the old fixed 2-second delay. A copy of this test binary plays
// beam.exe: it runs from a temp "install folder" for 4 s while the self-delete helper is already
// waiting. The file and folder must be gone shortly after it exits, not before and not never.
// A second folder holds a file beam didn't create: the exe goes, the folder (and the file) stay.
//
//	$env:BEAM_INSTALL_TEST=1; go test ./internal/install/ -v -count=1 -run SelfDelete
func TestSelfDelete_WaitsForTheProcess(t *testing.T) {
	if os.Getenv("BEAM_INSTALL_TEST") != "1" {
		t.Skip("starts PowerShell and child processes; set BEAM_INSTALL_TEST=1 to run")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, foreign := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "Programs", "beam")
		exe := filepath.Join(dir, ConsoleExe)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := copyFile(self, exe); err != nil {
			t.Fatal(err)
		}
		mine := filepath.Join(dir, "notes.txt")
		if foreign {
			os.WriteFile(mine, []byte("mine"), 0o644)
		}

		child := exec.Command(exe, "-test.run=^TestHelperSleep$")
		child.Env = append(os.Environ(), "BEAM_HELPER_SLEEP=4s")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		if err := scheduleSelfDelete(child.Process.Pid, exe, dir); err != nil {
			t.Fatal(err)
		}

		time.Sleep(2500 * time.Millisecond) // past the old 2 s delay; "beam" is still running
		if _, err := os.Stat(exe); err != nil {
			t.Fatalf("exe gone while its process was still running?! %v", err)
		}
		if err := child.Wait(); err != nil {
			t.Fatalf("helper process: %v", err)
		}
		exited := time.Now()

		deadline := exited.Add(20 * time.Second) // PowerShell start-up + antivirus retries
		for {
			_, errExe := os.Stat(exe)
			_, errDir := os.Stat(dir)
			exeGone, dirGone := os.IsNotExist(errExe), os.IsNotExist(errDir)
			if exeGone && dirGone == !foreign {
				t.Logf("foreign=%v: removed %v after the process exited", foreign, time.Since(exited).Round(100*time.Millisecond))
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("foreign=%v: after 20 s exeGone=%v dirGone=%v (want exe gone, folder gone=%v)", foreign, exeGone, dirGone, !foreign)
			}
			time.Sleep(200 * time.Millisecond)
		}
		if foreign {
			if _, err := os.Stat(mine); err != nil {
				t.Error("self-delete removed a file beam didn't create")
			}
		}
	}
}

// TestHelperSleep is not a real test: it's the stand-in "beam.exe" for the test above.
func TestHelperSleep(t *testing.T) {
	d, err := time.ParseDuration(os.Getenv("BEAM_HELPER_SLEEP"))
	if err != nil {
		t.Skip("helper process for TestSelfDelete_WaitsForTheProcess")
	}
	time.Sleep(d)
}

// The self-delete helper is a real side effect, so tests may only aim it at the temp folder.
func TestSelfDelete_RefusesRealPathsInTests(t *testing.T) {
	err := scheduleSelfDelete(1, `C:\Program Files\beam\beam.exe`, `C:\Program Files\beam`)
	if !errors.Is(err, ErrRealSystemInTest) {
		t.Fatalf("err = %v; want ErrRealSystemInTest", err)
	}
}

// An elevated beam (it carries -elevated) must never start another elevated process.
func TestRunElevated_RefusesNested(t *testing.T) {
	MarkElevatedChild()
	t.Cleanup(func() { elevatedChild.Store(false) })
	if err := runElevated(`C:\nope.exe`, "firewall", "add", "-port", "1"); !errors.Is(err, ErrNestedElevation) {
		t.Fatalf("err = %v; want ErrNestedElevation", err)
	}
}
