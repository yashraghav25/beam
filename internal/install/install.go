// Package install puts beam on a Windows PC and takes it off again, PER USER: everything lives
// under your own profile and HKEY_CURRENT_USER, so no admin rights are needed. The one exception is
// the inbound firewall rule, which Windows only lets administrators create: for that single step
// beam re-launches itself elevated (one UAC prompt), and you can decline it.
//
//	beam install     copy to %LOCALAPPDATA%\Programs\beam, Start menu entry, Settings > Apps entry,
//	                 firewall rule (UAC). Re-running it upgrades in place and keeps your data.
//	beam uninstall   undo all of that. Your config, token and certificate stay unless -purge;
//	                 received files in Downloads\beam are never deleted.
//	beam autostart   on | off | status: the opt-in "Start with Windows" (also a tray menu item).
//
// This file holds the pure helpers (paths, exact command lines). They're tested on every OS;
// the Windows-only effects live in install_windows.go.
package install

import (
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf16"
)

var ErrUnsupported = errors.New("install/uninstall/autostart are only available on Windows")

const (
	ConsoleExe = "beam.exe"
	TrayExe    = "beam-tray.exe"
	IconFile   = "beam.ico"
	RepoURL    = "https://github.com/yashraghav25/beam"
)

// Layout is every location install touches. Tests substitute temporary ones.
type Layout struct {
	InstallDir   string // %LOCALAPPDATA%\Programs\beam (the per-user "Program Files")
	StartMenuLnk string // %APPDATA%\Microsoft\Windows\Start Menu\Programs\beam.lnk
	UninstallKey string // HKCU\...\Uninstall\beam: what Settings > Apps lists
	RunKey       string // HKCU\...\Run: programs started at sign-in
	ApprovedKey  string // HKCU\...\StartupApproved\Run: Task Manager's enable/disable switch
	RunValue     string // the value name used in RunKey / ApprovedKey
	LogFile      string // %LOCALAPPDATA%\beam\beam.jsonl, used by the no-console tray build
}

// DefaultLayout builds the real locations from the environment.
func DefaultLayout(getenv func(string) string) (Layout, error) {
	local, roaming := getenv("LOCALAPPDATA"), getenv("APPDATA")
	if local == "" || roaming == "" {
		return Layout{}, errors.New("LOCALAPPDATA / APPDATA are not set (not running as a normal Windows user?)")
	}
	const cv = `Software\Microsoft\Windows\CurrentVersion`
	return Layout{
		InstallDir:   filepath.Join(local, "Programs", "beam"),
		StartMenuLnk: filepath.Join(roaming, "Microsoft", "Windows", "Start Menu", "Programs", "beam.lnk"),
		UninstallKey: cv + `\Uninstall\beam`,
		RunKey:       cv + `\Run`,
		ApprovedKey:  cv + `\Explorer\StartupApproved\Run`,
		RunValue:     "beam",
		LogFile:      filepath.Join(local, "beam", "beam.jsonl"),
	}, nil
}

// FirewallRuleName is the inbound rule beam install creates. Different from the M0 dev script's
// "beam-dev-tcp-<port>" so the two never fight; both can exist.
func FirewallRuleName(port int) string { return fmt.Sprintf("beam-tcp-%d", port) }

// netshAddArgs: allow inbound TCP on the port, from the local subnet only (never the internet),
// on Private networks only (home Wi-Fi, not a cafe). Port-based, not program-based: every
// rebuild changes the exe path, which a program rule would stop matching. No spaces in any token, so no quoting questions for netsh.
func netshAddArgs(port int) []string {
	return []string{"advfirewall", "firewall", "add", "rule",
		"name=" + FirewallRuleName(port), "dir=in", "action=allow", "protocol=TCP",
		fmt.Sprintf("localport=%d", port), "remoteip=localsubnet", "profile=private"}
}

