//go:build windows

package install

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/yashraghav25/beam/internal/fsutil"
	"github.com/yashraghav25/beam/internal/icon"
	"github.com/yashraghav25/beam/internal/winreg"
)

// Options for Install.
type Options struct {
	Layout    Layout
	SourceDir string // folder holding beam.exe (and ideally beam-tray.exe) to install
	Version   string
	Port      int
	Firewall  bool // add the inbound rule (one UAC prompt)
	Out       io.Writer
}

// Install copies beam into place and registers it. Safe to run again: it upgrades in place.
func Install(o Options) error {
	l := o.Layout
	if err := testGuard(l); err != nil {
		return err
	}
	srcConsole := filepath.Join(o.SourceDir, ConsoleExe)
	if _, err := os.Stat(srcConsole); err != nil {
		return fmt.Errorf("%s not found in %s", ConsoleExe, o.SourceDir)
	}
	srcTray := filepath.Join(o.SourceDir, TrayExe)
	_, err := os.Stat(srcTray)
	haveTray := err == nil

	if err := os.MkdirAll(l.InstallDir, 0o755); err != nil {
		return err
	}
	// 1. Copy the programs (skipped when running "install" from the installed copy itself).
	files := []string{ConsoleExe}
	if haveTray {
		files = append(files, TrayExe)
	}
	if !samePath(o.SourceDir, l.InstallDir) {
		for _, f := range files {
			if err := copyFile(filepath.Join(o.SourceDir, f), filepath.Join(l.InstallDir, f)); err != nil {
				return fmt.Errorf("copying %s: %w (is beam still running? quit it from the tray first)", f, err)
			}
		}
	}
	fmt.Fprintf(o.Out, "  installed to   %s\n", l.InstallDir)

	ico, err := icon.ICO()
	if err != nil {
		return err
	}
	iconPath := filepath.Join(l.InstallDir, IconFile)
	if err := fsutil.WriteFileAtomic(iconPath, ico, 0o644); err != nil {
		return err
	}

	// 2. Start menu shortcut. Prefer the no-console build: starting beam from the Start menu
	// should give a tray icon, not a terminal window.
	target, args := filepath.Join(l.InstallDir, ConsoleExe), ""
	if haveTray {
		target, args = filepath.Join(l.InstallDir, TrayExe), "-log-file "+quote(l.LogFile)
	} else {
		fmt.Fprintf(o.Out, "  note: %s not found next to %s, so the Start menu entry opens a console.\n        Use a release zip, or build it: go build -ldflags \"-H=windowsgui\" -o %s ./cmd/beam\n", TrayExe, ConsoleExe, TrayExe)
	}
	if err := createShortcut(l.StartMenuLnk, target, args, l.InstallDir, iconPath); err != nil {
		return fmt.Errorf("creating the Start menu shortcut: %w", err)
	}
	fmt.Fprintf(o.Out, "  start menu     %s\n", l.StartMenuLnk)

	// 3. Settings > Apps entry, so beam can be uninstalled like any other program.
	k := l.UninstallKey
	installedConsole := filepath.Join(l.InstallDir, ConsoleExe)
	var size int64
	for _, f := range append(files, IconFile) {
		if st, err := os.Stat(filepath.Join(l.InstallDir, f)); err == nil {
			size += st.Size()
		}
	}
	for _, kv := range [][2]string{
		{"DisplayName", "beam"},
		{"DisplayVersion", o.Version},
		{"Publisher", "beam (local, open source)"},
		{"DisplayIcon", iconPath},
		{"InstallLocation", l.InstallDir},
		{"UninstallString", uninstallString(installedConsole)},
		{"InstallDate", time.Now().Format("20060102")},
		{"URLInfoAbout", RepoURL},
		{"Comments", "Receive text and files from your Android phone over your own Wi-Fi."},
	} {
		if err := winreg.SetString(k, kv[0], kv[1]); err != nil {
			return err
		}
	}
	winreg.SetDWORD(k, "NoModify", 1) // hide "Modify"/"Repair": there's nothing to modify
	winreg.SetDWORD(k, "NoRepair", 1)
	winreg.SetDWORD(k, "EstimatedSize", uint32(size/1024)) // in KB, shown in Settings > Apps
	fmt.Fprintln(o.Out, "  settings > apps: listed (uninstall from there)")

	// 4. If "Start with Windows" is already on (an older install), point it at the new copy.
	if on, _, _ := AutostartStatus(l); on {
		if err := SetAutostart(l, true, filepath.Join(l.InstallDir, ConsoleExe)); err == nil {
			fmt.Fprintln(o.Out, "  start with Windows: was on, now points at the installed copy")
		}
	}

	// 5. Firewall: the only step that needs admin, so the only UAC prompt.
	if o.Firewall {
		fmt.Fprintln(o.Out, "  firewall rule: Windows will ask for permission (UAC) ...")
		switch err := runElevated(installedConsole, "firewall", "add", "-port", fmt.Sprint(o.Port)); {
		case err == nil:
			fmt.Fprintf(o.Out, "  firewall rule  %s added (TCP %d, local subnet, Private networks)\n", FirewallRuleName(o.Port), o.Port)
		case errors.Is(err, ErrElevationDeclined):
			fmt.Fprintf(o.Out, "  firewall rule  SKIPPED (permission declined). The phone can't connect until it exists:\n                 run  beam.exe firewall add -port %d  in an admin terminal\n", o.Port)
		default:
			fmt.Fprintf(o.Out, "  firewall rule  FAILED: %v\n", err)
		}
	}
	return nil
}

