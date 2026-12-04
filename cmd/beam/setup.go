package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/yashraghav25/beam/internal/config"
	"github.com/yashraghav25/beam/internal/install"
)

// Commands that put beam on (or take it off) this PC: install, uninstall, autostart, firewall.

func installCmd(args []string, cfg config.Config, stdout, stderr io.Writer) error {
	if runtime.GOOS != "windows" {
		return install.ErrUnsupported
	}
	fs := flag.NewFlagSet("beam install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	noFirewall := fs.Bool("no-firewall", false, "skip the firewall rule (and its UAC prompt)")
	source := fs.String("source", "", "folder with beam.exe and beam-tray.exe (default: this program's folder)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	layout, err := install.DefaultLayout(os.Getenv)
	if err != nil {
		return err
	}
	if *source == "" {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		*source = filepath.Dir(self)
	}
	// Windows can't overwrite a running .exe, and a running beam holds the port.
	if whoIsOnPort(cfg.Port) == portBeam {
		return errors.New("beam is running. Quit it first (tray icon > Quit beam, or Ctrl+C), then run install again")
	}
	fmt.Fprintf(stdout, "Installing beam %s\n", version)
	if err := install.Install(install.Options{
		Layout: layout, SourceDir: *source, Version: version, Port: cfg.Port, Firewall: !*noFirewall, Out: stdout,
	}); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Done. Start beam from the Start menu (\"beam\"). Start with Windows is OFF; turn it on from the tray menu if you want it.")
	return nil
}

func uninstallCmd(args []string, cfgPath string, stdout, stderr io.Writer) (err error) {
	if runtime.GOOS != "windows" {
		return install.ErrUnsupported
	}
	fs := flag.NewFlagSet("beam uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	purge := fs.Bool("purge", false, "also delete beam's settings, token, TLS certificate and logs (NOT your received files)")
	pause := fs.Bool("pause", false, "wait for Enter at the end (used when started from Settings > Apps)")
	noFirewall := fs.Bool("no-firewall", false, "leave the firewall rule (skips the UAC prompt)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *pause {
		// Settings > Apps runs uninstall in a fresh console that closes the moment we exit.
		defer func() {
			if err != nil {
				fmt.Fprintln(stdout, "ERROR:", err)
			}
			fmt.Fprint(stdout, "\nPress Enter to close this window.")
			bufio.NewReader(os.Stdin).ReadString('\n')
		}()
	}
	layout, err := install.DefaultLayout(os.Getenv)
	if err != nil {
		return err
	}
	port := peekPort(cfgPath)
	if whoIsOnPort(port) == portBeam {
		return errors.New("beam is running. Quit it first (tray icon > Quit beam, or Ctrl+C), then uninstall again")
	}
	var purgeDirs []string
	if *purge {
		// beam's own data only. Received files (Downloads\beam) are yours and are never deleted.
		purgeDirs = []string{filepath.Dir(cfgPath), filepath.Dir(layout.LogFile)}
		fmt.Fprintln(stdout, "-purge: the TLS certificate goes too. If you install beam again, every phone shortcut must be re-pinned.")
	}
	fmt.Fprintln(stdout, "Uninstalling beam")
	if err := install.Uninstall(install.UninstallOptions{
		Layout: layout, Port: port, Firewall: !*noFirewall, PurgeDirs: purgeDirs, Out: stdout,
	}); err != nil {
		return err
	}
	if !*purge {
		fmt.Fprintf(stdout, "Kept your settings, token and certificate in %s (add -purge to remove them).\n", filepath.Dir(cfgPath))
	}
	fmt.Fprintln(stdout, "Received files in Downloads\\beam are untouched.")
	return nil
}

func autostartCmd(args []string, stdout io.Writer) error {
	if runtime.GOOS != "windows" {
		return install.ErrUnsupported
	}
	layout, err := install.DefaultLayout(os.Getenv)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	switch sub := firstArg(args); sub {
	case "on":
		if err := install.SetAutostart(layout, true, self); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "beam will start when you sign in to Windows.")
	case "off":
		if err := install.SetAutostart(layout, false, ""); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "beam won't start with Windows.")
	case "", "status":
		on, cmd, err := install.AutostartStatus(layout)
		if err != nil {
			return err
		}
		if on {
			fmt.Fprintln(stdout, "on:", cmd)
		} else {
			fmt.Fprintln(stdout, "off")
		}
	default:
		return fmt.Errorf("unknown autostart command %q (want: on, off, status)", sub)
	}
	return nil
}

// firewallCmd is what "beam install" runs ELEVATED. It may run as a different Windows account (a
// standard user typing an administrator's password), whose %APPDATA% isn't yours, so it never
// touches a config file: the port is a required flag.
func firewallCmd(args []string, stderr io.Writer) error {
	if runtime.GOOS != "windows" {
		return install.ErrUnsupported
	}
	sub, port, elevated, err := parseFirewallArgs(args, stderr)
	if err != nil {
		return err
	}
	if elevated {
		install.MarkElevatedChild() // this process must never elevate again
	}
	switch sub {
	case "add":
		return install.FirewallAdd(port)
	case "remove":
		return install.FirewallRemove(port)
	default:
		return fmt.Errorf("unknown firewall command %q (want: add, remove)", sub)
	}
}

// parseFirewallArgs parses "add|remove -port N [-elevated]". Pure, so the contract with
// install.ElevatedParams (what the elevated child is actually given) is tested on every OS.
func parseFirewallArgs(args []string, stderr io.Writer) (sub string, port int, elevated bool, err error) {
	sub = firstArg(args)
	fs := flag.NewFlagSet("beam firewall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	p := fs.Int("port", 0, "TCP port (required)")
	e := fs.Bool("elevated", false, "internal: set when beam re-launches itself as administrator")
	if len(args) > 0 {
		args = args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return "", 0, false, err
	}
	if *p < 1 || *p > 65535 {
		return "", 0, false, errors.New("usage: beam firewall add|remove -port N (run as administrator)")
	}
	return sub, *p, *e, nil
}

// peekPort reads just the port from the config WITHOUT creating or validating it: uninstall must
// work even if the config file is missing or broken.
func peekPort(cfgPath string) int {
	var c struct {
		Port int `json:"port"`
	}
	if b, err := os.ReadFile(cfgPath); err == nil && json.Unmarshal(b, &c) == nil && c.Port > 0 {
		return c.Port
	}
	return config.DefaultPort
}

func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}
