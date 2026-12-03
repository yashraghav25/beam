package store

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Date(2026, 12, 4, 2, 45, 12, 0, time.UTC) }
	return s
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// visibleFiles lists the download folder, excluding the .beam-partial work folder.
func visibleFiles(t *testing.T, s *Store) []string {
	t.Helper()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.Name() != partialDirName {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func partialFiles(t *testing.T, s *Store) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(s.partial, "*"))
	return m
}

func TestSave_ContentHashAndName(t *testing.T) {
	s := newStore(t)
	data := randomBytes(t, 3<<20+17) // not a multiple of the copy buffer, on purpose
	want := sha256.Sum256(data)

	res, err := s.Save(SaveRequest{Name: "video.mp4", Size: int64(len(data)), SHA256: want[:]}, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if res.Name != "video.mp4" || res.Size != int64(len(data)) || res.SHA256 != hex.EncodeToString(want[:]) {
		t.Fatalf("result = %+v", res)
	}
	got, err := os.ReadFile(res.Path)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("file on disk differs from what was sent")
	}
	if p := partialFiles(t, s); len(p) != 0 {
		t.Fatalf("temp files left behind: %v", p)
	}
}

func TestSave_NeverOverwrites(t *testing.T) {
	s := newStore(t)
	if err := os.WriteFile(filepath.Join(s.dir, "photo.jpg"), []byte("the user's original"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.Save(SaveRequest{Name: "photo.jpg", Size: 3}, strings.NewReader("new")); err != nil {
			t.Fatal(err)
		}
	}
	if got := visibleFiles(t, s); strings.Join(got, ",") != "photo (1).jpg,photo (2).jpg,photo.jpg" {
		t.Fatalf("files = %v", got)
	}
	orig, _ := os.ReadFile(filepath.Join(s.dir, "photo.jpg"))
	if string(orig) != "the user's original" {
		t.Fatal("existing file was overwritten")
	}
}

// TestSave_ConcurrentSameName: 20 uploads of "same.txt" at once must produce 20 distinct files,
// each with its own content. This is the race the hard-link trick exists for. Run with -race.
func TestSave_ConcurrentSameName(t *testing.T) {
	s := newStore(t)
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := fmt.Sprintf("upload number %02d", i)
			res, err := s.Save(SaveRequest{Name: "same.txt", Size: int64(len(body))}, strings.NewReader(body))
			if err != nil {
				errs <- err
				return
			}
			got, _ := os.ReadFile(res.Path)
			if string(got) != body {
				errs <- fmt.Errorf("%s holds %q, want %q (overwritten by another upload?)", res.Name, got, body)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if got := len(visibleFiles(t, s)); got != n {
		t.Fatalf("%d files, want %d", got, n)
	}
}

func TestSave_HashMismatchLeavesNothing(t *testing.T) {
	s := newStore(t)
	wrong := sha256.Sum256([]byte("something else"))
	_, err := s.Save(SaveRequest{Name: "a.bin", Size: 5, SHA256: wrong[:]}, strings.NewReader("hello"))
	if !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("err = %v, want ErrHashMismatch", err)
	}
	if len(visibleFiles(t, s)) != 0 || len(partialFiles(t, s)) != 0 {
		t.Fatal("a rejected file must leave nothing behind")
	}
}

func TestSave_ShortUploadIsIncomplete(t *testing.T) {
	s := newStore(t)
	_, err := s.Save(SaveRequest{Name: "a.bin", Size: 100}, strings.NewReader("only 13 bytes"))
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete", err)
	}
	if len(visibleFiles(t, s)) != 0 || len(partialFiles(t, s)) != 0 {
		t.Fatal("an incomplete upload must leave nothing behind")
	}
}

// failingReader simulates the phone dropping off Wi-Fi halfway through.
type failingReader struct {
	data  []byte
	after int
}

func (f *failingReader) Read(p []byte) (int, error) {
	if f.after <= 0 {
		return 0, errors.New("connection reset by peer")
	}
	n := copy(p, f.data[:min(len(f.data), f.after, len(p))])
	f.data, f.after = f.data[n:], f.after-n
	return n, nil
}