// UninstallOptions for Uninstall.
type UninstallOptions struct {
	Layout    Layout
	Port      int
	Firewall  bool     // remove the inbound rule (one UAC prompt)
	PurgeDirs []string // beam's own data folders to delete with -purge (each must be named "beam")
	Out       io.Writer
}

// Uninstall reverses Install. Each step is idempotent: a half-finished uninstall can simply be
// run again.
func Uninstall(o UninstallOptions) error {
	l := o.Layout
	if err := testGuard(l); err != nil {
		return err
	}
	var problems []string
	note := func(err error, what string) {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			problems = append(problems, fmt.Sprintf("%s: %v", what, err))
		}
	}

	note(SetAutostart(l, false, ""), "start with Windows")
	note(os.Remove(l.StartMenuLnk), "start menu shortcut")
	note(winreg.DeleteTree(l.UninstallKey), "settings > apps entry")
	fmt.Fprintln(o.Out, "  removed start with Windows, Start menu entry and Settings > Apps entry")

	if o.Firewall {
		fmt.Fprintln(o.Out, "  firewall rule: Windows will ask for permission (UAC) ...")
		self, _ := os.Executable()
		switch err := runElevated(self, "firewall", "remove", "-port", fmt.Sprint(o.Port)); {
		case err == nil:
			fmt.Fprintf(o.Out, "  firewall rule  %s removed\n", FirewallRuleName(o.Port))
		case errors.Is(err, ErrElevationDeclined):
			fmt.Fprintf(o.Out, "  firewall rule  left in place (permission declined); remove it later with  beam.exe firewall remove -port %d  as admin\n", o.Port)
		default:
			note(err, "firewall rule")
		}
	}

	// Program files. The running executable can't delete itself, so it's handed to a delayed,
	// hidden helper (see selfDeleteScript). Anything else you put in the folder is left alone.
	self, _ := os.Executable()
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	selfInside := isUnder(self, l.InstallDir)
	for _, f := range []string{TrayExe, IconFile, ConsoleExe} {
		p := filepath.Join(l.InstallDir, f)
		if selfInside && samePath(p, self) {
			continue
		}
		note(os.Remove(p), f)
	}
	if selfInside {
		if err := scheduleSelfDelete(os.Getpid(), self, l.InstallDir); err != nil {
			note(err, "scheduling removal of "+filepath.Base(self))
		}
		fmt.Fprintf(o.Out, "  program files removed (%s is deleted as soon as this window closes)\n", filepath.Base(self))
	} else {
		fmt.Fprintln(o.Out, "  program files removed")
		if err := os.Remove(l.InstallDir); errors.Is(err, syscall.Errno(145)) { // ERROR_DIR_NOT_EMPTY
			fmt.Fprintf(o.Out, "  kept           %s (it contains files beam didn't put there)\n", l.InstallDir)
		} else {
			note(err, "install folder")
		}
	}

	for _, d := range o.PurgeDirs {
		if !safeToPurge(d) {
			problems = append(problems, "refusing to purge "+d+" (only folders named \"beam\" are ever deleted)")
			continue
		}
		note(os.RemoveAll(d), "purging "+d)
		fmt.Fprintf(o.Out, "  purged         %s\n", d)
	}

	if len(problems) > 0 {
		return fmt.Errorf("uninstall finished with problems:\n  %s", strings.Join(problems, "\n  "))
	}
	return nil
}

