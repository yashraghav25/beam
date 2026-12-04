// Package fsutil holds small filesystem helpers shared by several packages.
package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// WriteFileAtomic writes data to path so that readers (and crashes) only ever see the old file
// or the complete new one, never a mix:
//
//  1. write a temp file in the SAME directory (rename is only atomic within one volume),
//  2. fsync it, so its contents are on disk BEFORE the name points at them,
//  3. rename it over path.
//
// The parent directory is created (0700) if needed. perm is applied to the file; on Windows
// that's mostly a no-op, and the protection comes from %AppData% being private to the user.
//
// Extracted from config.Save in v1.1 so the TLS key and certificate get the same guarantees.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return fmt.Errorf("creating temp file: %w", err)
	}
	// If anything below fails, don't leave the temp file behind. The named return value err
	// lets this deferred func see whether the function is failing.
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()

	if err := tmp.Chmod(perm); err != nil && !errors.Is(err, errors.ErrUnsupported) {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("writing %s: %w", filepath.Base(path), err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("syncing %s: %w", filepath.Base(path), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("installing %s: %w", filepath.Base(path), err)
	}
	return nil
}
