//go:build windows

package install

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