// AutostartStatus reports whether beam starts with Windows: the Run entry exists AND Task Manager
// hasn't disabled it. Reading Task Manager's switch too means the tray checkbox never lies.
func AutostartStatus(l Layout) (on bool, command string, err error) {
	command, err = winreg.GetString(l.RunKey, l.RunValue)
	if errors.Is(err, fs.ErrNotExist) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	approved, err := winreg.GetBinary(l.ApprovedKey, l.RunValue)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, command, err
	}
	return !approvedDisabled(approved), command, nil
}

// SetAutostart turns "Start with Windows" on or off. runningExe is any beam executable; if the
// no-console beam-tray.exe sits next to it, that's what gets started (no terminal at sign-in).
func SetAutostart(l Layout, enable bool, runningExe string) error {
	if err := testGuard(l); err != nil {
		return err
	}
	if !enable {
		if err := winreg.DeleteValue(l.RunKey, l.RunValue); err != nil {
			return err
		}
		return winreg.DeleteValue(l.ApprovedKey, l.RunValue)
	}
	exe, isTray := runningExe, strings.EqualFold(filepath.Base(runningExe), TrayExe)
	if tray := filepath.Join(filepath.Dir(runningExe), TrayExe); !isTray {
		if _, err := os.Stat(tray); err == nil {
			exe, isTray = tray, true
		}
	}
	if err := winreg.SetString(l.RunKey, l.RunValue, autostartCommand(exe, isTray, l.LogFile)); err != nil {
		return err
	}
	// Turning it on in beam overrides an earlier "Disabled" in Task Manager.
	return winreg.DeleteValue(l.ApprovedKey, l.RunValue)
}

