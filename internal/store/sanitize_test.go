package store

import (
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitize(t *testing.T) {
	cases := []struct{ in, want string }{
		// ordinary names pass through
		{"photo.jpg", "photo.jpg"},
		{"My Photo 🚀 हिंदी.png", "My Photo 🚀 हिंदी.png"},
		{".gitignore", ".gitignore"},

		// path traversal, both separators
		{"../../etc/passwd", "passwd"},
		{`..\..\Windows\win.ini`, "win.ini"},
		{`C:\Users\x\Desktop\a.txt`, "a.txt"},
		{"dir/", ""},

		// forbidden characters; ':' would create an NTFS alternate data stream
		{"notes.txt:hidden", "notes.txt_hidden"},
		{`a<b>c"d|e?f*g.txt`, "a_b_c_d_e_f_g.txt"},
		{"tab\there\x00nul\x7f.txt", "tabherenul.txt"},

		// trailing dots/spaces (Windows strips them), "." and ".."
		{"report.pdf.", "report.pdf"},
		{"  spaced.txt  ", "spaced.txt"},
		{"trailing. . ", "trailing"},
		{".", ""},
		{"..", ""},
		{"...", ""},
		{"", ""},

		// reserved device names, with or without extensions, any case
		{"CON", "_CON"},
		{"con.txt", "_con.txt"},
		{"NUL.tar.gz", "_NUL.tar.gz"},
		{"Com1.jpg", "_Com1.jpg"},
		{"LPT9", "_LPT9"},
		{"COM¹.txt", "_COM¹.txt"},
		{"CON .txt", "_CON .txt"},
		{"COM10.txt", "COM10.txt"}, // only COM1-9 are devices
		{"CONSOLE.txt", "CONSOLE.txt"},
		{"icon.png", "icon.png"},

		// invalid UTF-8
		{"bad\xff\xfename.txt", "bad_name.txt"},
	}
	for _, tc := range cases {
		if got := Sanitize(tc.in); got != tc.want {
			t.Errorf("Sanitize(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSanitize_Length(t *testing.T) {
	long := strings.Repeat("a", 300) + ".jpg"
	got := Sanitize(long)
	if len(got) > maxNameBytes || !strings.HasSuffix(got, ".jpg") {
		t.Fatalf("len=%d, suffix ok=%v; want <= %d bytes ending in .jpg", len(got), strings.HasSuffix(got, ".jpg"), maxNameBytes)
	}

	// 3-byte characters: the cut must not split one in half.
	hindi := strings.Repeat("ह", 100) + ".txt" // 300 bytes + ext
	got = Sanitize(hindi)
	if !utf8.ValidString(got) || len(got) > maxNameBytes || !strings.HasSuffix(got, ".txt") {
		t.Fatalf("got %d bytes, valid=%v", len(got), utf8.ValidString(got))
	}
}

// FuzzSanitize throws random names at Sanitize and checks the safety rules hold for ALL of them,
// not just the cases someone thought of. Run longer with: go test ./internal/store -fuzz=FuzzSanitize
func FuzzSanitize(f *testing.F) {
	for _, seed := range []string{"photo.jpg", "../x", `..\..\x`, "CON.txt", "a:b", " . ", "ह.txt", "\x00"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, in string) {
		out := Sanitize(in)
		if out == "" {
			return // caller substitutes a generated name
		}
		if !utf8.ValidString(out) {
			t.Fatalf("invalid UTF-8: %q", out)
		}
		if len(out) > maxNameBytes {
			t.Fatalf("too long (%d): %q", len(out), out)
		}
		if strings.ContainsAny(out, `/\<>:"|?*`) {
			t.Fatalf("forbidden character in %q", out)
		}
		for _, r := range out {
			if r < 0x20 || r == 0x7f {
				t.Fatalf("control character in %q", out)
			}
		}
		if strings.HasSuffix(out, ".") || strings.HasSuffix(out, " ") || strings.HasPrefix(out, " ") {
			t.Fatalf("leading space or trailing dot/space: %q", out)
		}
		if isReservedDeviceName(out) {
			t.Fatalf("reserved device name: %q", out)
		}
		if out == "." || out == ".." || filepath.Base(out) != out {
			t.Fatalf("not a single plain path component: %q", out)
		}
		if Sanitize(out) != out {
			t.Fatalf("not idempotent: %q -> %q", out, Sanitize(out))
		}
	})
}
