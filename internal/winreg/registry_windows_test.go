//go:build windows

package winreg

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"testing"
)

// These tests run by default on Windows: they only touch a throwaway key
// HKCU\Software\beam-test-<pid> and delete it afterwards.
func testKey(t *testing.T) string {
	t.Helper()
	k := fmt.Sprintf(`Software\beam-test-%d`, os.Getpid())
	t.Cleanup(func() { DeleteTree(k) })
	return k
}

func TestStringRoundTrip(t *testing.T) {
	k := testKey(t) + `\nested\deeper` // parents are created as needed
	for _, v := range []string{"", "plain", `"C:\Users\x\AppData\Local\Programs\beam\beam.exe" uninstall`, "emoji 🚀 हिंदी"} {
		if err := SetString(k, "v", v); err != nil {
			t.Fatal(err)
		}
		got, err := GetString(k, "v")
		if err != nil || got != v {
			t.Fatalf("got %q, %v; want %q", got, err, v)
		}
	}
	// A long value forces the two-call "buffer too small" path (initial buffer is 256 bytes).
	long := string(bytes.Repeat([]byte("x"), 5000))
	SetString(k, "long", long)
	if got, err := GetString(k, "long"); err != nil || got != long {
		t.Fatalf("long value: len %d, err %v", len(got), err)
	}
}

func TestDWORDAndBinary(t *testing.T) {
	k := testKey(t)
	if err := SetDWORD(k, "d", 0x01020304); err != nil {
		t.Fatal(err)
	}
	if _, err := GetString(k, "d"); err == nil {
		t.Fatal("reading a DWORD as a string should fail (type check)")
	}
	b := []byte{3, 0, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8}
	SetBinary(k, "b", b)
	if got, err := GetBinary(k, "b"); err != nil || !bytes.Equal(got, b) {
		t.Fatalf("binary: % x, %v", got, err)
	}
}

func TestMissingAndIdempotentDeletes(t *testing.T) {
	k := testKey(t)
	if _, err := GetString(k, "nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing key: err = %v, want fs.ErrNotExist", err)
	}
	SetString(k, "x", "1")
	if _, err := GetString(k, "nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing value: err = %v, want fs.ErrNotExist", err)
	}
	for i := 0; i < 2; i++ { // deleting twice must be fine
		if err := DeleteValue(k, "x"); err != nil {
			t.Fatal(err)
		}
	}
	if !KeyExists(k) {
		t.Fatal("key should still exist after deleting a value")
	}
	for i := 0; i < 2; i++ {
		if err := DeleteTree(k); err != nil {
			t.Fatal(err)
		}
	}
	if KeyExists(k) {
		t.Fatal("DeleteTree left the key behind")
	}
}
