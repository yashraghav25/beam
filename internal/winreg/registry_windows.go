//go:build windows

package winreg

import (
	"errors"
	"fmt"
	"io/fs"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

var (
	advapi32 = syscall.NewLazyDLL("advapi32.dll") // a KnownDLL: always loaded from System32

	procRegCreateKeyExW  = advapi32.NewProc("RegCreateKeyExW")
	procRegOpenKeyExW    = advapi32.NewProc("RegOpenKeyExW")
	procRegSetValueExW   = advapi32.NewProc("RegSetValueExW")
	procRegQueryValueExW = advapi32.NewProc("RegQueryValueExW")
	procRegDeleteValueW  = advapi32.NewProc("RegDeleteValueW")
	procRegDeleteTreeW   = advapi32.NewProc("RegDeleteTreeW")
	procRegCloseKey      = advapi32.NewProc("RegCloseKey")
)

const (
	hkeyCurrentUser = 0x80000001

	keyQueryValue = 0x0001
	keySetValue   = 0x0002
	keyRead       = 0x20019
	keyAllAccess  = 0xF003F

	regSZ     = 1
	regBinary = 3
	regDWORD  = 4

	errorFileNotFound = 2
	errorMoreData     = 234
)

// Registry functions return their error code directly (not via GetLastError), and 0 means
// success. Errno(2) "file not found" matches fs.ErrNotExist, so callers can use errors.Is.
func check(r uintptr, what string) error {
	if r == 0 {
		return nil
	}
	return fmt.Errorf("%s: %w", what, syscall.Errno(r))
}

func create(path string) (syscall.Handle, error) {
	var h syscall.Handle
	r, _, _ := procRegCreateKeyExW.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(ptr(path))), 0, 0, 0,
		keySetValue|keyQueryValue, 0, uintptr(unsafe.Pointer(&h)), 0)
	return h, check(r, `RegCreateKeyEx(HKCU\`+path+`)`)
}

func open(path string, access uintptr) (syscall.Handle, error) {
	var h syscall.Handle
	r, _, _ := procRegOpenKeyExW.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(ptr(path))), 0, access, uintptr(unsafe.Pointer(&h)))
	return h, check(r, `RegOpenKeyEx(HKCU\`+path+`)`)
}

func closeKey(h syscall.Handle) { procRegCloseKey.Call(uintptr(h)) }

func set(path, name string, typ uint32, data []byte) error {
	h, err := create(path) // creates the key (and any missing parents) if needed
	if err != nil {
		return err
	}
	defer closeKey(h)
	var p uintptr
	if len(data) > 0 {
		p = uintptr(unsafe.Pointer(&data[0]))
	}
	r, _, _ := procRegSetValueExW.Call(uintptr(h), uintptr(unsafe.Pointer(ptr(name))), 0, uintptr(typ), p, uintptr(len(data)))
	return check(r, "RegSetValueEx("+name+")")
}

// SetString writes a REG_SZ value under HKCU\path, creating the key if needed.
func SetString(path, name, value string) error {
	u := utf16.Encode([]rune(value + "\x00")) // REG_SZ data includes the terminating NUL
	b := make([]byte, len(u)*2)
	for i, c := range u {
		b[2*i], b[2*i+1] = byte(c), byte(c>>8) // UTF-16 little-endian
	}
	return set(path, name, regSZ, b)
}

// SetDWORD writes a REG_DWORD value.
func SetDWORD(path, name string, v uint32) error {
	return set(path, name, regDWORD, []byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)})
}

// SetBinary writes a REG_BINARY value.
func SetBinary(path, name string, v []byte) error { return set(path, name, regBinary, v) }

// get reads a value with the classic two-call pattern: ask for the size, then read. (Loop
// because the value could grow between the two calls.)
func get(path, name string) (typ uint32, data []byte, err error) {
	h, err := open(path, keyRead)
	if err != nil {
		return 0, nil, err
	}
	defer closeKey(h)
	size := uint32(256)
	for {
		buf := make([]byte, size)
		r, _, _ := procRegQueryValueExW.Call(uintptr(h), uintptr(unsafe.Pointer(ptr(name))), 0,
			uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
		if r == errorMoreData {
			continue // size now holds the needed length
		}
		if err := check(r, "RegQueryValueEx("+name+")"); err != nil {
			return 0, nil, err
		}
		return typ, buf[:size], nil
	}
}

// GetString reads a REG_SZ value. A missing key or value gives an error matching fs.ErrNotExist.
func GetString(path, name string) (string, error) {
	typ, b, err := get(path, name)
	if err != nil {
		return "", err
	}
	if typ != regSZ {
		return "", fmt.Errorf("%s is type %d, not REG_SZ", name, typ)
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
	}
	return syscall.UTF16ToString(u), nil // stops at the NUL
}

// GetBinary reads a REG_BINARY value.
func GetBinary(path, name string) ([]byte, error) {
	typ, b, err := get(path, name)
	if err != nil {
		return nil, err
	}
	if typ != regBinary {
		return nil, fmt.Errorf("%s is type %d, not REG_BINARY", name, typ)
	}
	return b, nil
}

// DeleteValue removes one value. Already gone is not an error (idempotent).
func DeleteValue(path, name string) error {
	h, err := open(path, keySetValue)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer closeKey(h)
	r, _, _ := procRegDeleteValueW.Call(uintptr(h), uintptr(unsafe.Pointer(ptr(name))))
	if r == errorFileNotFound {
		return nil
	}
	return check(r, "RegDeleteValue("+name+")")
}

// DeleteTree removes HKCU\path and everything under it. Already gone is not an error.
//
// RegDeleteTree(parent, subkey) deletes the subkey itself; called on an open key with no subkey,
// it would only empty it. So open the PARENT and name the child.
func DeleteTree(path string) error {
	parent, child := splitPath(path)
	h, err := open(parent, keyAllAccess)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer closeKey(h)
	r, _, _ := procRegDeleteTreeW.Call(uintptr(h), uintptr(unsafe.Pointer(ptr(child))))
	if r == errorFileNotFound {
		return nil
	}
	return check(r, `RegDeleteTree(HKCU\`+path+`)`)
}

// KeyExists reports whether HKCU\path exists.
func KeyExists(path string) bool {
	h, err := open(path, keyQueryValue)
	if err != nil {
		return false
	}
	closeKey(h)
	return true
}

func splitPath(path string) (parent, child string) {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '\\' {
			return path[:i], path[i+1:]
		}
	}
	return "", path
}

func ptr(s string) *uint16 {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		p, _ = syscall.UTF16PtrFromString("")
	}
	return p
}
