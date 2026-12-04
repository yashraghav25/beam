// Command release builds a beam release for Windows: both executables, a zip, and SHA256SUMS.
//
//	git tag v1.5.0
//	go run ./tools/release -version v1.5.0
//
// Output in dist/:
//
//	beam-v1.5.0-windows-amd64.zip   beam.exe (console) + beam-tray.exe (no console) + README.txt
//	SHA256SUMS                      hashes of the zip and both executables
//
// The build is REPRODUCIBLE: the same source, Go version and command give byte-identical files,
// so anyone can rebuild a release and check it matches the published hashes. Ingredients:
//   - -trimpath: no folder paths from the build machine inside the binary
//   - -ldflags -buildid=: no random build ID
//   - CGO_ENABLED=0: no C toolchain whose version could leak in
//   - a zip whose entries have a fixed timestamp and a fixed order
package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var versionRE = regexp.MustCompile(`^v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("release", flag.ContinueOnError)
	version := fs.String("version", "", "release version, e.g. v1.5.0 (required; tag the commit with the same name)")
	arch := fs.String("arch", "amd64", "Windows CPU architecture: amd64 or arm64")
	out := fs.String("out", "dist", "output folder")
	allowDirty := fs.Bool("allow-dirty", false, "build even with uncommitted changes or no matching tag (NOT for publishing)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !versionRE.MatchString(*version) {
		return fmt.Errorf("-version must look like v1.5.0 (got %q)", *version)
	}
	if *arch != "amd64" && *arch != "arm64" {
		return fmt.Errorf("-arch must be amd64 or arm64")
	}
	if err := checkSource(*version); err != nil {
		if !*allowDirty {
			return fmt.Errorf("%w\n(use -allow-dirty for a local test build; never publish one)", err)
		}
		fmt.Fprintln(os.Stderr, "WARNING:", err)
	}

	name := fmt.Sprintf("beam-%s-windows-%s", *version, *arch)
	stage := filepath.Join(*out, name)
	if err := os.RemoveAll(stage); err != nil {
		return err
	}
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return err
	}

	// Two builds of the same program, differing only in the PE "subsystem": beam.exe is a
	// console program; beam-tray.exe is a GUI program (no console window), for the Start menu
	// and "Start with Windows".
	builds := []struct{ file, extraLdflags string }{
		{"beam.exe", ""},
		{"beam-tray.exe", " -H=windowsgui"},
	}
	for _, b := range builds {
		ldflags := "-s -w -buildid= -X main.version=" + *version + b.extraLdflags
		cmd := exec.Command("go", "build", "-trimpath", "-ldflags", ldflags, "-o", filepath.Join(stage, b.file), "./cmd/beam")
		cmd.Env = append(os.Environ(), "GOOS=windows", "GOARCH="+*arch, "CGO_ENABLED=0")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		fmt.Printf("building %s ...\n", b.file)
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("building %s: %w", b.file, err)
		}
	}
	if err := os.WriteFile(filepath.Join(stage, "README.txt"), []byte(readme(*version)), 0o644); err != nil {
		return err
	}

	zipPath := filepath.Join(*out, name+".zip")
	if err := writeZip(zipPath, stage, name, sourceDate()); err != nil {
		return err
	}

	sums, err := checksums(map[string]string{
		name + ".zip":           zipPath,
		name + "/beam.exe":      filepath.Join(stage, "beam.exe"),
		name + "/beam-tray.exe": filepath.Join(stage, "beam-tray.exe"),
	})
	if err != nil {
		return err
	}
	sumsPath := filepath.Join(*out, "SHA256SUMS")
	if err := os.WriteFile(sumsPath, []byte(sums), 0o644); err != nil {
		return err
	}
	fmt.Printf("\n%s\n%s\n%s", zipPath, sumsPath, sums)
	return nil
}

// checkSource insists a release comes from a clean, tagged commit.
//
// Go stamps every binary with the commit it was built from and whether the working tree had
// uncommitted changes (see "go version -m beam.exe": vcs.revision, vcs.modified). So "the same
// source" for a reproducible build means "the same commit, with nothing uncommitted". The first
// reproducibility check for this tool failed precisely because two builds had different version
// control state. A tag ties the published version name to exactly one commit.
func checkSource(version string) error {
	if err := exec.Command("git", "rev-parse", "--is-inside-work-tree").Run(); err != nil {
		return errors.New("not a git checkout: the binaries won't record which commit they came from")
	}
	status, err := exec.Command("git", "status", "--porcelain").Output()
	if err != nil {
		return fmt.Errorf("git status: %w", err)
	}
	if len(bytes.TrimSpace(status)) > 0 {
		return errors.New("uncommitted changes: commit them first, or the release can't be reproduced from any commit")
	}
	tag, err := exec.Command("git", "describe", "--tags", "--exact-match", "HEAD").Output()
	if err != nil || strings.TrimSpace(string(tag)) != version {
		return fmt.Errorf("HEAD is not tagged %s: run  git tag %s  (and push the tag) first", version, version)
	}
	return nil
}

// sourceDate is the timestamp stamped on every zip entry. SOURCE_DATE_EPOCH is the standard way
// (reproducible-builds.org) to pass one in; otherwise a fixed date. Never "now": that alone would
// make every build's zip different.
func sourceDate() time.Time {
	if v := os.Getenv("SOURCE_DATE_EPOCH"); v != "" {
		if sec, err := strconv.ParseInt(v, 10, 64); err == nil {
			return time.Unix(sec, 0).UTC()
		}
	}
	return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
}

// writeZip zips every file in dir (no subfolders) under prefix/, deterministically: entries in
// sorted order, every timestamp set to modTime, fixed permissions.
func writeZip(zipPath, dir, prefix string, modTime time.Time) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names) // ReadDir already sorts, but say so explicitly: order changes the bytes

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, n := range names {
		h := &zip.FileHeader{Name: prefix + "/" + n, Method: zip.Deflate, Modified: modTime}
		h.SetMode(0o644)
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		f, err := os.Open(filepath.Join(dir, n))
		if err != nil {
			return err
		}
		_, err = io.Copy(w, f)
		f.Close()
		if err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return os.WriteFile(zipPath, buf.Bytes(), 0o644)
}

// checksums returns lines in the standard "sha256sum" format: "<hex>  <name>", sorted by name.
func checksums(files map[string]string) (string, error) {
	var names []string
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var sb strings.Builder
	for _, n := range names {
		f, err := os.Open(files[n])
		if err != nil {
			return "", err
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&sb, "%s  %s\n", hex.EncodeToString(h.Sum(nil)), n)
	}
	if sb.Len() == 0 {
		return "", errors.New("nothing to checksum")
	}
	return sb.String(), nil
}

func readme(version string) string {
	return strings.ReplaceAll(`beam VERSION: send text and files from your Android phone to this PC.
https://github.com/yashraghav25/beam

INSTALL (no admin rights needed, except one prompt for the firewall rule)
  1. Unzip this folder anywhere.
  2. Open a terminal in it and run:   .\beam.exe install
  3. Start beam from the Start menu ("beam"). Its icon appears by the clock.
  4. Phone setup: docs/SETUP-v0.md in the repository (shortcuts, HTTPS pinning).
     .\beam.exe token          shows the token for the phone
     .\beam.exe fingerprint    shows the certificate fingerprint to pin

UNINSTALL
  Settings > Apps > beam > Uninstall   (or: beam.exe uninstall)
  Your settings, token and certificate are kept unless you add -purge.
  Received files in Downloads\beam are never deleted.

"WINDOWS PROTECTED YOUR PC"?
  The executables aren't code-signed (that needs a paid certificate), so SmartScreen warns
  about downloads from the internet. Click "More info" > "Run anyway" after checking the hash.

VERIFY THE DOWNLOAD
  In PowerShell:  Get-FileHash .\beam-VERSION-windows-amd64.zip
  The hash must match the line for the zip in SHA256SUMS on the release page.
  Builds are reproducible: "go run ./tools/release -version VERSION" on the tagged commit,
  with the same Go version, produces identical files.
`, "VERSION", version)
}