func netshDeleteArgs(port int) []string {
	return []string{"advfirewall", "firewall", "delete", "rule", "name=" + FirewallRuleName(port)}
}

// quote wraps a Windows path in double quotes for a command line. Paths can't contain '"', so
// that's all the escaping a path needs.
func quote(path string) string { return `"` + path + `"` }

// uninstallString is what Settings > Apps > Uninstall runs. -pause keeps the console window open
// at the end, because Windows opens a fresh console that would otherwise vanish before you can
// read what happened.
func uninstallString(installedConsoleExe string) string {
	return quote(installedConsoleExe) + " uninstall -pause"
}

// autostartCommand is the command stored in the Run key. Run values are not expanded like a
// shell would, so every path is absolute and quoted. The no-console tray build gets -log-file,
// because otherwise its output goes nowhere.
func autostartCommand(exe string, isTrayBuild bool, logFile string) string {
	if isTrayBuild {
		return quote(exe) + " -log-file " + quote(logFile)
	}
	return quote(exe)
}

// approvedDisabled interprets Task Manager's StartupApproved value. Undocumented but stable for
// years: the first byte is even (02, 06) when the entry is enabled and odd (03, 07) when the user
// disabled it in Task Manager > Startup apps; the rest is the time it was disabled. Missing or
// empty means enabled.
func approvedDisabled(b []byte) bool { return len(b) > 0 && b[0]&1 == 1 }