func TestSave_DisconnectMidStreamLeavesNothing(t *testing.T) {
	s := newStore(t)
	data := randomBytes(t, 1<<20)
	_, err := s.Save(SaveRequest{Name: "big.bin", Size: int64(len(data))}, &failingReader{data: data, after: 300 << 10})
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete", err)
	}
	if len(visibleFiles(t, s)) != 0 || len(partialFiles(t, s)) != 0 {
		t.Fatal("a dropped upload must leave nothing behind")
	}
}

func TestSave_UnknownSizeAndGeneratedName(t *testing.T) {
	s := newStore(t)
	res, err := s.Save(SaveRequest{Name: "", ContentType: "image/jpeg", Size: -1}, strings.NewReader("jpeg bytes"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Name != "beam-20261204-024512.jpg" || res.Size != 10 {
		t.Fatalf("result = %+v", res)
	}
	// A name that sanitizes to nothing also gets a generated name; "x" sniffs as text.
	res, err = s.Save(SaveRequest{Name: "..", Size: -1}, strings.NewReader("x"))
	if err != nil || res.Name != "beam-20261204-024512.txt" {
		t.Fatalf("result = %+v, err = %v", res, err)
	}
}

func TestSave_MaliciousNamesStayInside(t *testing.T) {
	s := newStore(t)
	for _, name := range []string{`..\..\evil.txt`, "../../evil.txt", "CON.txt", "a.txt:stream"} {
		res, err := s.Save(SaveRequest{Name: name, Size: 1}, strings.NewReader("x"))
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		if filepath.Dir(res.Path) != s.dir {
			t.Fatalf("%q was written to %s, outside the download folder", name, res.Path)
		}
	}
}

func TestNew_SweepsStalePartials(t *testing.T) {
	dir := t.TempDir()
	partial := filepath.Join(dir, partialDirName)
	os.MkdirAll(partial, 0o700)
	os.WriteFile(filepath.Join(partial, "123.part"), []byte("left by a crash"), 0o600)
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p := partialFiles(t, s); len(p) != 0 {
		t.Fatalf("stale partials not removed: %v", p)
	}
}

func TestNew_RejectsRelativeDir(t *testing.T) {
	if _, err := New("relative/dir"); err == nil {
		t.Fatal("want an error for a relative path")
	}
}

func TestFreeBytes(t *testing.T) {
	free, ok := freeBytes(t.TempDir())
	if !ok || free == 0 {
		t.Skipf("free space unknown on this system (ok=%v)", ok)
	}
}

// TestSave_ExtensionFromContent reproduces the M4 bug: photos and PDFs labelled "text/plain"
// with no name arrived as .txt. The bytes must decide.
func TestSave_ExtensionFromContent(t *testing.T) {
	jpeg := append([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0x05, 0x06, 'E', 'x', 'i', 'f', 0, 0}, make([]byte, 600)...)
	pdf := []byte("%PDF-1.7\n%\xa7\xe3\xf1\xf1\n2 0 obj")
	binary := []byte{0x00, 0x01, 0x02, 0xFE, 0x10, 0x00, 0x9C}

	cases := []struct {
		name, ctype string
		body        []byte
		want        string
	}{
		{"", "text/plain", jpeg, "beam-20261204-024512.jpg"}, // the actual bug
		{"", "text/plain", pdf, "beam-20261204-024512.pdf"},  // the actual bug
		{"", "", []byte("hello\nworld"), "beam-20261204-024512.txt"},
		{"", "text/plain", binary, "beam-20261204-024512"},          // unknown binary: no ext beats a wrong one
		{"", "video/quicktime", binary, "beam-20261204-024512.mov"}, // sniffing can't tell; trust the label
		{"scan", "", pdf, "scan.pdf"},                               // name without extension gets one
		{"photo.png", "", jpeg, "photo.png"},                        // the user's own name always wins
		{"CON", "", []byte("text"), "_CON.txt"},                     // adding ".txt" must not create a device name
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			s := newStore(t)
			res, err := s.Save(SaveRequest{Name: tc.name, ContentType: tc.ctype, Size: int64(len(tc.body))}, bytes.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if res.Name != tc.want {
				t.Fatalf("name = %q, want %q", res.Name, tc.want)
			}
		})
	}
}

var _ io.Reader = (*trackingReader)(nil)
