//go:build !windows

package install

import "io"

// The same API as on Windows, so cmd/beam compiles everywhere; every call reports ErrUnsupported.

type Options struct {
	Layout    Layout
	SourceDir string
	Version   string
	Port      int
	Firewall  bool
	Out       io.Writer
}

type UninstallOptions struct {
	Layout    Layout
	Port      int
	Firewall  bool
	PurgeDirs []string
	Out       io.Writer
}

func Install(Options) error                   { return ErrUnsupported }
func Uninstall(UninstallOptions) error        { return ErrUnsupported }
func SetAutostart(Layout, bool, string) error { return ErrUnsupported }
func FirewallAdd(int) error                   { return ErrUnsupported }
func FirewallRemove(int) error                { return ErrUnsupported }

func AutostartStatus(Layout) (bool, string, error) { return false, "", ErrUnsupported }