// encodedCommand turns a PowerShell script into the -EncodedCommand form: base64 of UTF-16LE.
//
// Why: passing a script through -Command goes through TWO rounds of command-line parsing (the
// Windows one, then PowerShell's), and quotes, $ and ; are each treated specially in one of
// them. Base64 contains none of those characters, so the script arrives exactly as written.
func encodedCommand(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, len(u)*2)
	for i, c := range u {
		b[2*i], b[2*i+1] = byte(c), byte(c>>8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// shortcutScript creates a .lnk through the WScript.Shell COM object. The paths arrive in
// environment variables, NOT pasted into the script text: data stays data, so a path containing
// an apostrophe or "$(...)" can never turn into code (the same idea as SQL parameters).
const shortcutScript = `$ErrorActionPreference = 'Stop'
$s = (New-Object -ComObject WScript.Shell).CreateShortcut($env:BEAM_LNK)
$s.TargetPath = $env:BEAM_TARGET
$s.Arguments = $env:BEAM_ARGS
$s.WorkingDirectory = $env:BEAM_WORKDIR
$s.IconLocation = $env:BEAM_ICON + ',0'
$s.Description = 'beam: receive text and files from your phone'
$s.Save()`

// selfDeleteScript deletes a running program's own file once it has exited. Windows can't delete
// an .exe while it runs, so uninstall starts this script hidden and in the background.
//
// v1.5.0 used "wait ~2 s, then delete" and was wrong: from Settings > Apps, beam stays alive at
// "Press Enter to close this window" for as long as you read it, so the delete ran too early,
// failed, and left beam.exe behind. The rule it broke: wait for the EVENT (that exact process
// exiting), never for a guessed amount of time.
//
//  1. Get-Process by PID, but only trust it if its Path is the file we're deleting: if beam has
//     already exited and Windows recycled the PID for some other program, we don't wait on that.
//  2. WaitForExit blocks on the process handle (up to 24 h; the window can be left open).
//  3. Retry the delete briefly: an antivirus scan can keep the file locked just after exit.
//  4. Remove the folder only if it's now empty (Directory.Delete with recursive = false), so
//     anything you put in it yourself survives.
//
// Paths and PID arrive as environment variables, never pasted into the script (see shortcutScript).
const selfDeleteScript = `$ErrorActionPreference = 'SilentlyContinue'
$f = $env:BEAM_DEL_FILE
$d = $env:BEAM_DEL_DIR
$p = Get-Process -Id ([int]$env:BEAM_DEL_PID)
if ($p -and $p.Path -eq $f) { [void]$p.WaitForExit(86400000) }
for ($i = 0; $i -lt 60; $i++) {
  Remove-Item -LiteralPath $f -Force
  if (-not (Test-Path -LiteralPath $f)) { break }
  Start-Sleep -Milliseconds 500
}
if (-not (Test-Path -LiteralPath $f)) { [IO.Directory]::Delete($d, $false) }`

// selfDeleteEnv is the data for selfDeleteScript.
func selfDeleteEnv(pid int, file, dir string) []string {
	return []string{"BEAM_DEL_PID=" + strconv.Itoa(pid), "BEAM_DEL_FILE=" + file, "BEAM_DEL_DIR=" + dir}
}

// ErrNestedElevation is returned when a process that beam itself started as administrator tries
// to start ANOTHER elevated process. An elevated process gets no UAC prompt for that, so without
// this check one bug could chain admin processes forever (it happened once, in a test binary).
var ErrNestedElevation = errors.New("refusing to elevate again from an already-elevated beam (nested elevation)")

var elevatedChild atomic.Bool

// MarkElevatedChild records that this process was started by runElevated (it carries the hidden
// -elevated flag). Environment variables can't carry this marker: a process elevated through UAC
// is created by a Windows service with a fresh environment, so it has to be on the command line.
func MarkElevatedChild() { elevatedChild.Store(true) }

// ElevatedParams is the exact parameter string runElevated hands to the elevated beam: the fixed
// command plus the -elevated marker. Exported so cmd/beam can test that its parser accepts it
// (if the two halves ever disagree, the elevated child fails and the firewall rule is never made).
func ElevatedParams(args ...string) string {
	return strings.Join(append(append([]string{}, args...), "-elevated"), " ")
}

// isUnder reports whether path is inside dir (case-insensitively, as Windows paths are).
func isUnder(path, dir string) bool {
	rel, err := filepath.Rel(strings.ToLower(filepath.Clean(dir)), strings.ToLower(filepath.Clean(path)))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// safeToPurge guards -purge: it only ever deletes a folder named exactly "beam". A wrong path
// (an empty environment variable, a typo) must never turn into deleting a whole profile.
func safeToPurge(dir string) bool {
	clean := filepath.Clean(dir)
	return filepath.IsAbs(clean) && strings.EqualFold(filepath.Base(clean), "beam")
}

// ErrRealSystemInTest is returned when code running inside a test binary ("go test") tries to
// change the real machine: the real Run/Uninstall registry keys, the real Start menu, the
// firewall, or a UAC prompt.
var ErrRealSystemInTest = errors.New(`refusing to change the real system from a test binary ` +
	`(tests must use a Layout with registry keys under Software\beam-test-* and paths under the temp folder)`)

// TestKeyPrefix is the only registry area tests may write to (each test deletes its own key).
const TestKeyPrefix = `Software\beam-test-`

// guardTest is the safety net behind every side effect in this package. Outside tests it allows
// everything. Inside a test binary it allows only a fully sandboxed Layout: every registry key
// under TestKeyPrefix and every file path under the temp folder. A test that forgets to sandbox
// (or a command-level test that reaches the real DefaultLayout) gets an error, not a changed PC.
func guardTest(l Layout, inTest bool, tempDir string) error {
	if !inTest {
		return nil
	}
	for _, k := range []string{l.UninstallKey, l.RunKey, l.ApprovedKey} {
		if !strings.HasPrefix(strings.ToLower(k), strings.ToLower(TestKeyPrefix)) {
			return ErrRealSystemInTest
		}
	}
	for _, p := range []string{l.InstallDir, l.StartMenuLnk, l.LogFile} {
		if tempDir == "" || !filepath.IsAbs(p) || !isUnder(p, tempDir) {
			return ErrRealSystemInTest
		}
	}
	return nil
}