// FirewallAdd creates the inbound rule (replacing any old one). Needs admin.
func FirewallAdd(port int) error {
	if testing.Testing() {
		return ErrRealSystemInTest // a developer running "go test" as admin would get a real rule
	}
	exec.Command("netsh", netshDeleteArgs(port)...).Run() // ignore "no rules match"
	out, err := exec.Command("netsh", netshAddArgs(port)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("netsh: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// FirewallRemove deletes the inbound rule. Needs admin. Already gone is fine.
func FirewallRemove(port int) error {
	if testing.Testing() {
		return ErrRealSystemInTest
	}
	out, err := exec.Command("netsh", netshDeleteArgs(port)...).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "No rules match") {
		return fmt.Errorf("netsh: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// testGuard applies guardTest with the real "am I inside go test?" answer. testing.Testing
// (Go 1.21+) exists for exactly this: production code that must behave differently under tests.
func testGuard(l Layout) error {
	return guardTest(l, testing.Testing(), os.TempDir())
}

// ---------------------------------------------------------------- Win32 helpers

var ErrElevationDeclined = errors.New("the UAC prompt was declined")

var (
	shell32                 = syscall.NewLazyDLL("shell32.dll")
	kernel32                = syscall.NewLazyDLL("kernel32.dll")
	procShellExecuteExW     = shell32.NewProc("ShellExecuteExW")
	procWaitForSingleObject = kernel32.NewProc("WaitForSingleObject")
	procGetExitCodeProcess  = kernel32.NewProc("GetExitCodeProcess")
	procCloseHandle         = kernel32.NewProc("CloseHandle")
)

// shellExecuteInfo mirrors SHELLEXECUTEINFOW (112 bytes on 64-bit; checked at compile time).
type shellExecuteInfo struct {
	CbSize       uint32
	FMask        uint32
	Hwnd         uintptr
	LpVerb       *uint16
	LpFile       *uint16
	LpParameters *uint16
	LpDirectory  *uint16
	NShow        int32
	HInstApp     uintptr
	LpIDList     uintptr
	LpClass      *uint16
	HkeyClass    uintptr
	DwHotKey     uint32
	HIcon        uintptr
	HProcess     uintptr
}

var _ [112 - unsafe.Sizeof(shellExecuteInfo{})]byte
var _ [unsafe.Sizeof(shellExecuteInfo{}) - 112]byte

// runElevated runs exe with args AS ADMINISTRATOR and waits for it.
//
// The "runas" verb of ShellExecuteEx is what makes Windows show the UAC prompt; a normal
// exec.Command can't elevate. Only beam's own fixed "firewall add|remove -port N" command is ever
// run this way: nothing from the network or the user's text reaches an elevated process.
//
// The elevated child may run as a DIFFERENT Windows account (a standard user typing an admin's
// password), with a different %APPDATA%. That's why "beam firewall" takes -port explicitly and
// never reads or creates a config file.
func runElevated(exe string, args ...string) error {
	if elevatedChild.Load() {
		return ErrNestedElevation
	}
	if testing.Testing() {
		// Never from a test: the prompt blocks "go test" until it times out, and saying Yes would
		// run the TEST binary as admin, which would run every test (this one included) elevated.
		return ErrRealSystemInTest
	}
	info := shellExecuteInfo{
		FMask:        0x00000040 | 0x00000100, // SEE_MASK_NOCLOSEPROCESS (give us a handle) | SEE_MASK_NOASYNC
		LpVerb:       ptr("runas"),
		LpFile:       ptr(exe),
		LpParameters: ptr(ElevatedParams(args...)), // fixed tokens, no spaces: no quoting needed
		NShow:        0,                            // SW_HIDE: no console window flashes up
	}
	info.CbSize = uint32(unsafe.Sizeof(info))
	if r, _, e := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&info))); r == 0 {
		if e == syscall.Errno(1223) { // ERROR_CANCELLED: the user clicked "No"
			return ErrElevationDeclined
		}
		return fmt.Errorf("ShellExecuteEx: %w", e)
	}
	defer procCloseHandle.Call(info.HProcess)
	// The UAC prompt was inside ShellExecuteEx (SEE_MASK_NOASYNC), so from here we only wait for
	// netsh, which takes well under a second. Bounded anyway: an INFINITE wait is how one stuck
	// process freezes everything above it.
	switch ev, _, e := procWaitForSingleObject.Call(info.HProcess, uintptr(elevatedWait/time.Millisecond)); ev {
	case 0: // WAIT_OBJECT_0: it exited
	case 0x102: // WAIT_TIMEOUT
		return fmt.Errorf("elevated %q did not finish within %v (it may still be running)", strings.Join(args, " "), elevatedWait)
	default: // WAIT_FAILED
		return fmt.Errorf("waiting for elevated %q: %v", strings.Join(args, " "), e)
	}
	var code uint32
	procGetExitCodeProcess.Call(info.HProcess, uintptr(unsafe.Pointer(&code)))
	if code != 0 {
		return fmt.Errorf("elevated %q exited with code %d", strings.Join(args, " "), code)
	}
	return nil
}

func createShortcut(lnk, target, args, workdir, iconPath string) error {
	if err := os.MkdirAll(filepath.Dir(lnk), 0o755); err != nil {
		return err
	}
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-EncodedCommand", encodedCommand(shortcutScript))
	cmd.Env = append(os.Environ(),
		"BEAM_LNK="+lnk, "BEAM_TARGET="+target, "BEAM_ARGS="+args, "BEAM_WORKDIR="+workdir, "BEAM_ICON="+iconPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// elevatedWait bounds how long runElevated waits for the elevated child AFTER the UAC prompt.
const elevatedWait = 2 * time.Minute

// scheduleSelfDelete starts selfDeleteScript hidden in the background, to delete file (owned by
// process pid) and then dir if it's empty. It returns immediately; the script outlives us.
//
// Process flags: CREATE_NO_WINDOW gives the helper its own invisible console, so closing the
// uninstall window can't take it down. CREATE_BREAKAWAY_FROM_JOB lets it outlive us even if
// whatever started beam put it in a Job that kills its members on exit; if that Job forbids
// breaking away, CreateProcess fails with "access denied" and we retry without the flag.
func scheduleSelfDelete(pid int, file, dir string) error {
	if testing.Testing() && !(isUnder(file, os.TempDir()) && isUnder(dir, os.TempDir())) {
		return ErrRealSystemInTest
	}
	const createNoWindow, breakaway = 0x08000000, 0x01000000
	start := func(flags uint32) error {
		cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
			"-EncodedCommand", encodedCommand(selfDeleteScript))
		cmd.Env = append(os.Environ(), selfDeleteEnv(pid, file, dir)...)
		cmd.Dir = os.TempDir() // never the folder being deleted: a process's current folder is locked
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: flags}
		if err := cmd.Start(); err != nil {
			return err
		}
		return cmd.Process.Release() // we never Wait: it has to outlive us
	}
	if err := start(createNoWindow | breakaway); err == nil {
		return nil
	}
	return start(createNoWindow)
}

// copyFile copies src to dst atomically (temp file + rename), so an interrupted upgrade never
// leaves a half-written beam.exe.
func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(dst, b, 0o755)
}

func samePath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func ptr(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}
