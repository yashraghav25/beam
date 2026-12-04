package install

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestDefaultLayout(t *testing.T) {
	env := map[string]string{"LOCALAPPDATA": filepath.FromSlash("/u/AppData/Local"), "APPDATA": filepath.FromSlash("/u/AppData/Roaming")}
	l, err := DefaultLayout(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if l.InstallDir != filepath.FromSlash("/u/AppData/Local/Programs/beam") {
		t.Errorf("InstallDir = %s", l.InstallDir)
	}
	if !strings.HasSuffix(l.StartMenuLnk, filepath.Join("Start Menu", "Programs", "beam.lnk")) {
		t.Errorf("StartMenuLnk = %s", l.StartMenuLnk)
	}
	if !strings.HasSuffix(l.UninstallKey, `\Uninstall\beam`) || !strings.HasSuffix(l.RunKey, `\CurrentVersion\Run`) {
		t.Errorf("registry keys = %s / %s", l.UninstallKey, l.RunKey)
	}
	if _, err := DefaultLayout(func(string) string { return "" }); err == nil {
		t.Error("missing environment variables must be an error, not paths like \\Programs\\beam")
	}
}

func TestCommandLines(t *testing.T) {
	exe := `C:\Users\Ragha Raghav\AppData\Local\Programs\beam\beam.exe`
	if got := uninstallString(exe); got != `"`+exe+`" uninstall -pause` {
		t.Errorf("uninstallString = %s", got)
	}
	tray := `C:\Users\Ragha Raghav\AppData\Local\Programs\beam\beam-tray.exe`
	log := `C:\Users\Ragha Raghav\AppData\Local\beam\beam.jsonl`
	if got := autostartCommand(tray, true, log); got != `"`+tray+`" -log-file "`+log+`"` {
		t.Errorf("autostartCommand(tray) = %s", got)
	}
	if got := autostartCommand(exe, false, log); got != `"`+exe+`"` {
		t.Errorf("autostartCommand(console) = %s", got)
	}
}

func TestSelfDeleteScript(t *testing.T) {
	s := selfDeleteScript
	for _, must := range []string{
		"$env:BEAM_DEL_PID", "$env:BEAM_DEL_FILE", "$env:BEAM_DEL_DIR", // data arrives as env vars
		"WaitForExit",              // waits for the process itself, not a guessed delay (the v1.5.0 bug)
		"$p.Path -eq $f",           // ...and only for OUR process, not a program that reused the PID
		"Delete($d, $false)",       // folder removed only when empty
		"Remove-Item -LiteralPath", // -LiteralPath: [ ] in a path are not wildcards
	} {
		if !strings.Contains(s, must) {
			t.Errorf("selfDeleteScript lacks %q", must)
		}
	}
	for _, never := range []string{"-Recurse", "ping", `C:\`, "Start-Sleep -Seconds"} {
		if strings.Contains(s, never) {
			t.Errorf("selfDeleteScript must not contain %q", never)
		}
	}
	env := selfDeleteEnv(42, `C:\x\beam.exe`, `C:\x`)
	want := []string{"BEAM_DEL_PID=42", `BEAM_DEL_FILE=C:\x\beam.exe`, `BEAM_DEL_DIR=C:\x`}
	if strings.Join(env, "|") != strings.Join(want, "|") {
		t.Errorf("selfDeleteEnv = %q, want %q", env, want)
	}
}

func TestNetshArgs(t *testing.T) {
	add := strings.Join(netshAddArgs(53318), " ")
	for _, want := range []string{"name=beam-tcp-53318", "dir=in", "protocol=TCP", "localport=53318", "remoteip=localsubnet", "profile=private"} {
		if !strings.Contains(add, want) {
			t.Errorf("netsh add is missing %q: %s", want, add)
		}
	}
	for _, a := range netshAddArgs(53318) {
		if strings.ContainsAny(a, ` "`) {
			t.Errorf("netsh arg %q contains a space or quote; netsh's parsing would need care", a)
		}
	}
	if del := strings.Join(netshDeleteArgs(53318), " "); !strings.Contains(del, "delete rule name=beam-tcp-53318") {
		t.Errorf("netsh delete = %s", del)
	}
}

