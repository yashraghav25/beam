package main

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVersionFormat(t *testing.T) {
	for _, ok := range []string{"v1.5.0", "v0.1.0", "v2.0.0-rc.1", "v10.20.30"} {
		if !versionRE.MatchString(ok) {
			t.Errorf("%q should be accepted", ok)
		}
	}
	for _, bad := range []string{"", "1.5.0", "v1.5", "v1.5.0 ", "v1.5.0;rm -rf", "latest"} {
		if versionRE.MatchString(bad) {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

// TestZipIsDeterministic: zipping the same files twice, even with different file timestamps on
// disk, must give byte-identical zips. That's what makes the release hash meaningful.
func TestZipIsDeterministic(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("bravo"), 0o644)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("alpha"), 0o644)
	fixed := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	z1 := filepath.Join(t.TempDir(), "1.zip")
	if err := writeZip(z1, dir, "pkg", fixed); err != nil {
		t.Fatal(err)
	}
	// Touch the files: their on-disk times must not leak into the zip.
	later := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(dir, "a.txt"), later, later)
	z2 := filepath.Join(t.TempDir(), "2.zip")
	if err := writeZip(z2, dir, "pkg", fixed); err != nil {
		t.Fatal(err)
	}
	b1, _ := os.ReadFile(z1)
	b2, _ := os.ReadFile(z2)
	if !bytes.Equal(b1, b2) {
		t.Fatal("same input produced different zips")
	}

	r, err := zip.NewReader(bytes.NewReader(b1), int64(len(b1)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range r.File {
		names = append(names, f.Name)
		if !f.Modified.Equal(fixed) {
			t.Errorf("%s has time %v, want %v", f.Name, f.Modified, fixed)
		}
	}
	if strings.Join(names, ",") != "pkg/a.txt,pkg/b.txt" {
		t.Fatalf("entries = %v, want sorted under pkg/", names)
	}
}

func TestChecksumsFormat(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x")
	os.WriteFile(p, []byte("hello"), 0o644)
	got, err := checksums(map[string]string{"x": p})
	if err != nil {
		t.Fatal(err)
	}
	// sha256("hello"), in the "<hex>  <name>" format sha256sum -c understands.
	want := "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824  x\n"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}
