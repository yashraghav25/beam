//go:build !windows && !linux && !darwin

package store

// On other systems we don't check free space up front; a disk-full error while writing is
// still reported (as a generic write error).
func freeBytes(string) (uint64, bool) { return 0, false }

func isDiskFull(error) bool { return false }