func TestEncodedCommand(t *testing.T) {
	script := `$x = 'it''s $(dangerous)'; Write-Output "🚀"`
	raw, err := base64.StdEncoding.DecodeString(encodedCommand(script))
	if err != nil || len(raw)%2 != 0 {
		t.Fatalf("not base64 of UTF-16: %v", err)
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8 // little-endian
	}
	if got := string(utf16.Decode(u)); got != script {
		t.Fatalf("round trip = %q", got)
	}
	if !strings.Contains(shortcutScript, "$env:BEAM_TARGET") || strings.Contains(shortcutScript, `C:\`) {
		t.Error("shortcut paths must come from environment variables, never be pasted into the script")
	}
}

func TestApprovedDisabled(t *testing.T) {
	cases := map[string]struct {
		b    []byte
		want bool
	}{
		"missing":   {nil, false},
		"enabled":   {[]byte{2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, false},
		"enabled6":  {[]byte{6, 0, 0, 0}, false},
		"disabled":  {[]byte{3, 0, 0, 0, 0xAB, 0xCD, 0, 0, 0, 0, 0, 0}, true},
		"disabled7": {[]byte{7}, true},
	}
	for name, tc := range cases {
		if got := approvedDisabled(tc.b); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

func TestIsUnderAndSafeToPurge(t *testing.T) {
	dir := filepath.FromSlash("/u/Local/Programs/beam")
	if !isUnder(filepath.Join(dir, "beam.exe"), dir) {
		t.Error("a file in the folder should be 'under' it")
	}
	if isUnder(filepath.FromSlash("/u/Local/Programs/beam-other/x.exe"), dir) {
		t.Error("a sibling folder with a longer name is NOT under it")
	}
	if isUnder(filepath.FromSlash("/tmp/go-build123/beam.test"), dir) {
		t.Error("a test binary elsewhere is not under the install folder")
	}

	// "Absolute" differs per OS: on Windows `\u\beam` has no drive letter, so it is relative to
	// the current drive and safeToPurge (rightly) refuses it. abs() builds real absolute paths.
	for _, ok := range []string{"/u/AppData/Roaming/beam", "/u/AppData/Local/BEAM"} {
		if !safeToPurge(abs(ok)) {
			t.Errorf("%s should be purgeable", abs(ok))
		}
	}
	for _, bad := range []string{"", "beam", "/", "/u/AppData/Roaming", "/u", "/u/AppData/Roaming/beam/.."} {
		if safeToPurge(abs(bad)) {
			t.Errorf("%q must NEVER be purgeable", abs(bad))
		}
	}
	// A rooted path without a drive letter is not absolute on Windows: refuse it there.
	if runtime.GOOS == "windows" && safeToPurge(`\u\AppData\Roaming\beam`) {
		t.Error(`a drive-relative path like \u\...\beam must not be purgeable`)
	}
}

func TestGuardTest(t *testing.T) {
	tmp := t.TempDir()
	sandbox := Layout{
		InstallDir:   filepath.Join(tmp, "Programs", "beam"),
		StartMenuLnk: filepath.Join(tmp, "StartMenu", "beam.lnk"),
		UninstallKey: TestKeyPrefix + `1\Uninstall\beam`,
		RunKey:       TestKeyPrefix + `1\Run`,
		ApprovedKey:  TestKeyPrefix + `1\StartupApproved\Run`,
		LogFile:      filepath.Join(tmp, "beam.jsonl"),
	}
	if err := guardTest(sandbox, true, tmp); err != nil {
		t.Fatalf("a fully sandboxed layout must be allowed in tests: %v", err)
	}

	real, err := DefaultLayout(func(k string) string {
		return map[string]string{"LOCALAPPDATA": filepath.Join(tmp, "L"), "APPDATA": filepath.Join(tmp, "R")}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := guardTest(real, true, tmp); !errors.Is(err, ErrRealSystemInTest) {
		t.Fatalf("the REAL registry keys must be refused in tests even with temp paths: err = %v", err)
	}
	if err := guardTest(real, false, tmp); err != nil {
		t.Fatalf("outside tests nothing is refused: %v", err)
	}

	for name, mutate := range map[string]func(*Layout){
		"start menu outside temp": func(l *Layout) { l.StartMenuLnk = abs("/u/Start Menu/beam.lnk") },
		"relative install dir":    func(l *Layout) { l.InstallDir = "beam" },
		"one real key":            func(l *Layout) { l.RunKey = `Software\Microsoft\Windows\CurrentVersion\Run` },
		"no temp dir known":       func(*Layout) {},
	} {
		l, dir := sandbox, tmp
		mutate(&l)
		if name == "no temp dir known" {
			dir = ""
		}
		if err := guardTest(l, true, dir); !errors.Is(err, ErrRealSystemInTest) {
			t.Errorf("%s: err = %v; want ErrRealSystemInTest", name, err)
		}
	}
}

// abs makes a slash path absolute on this OS (Windows needs a drive letter).
func abs(p string) string {
	if p == "" || !strings.HasPrefix(p, "/") {
		return filepath.FromSlash(p)
	}
	if runtime.GOOS == "windows" {
		return `C:` + filepath.FromSlash(p)
	}
	return filepath.FromSlash(p)
}
