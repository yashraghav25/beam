//go:build windows

package store

import (
	"errors"
	"syscall"
	"unsafe"
)

var procGetDiskFreeSpaceExW = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

// freeBytes reports the space available to THIS user (quotas included) on dir's volume.
func freeBytes(dir string) (uint64, bool) {
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0, false
	}
	var free uint64
	r, _, _ := procGetDiskFreeSpaceExW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&free)), 0, 0)
	return free, r != 0
}

const (
	errorHandleDiskFull = 39  // ERROR_HANDLE_DISK_FULL
	errorDiskFull       = 112 // ERROR_DISK_FULL
)

func isDiskFull(err error) bool {
	var errno syscall.Errno
	return errors.As(err, &errno) && (errno == errorDiskFull || errno == errorHandleDiskFull)
}
