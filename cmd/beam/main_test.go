package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/yashraghav25/beam/internal/config"
	"github.com/yashraghav25/beam/internal/install"
)

// runBeam runs the CLI in-process, like typing "beam <args>" in a terminal.
func runBeam(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errb bytes.Buffer
	err = run(args, &out, &errb)
	return out.String(), errb.String(), err
}

func readCfg(t *testing.T, path string) config.Config {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var c config.Config
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestToken_ShowMatchesConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	out, _, err := runBeam(t, "-config", path, "token")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(out), readCfg(t, path).Token; got != want {
		t.Fatalf("token printed %q, config has %q", got, want)
	}
	out2, _, _ := runBeam(t, "-config", path, "token", "show")
	if out2 != out {
		t.Fatal("'token' and 'token show' must print the same thing")
	}
}

func TestToken_Rotate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	old, _, _ := runBeam(t, "-config", path, "token")
	before := readCfg(t, path)

	// -port is a one-run override. Rotating must NOT make it permanent.
	out, notes, err := runBeam(t, "-config", path, "-port", "9999", "token", "rotate")
	if err != nil {
		t.Fatal(err)
	}
	after := readCfg(t, path)

	if strings.TrimSpace(out) == strings.TrimSpace(old) {
		t.Fatal("rotate printed the old token")
	}
	if strings.TrimSpace(out) != after.Token {
		t.Fatal("printed token differs from the saved one")
	}
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("stdout must be ONLY the token (so it can be captured), got %q", out)
	}
	if !strings.Contains(notes, "Update it in every phone shortcut") {
		t.Fatalf("missing guidance on stderr: %q", notes)
	}
	if after.Port != before.Port || after.Name != before.Name || after.DownloadDir != before.DownloadDir {
		t.Fatalf("rotate changed more than the token: before %+v, after %+v", before, after)
	}
}

// configOnPort writes a config whose port is the given one.
func configOnPort(t *testing.T, port int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	tok, _ := config.NewToken()
	if err := config.Save(path, config.Config{Name: "x", Port: port, Token: tok}); err != nil {
		t.Fatal(err)
	}
	return path
}

func portOf(t *testing.T, addr net.Addr) int {
	t.Helper()
	return addr.(*net.TCPAddr).Port
}

// TestToken_RotateWarnsWhenBeamIsRunning: the stand-in must look like beam from the outside: it
// answers /v0/ping with "api":"v0". (The first version just held the port, which matched neither
// real beam nor Windows' bind rules, and failed on Windows.)
func TestToken_RotateWarnsWhenBeamIsRunning(t *testing.T) {
	fakeBeam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v0/ping" {
			w.Write([]byte(`{"name":"x","version":"test","api":"v0","uptime_s":1}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer fakeBeam.Close()

	path := configOnPort(t, portOf(t, fakeBeam.Listener.Addr()))
	_, notes, err := runBeam(t, "-config", path, "token", "rotate")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(notes, "OLD token is still accepted") {
		t.Fatalf("no restart warning although beam answers on that port: %q", notes)
	}
}

// Same, for the v1.1 default: beam speaking HTTPS with its self-signed certificate.
func TestToken_RotateWarnsWhenBeamIsRunningOverTLS(t *testing.T) {
	fakeBeam := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"api":"v0"}`))
	}))
	defer fakeBeam.Close()

	path := configOnPort(t, portOf(t, fakeBeam.Listener.Addr()))
	_, notes, err := runBeam(t, "-config", path, "token", "rotate")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(notes, "OLD token is still accepted") {
		t.Fatalf("no restart warning for a beam speaking HTTPS: %q", notes)
	}
}

func TestFingerprint_StableAndMatchesCertFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	first, notes, err := runBeam(t, "-config", path, "fingerprint")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(notes, "Created a new TLS certificate") {
		t.Fatalf("first run should say it created a certificate: %q", notes)
	}
	second, notes, _ := runBeam(t, "-config", path, "fingerprint")
	if first != second || notes != "" {
		t.Fatalf("fingerprint must be stable and quiet on later runs: %q vs %q (notes %q)", first, second, notes)
	}
	if strings.Count(first, "\n") != 1 || strings.Count(first, ":") != 31 {
		t.Fatalf("stdout must be exactly the fingerprint: %q", first)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "tls", "cert.pem")); err != nil {
		t.Fatal("certificate should live next to the config, in tls/")
	}
}

func TestToken_RotateNotesOtherProgramOnPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0") // something that accepts TCP but isn't beam
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close() // hang up without speaking HTTP
		}
	}()

	path := configOnPort(t, portOf(t, ln.Addr()))
	_, notes, err := runBeam(t, "-config", path, "token", "rotate")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(notes, "OLD token is still accepted") || !strings.Contains(notes, "another program") {
		t.Fatalf("want an 'another program' note, not a beam warning: %q", notes)
	}
}

func TestToken_RotateQuietWhenPortFree(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portOf(t, ln.Addr())
	ln.Close() // now (almost certainly) free

	_, notes, err := runBeam(t, "-config", configOnPort(t, port), "token", "rotate")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(notes, "port") {
		t.Fatalf("free port should produce no port note: %q", notes)
	}
}

func TestStats_DoesNotTouchConfig(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	logPath := filepath.Join(dir, "m5.jsonl")
	os.WriteFile(logPath, []byte(`{"msg":"request","path":"/v0/ping","status":200}`+"\n"), 0o600)

	out, _, err := runBeam(t, "-config", cfgPath, "stats", logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "/v0/ping") {
		t.Fatalf("report missing request table:\n%s", out)
	}
	if _, err := os.Stat(cfgPath); err == nil {
		t.Fatal("'beam stats' created a config file; reading a log must have no side effects")
	}
}

func TestUnknownCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if _, _, err := runBeam(t, "-config", path, "bogus"); err == nil {
		t.Fatal("unknown command should fail")
	}
	if _, _, err := runBeam(t, "-config", path, "token", "bogus"); err == nil {
		t.Fatal("unknown token subcommand should fail")
	}
}

func TestLogFile_CreatesMissingFolder(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "not", "yet", "there", "beam.jsonl")
	log, closeLog, err := newLogger(io.Discard, false, logPath)
	if err != nil {
		t.Fatalf("newLogger: %v", err)
	}
	log.Info("hello", "n", 1)
	closeLog()
	b, err := os.ReadFile(logPath)
	if err != nil || !strings.Contains(string(b), `"msg":"hello"`) {
		t.Fatalf("log file = %q, err = %v", b, err)
	}
}

// The setup commands must work without a config file, and must NEVER touch the real machine from
// a test. On Windows "uninstall" and "firewall add" reach the real registry keys, the real Start
// menu and a real UAC prompt, so the install package's test guard must refuse them; this test
// proves the guard is wired in end to end. (An earlier version of this test assumed these
// commands only ever said "only on Windows" and, on Windows, sat at a UAC prompt for 10 minutes.)
func TestSetupCommands_NoConfigSideEffects(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	for _, args := range [][]string{
		{"uninstall"},
		{"firewall", "add", "-port", "53318"},
		{"autostart", "status"}, // read-only: allowed to really run
	} {
		_, _, err := runBeam(t, append([]string{"-config", cfgPath}, args...)...)
		if _, statErr := os.Stat(cfgPath); statErr == nil {
			t.Fatalf("%v created a config file; it must work without one", args)
		}
		if args[0] == "autostart" {
			continue
		}
		switch {
		case runtime.GOOS != "windows":
			if !errors.Is(err, install.ErrUnsupported) {
				t.Errorf("%v: err = %v; want 'only on Windows'", args, err)
			}
		case errors.Is(err, install.ErrRealSystemInTest):
			// the guard stopped it before anything changed
		case args[0] == "uninstall" && err != nil && strings.Contains(err.Error(), "beam is running"):
			// a real beam is on the port, so uninstall stopped even earlier: also nothing changed
		default:
			t.Errorf("%v: err = %v; want ErrRealSystemInTest (the test guard must stop real changes)", args, err)
		}
	}
}

func TestFirewall_RequiresPort(t *testing.T) {
	_, _, err := runBeam(t, "firewall", "add")
	if runtime.GOOS != "windows" {
		if !errors.Is(err, install.ErrUnsupported) {
			t.Fatalf("err = %v; want 'only on Windows'", err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), "-port") {
		t.Fatalf("err = %v; want a usage error asking for -port", err)
	}
}

// The elevated child receives exactly install.ElevatedParams(...). If the parser rejected it, the
// UAC prompt would succeed and the firewall rule would silently never be created.
func TestFirewallArgs_AcceptWhatRunElevatedSends(t *testing.T) {
	for _, sub := range []string{"add", "remove"} {
		params := install.ElevatedParams("firewall", sub, "-port", "53318")
		got, port, elevated, err := parseFirewallArgs(strings.Fields(params)[1:], io.Discard)
		if err != nil || got != sub || port != 53318 || !elevated {
			t.Errorf("%q parsed as (%q, %d, %v, %v)", params, got, port, elevated, err)
		}
	}
	if _, _, elevated, _ := parseFirewallArgs([]string{"add", "-port", "1"}, io.Discard); elevated {
		t.Error("a normal (user-typed) firewall command must not count as the elevated child")
	}
}

func TestPeekPort_ToleratesMissingAndBrokenConfig(t *testing.T) {
	dir := t.TempDir()
	if p := peekPort(filepath.Join(dir, "missing.json")); p != config.DefaultPort {
		t.Fatalf("missing config: %d", p)
	}
	broken := filepath.Join(dir, "broken.json")
	os.WriteFile(broken, []byte("{nope"), 0o600)
	if p := peekPort(broken); p != config.DefaultPort {
		t.Fatalf("broken config: %d", p)
	}
	custom := filepath.Join(dir, "custom.json")
	os.WriteFile(custom, []byte(`{"port":9000}`), 0o600)
	if p := peekPort(custom); p != 9000 {
		t.Fatalf("custom port: %d", p)
	}
}
