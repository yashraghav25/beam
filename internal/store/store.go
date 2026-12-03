// Package store saves uploaded files to the download folder.
//
// The promise it makes: a file appears under its final name complete and verified, or not at all.
// Nobody (Explorer, an antivirus, you) ever sees a half-written file under a real name.
//
//  1. Stream the upload into <dir>\.beam-partial\<random>.part, hashing it in the same pass.
//  2. Check the size and (if the phone sent one) the SHA-256. fsync to disk.
//  3. Publish it under a sanitized name that doesn't overwrite anything already there.
//
// Any failure deletes the .part file.
package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	ErrHashMismatch = errors.New("sha256 does not match")
	ErrNoSpace      = errors.New("not enough disk space")
	// ErrIncomplete means reading the upload failed: the phone disconnected, stalled past the
	// timeout, or sent fewer bytes than it announced. Wraps the underlying read error.
	ErrIncomplete = errors.New("upload incomplete")
)

const (
	partialDirName = ".beam-partial"
	// minFreeAfter: never fill the disk completely; Windows misbehaves badly on a full system drive.
	minFreeAfter = 512 << 20 // 512 MiB
)

type Store struct {
	dir     string
	partial string
	mu      sync.Mutex // only for the rename fallback in publish
	now     func() time.Time
}

// New prepares dir (creating it if needed) and removes .part files left by a previous run that
// crashed. It must only be called while no other beam is running (beam binding its port first
// guarantees that).
func New(dir string) (*Store, error) {
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("download dir must be an absolute path: %q", dir)
	}
	partial := filepath.Join(dir, partialDirName)
	if err := os.MkdirAll(partial, 0o700); err != nil {
		return nil, fmt.Errorf("creating %s: %w", partial, err)
	}
	stale, _ := filepath.Glob(filepath.Join(partial, "*.part"))
	for _, p := range stale {
		_ = os.Remove(p)
	}
	return &Store{dir: dir, partial: partial, now: time.Now}, nil
}

// Dir is the folder files are saved into.
func (s *Store) Dir() string { return s.dir }

// SaveRequest describes one incoming file.
type SaveRequest struct {
	Name        string // as sent by the phone; sanitized here. May be empty.
	ContentType string // the phone's CLAIM about the type; a fallback hint, the bytes win (see chooseExt)
	Size        int64  // exact size if known, or -1 (multipart uploads don't say)
	SHA256      []byte // expected hash, or nil to skip the check
}

// Result describes a saved file.
type Result struct {
	Name   string // final name in the download folder (may differ from the requested one)
	Path   string
	Size   int64
	SHA256 string // hex
}

// Save streams r to disk and publishes it. See the package comment for the steps.
func (s *Store) Save(req SaveRequest, r io.Reader) (res Result, err error) {
	// Refuse up front if it obviously won't fit. Even with a check, the disk can fill up while
	// we write (other programs write too), so a disk-full error mid-stream is handled as well.
	if req.Size >= 0 {
		if free, ok := freeBytes(s.dir); ok && uint64(req.Size)+minFreeAfter > free {
			return Result{}, fmt.Errorf("%w: need %d MiB, %d MiB free", ErrNoSpace, req.Size>>20, free>>20)
		}
	}

	tmp, err := os.CreateTemp(s.partial, "*.part")
	if err != nil {
		return Result{}, fmt.Errorf("creating temp file: %w", err)
	}
	published := false
	defer func() {
		if !published {
			tmp.Close()
			os.Remove(tmp.Name()) // never leave a half-written file behind
		}
	}()

	// One pass: every chunk goes to the file AND the hasher. 500 MB is read from the network
	// once, never held in memory (io.Copy uses a 32 KiB buffer), and never re-read for hashing.
	h := sha256.New()
	head := &prefixWriter{max: 512} // the first 512 bytes, for content sniffing
	tr := &trackingReader{r: r}
	n, err := io.Copy(io.MultiWriter(tmp, h, head), tr)
	if err != nil {
		if tr.err != nil { // the network side failed
			return Result{}, fmt.Errorf("%w: %w", ErrIncomplete, tr.err)
		}
		if isDiskFull(err) { // the disk side failed
			return Result{}, fmt.Errorf("%w: %v", ErrNoSpace, err)
		}
		return Result{}, fmt.Errorf("writing file: %w", err)
	}
	if req.Size >= 0 && n != req.Size {
		return Result{}, fmt.Errorf("%w: got %d of %d bytes", ErrIncomplete, n, req.Size)
	}
	sum := h.Sum(nil)
	if req.SHA256 != nil && !bytes.Equal(sum, req.SHA256) {
		return Result{}, fmt.Errorf("%w: got %x, want %x", ErrHashMismatch, sum, req.SHA256)
	}

	// fsync BEFORE publishing: otherwise a power cut right after could leave a final-named file
	// whose contents never reached the disk.
	if err := tmp.Sync(); err != nil {
		return Result{}, fmt.Errorf("syncing file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return Result{}, fmt.Errorf("closing file: %w", err)
	}

	// Extension: the user's own name wins if it has one. Otherwise look at the actual bytes
	// (M4 bug: an Android app labelled JPEGs and PDFs "text/plain", so they arrived as .txt).
	ext := chooseExt(req.ContentType, head.buf)
	name := Sanitize(req.Name)
	switch {
	case name == "":
		name = "beam-" + s.now().Format("20060102-150405") + ext
	case filepath.Ext(name) == "":
		name = Sanitize(name + ext) // re-sanitize: adding ".txt" to "CON" makes "CON.txt"
	}
	final, err := s.publish(tmp.Name(), name)
	if err != nil {
		return Result{}, err
	}
	published = true
	return Result{Name: filepath.Base(final), Path: final, Size: n, SHA256: hex.EncodeToString(sum)}, nil
}

// publish moves the finished temp file to dir under name, or "name (1).ext", "name (2).ext", ...
// It must NEVER overwrite an existing file (yours, or another upload finishing at the same time).
//
// The trick: os.Link (a hard link) fails if the target already exists, and creating it is
// atomic. So "check the name is free" and "take it" are one step that can't race. A plain
// "if it doesn't exist, rename" has a gap between the check and the rename where two uploads
// of photo.jpg could both see it free and one would overwrite the other.
//
// FAT32/exFAT (many USB drives) don't support hard links; for those we fall back to check-then-
// rename under a mutex, which is safe against other beam uploads (all go through here), just not
// against some other program creating the same name in that instant.
func (s *Store) publish(tmpPath, name string) (string, error) {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 1000; i++ {
		candidate := name
		if i > 0 {
			candidate = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		final := filepath.Join(s.dir, candidate)

		err := os.Link(tmpPath, final)
		if err == nil {
			_ = os.Remove(tmpPath) // the file now lives under its final name; drop the temp name
			return final, nil
		}
		if errors.Is(err, fs.ErrExist) {
			continue // name taken: try the next one
		}

		// Hard links unsupported here: fall back.
		s.mu.Lock()
		_, statErr := os.Lstat(final)
		if errors.Is(statErr, fs.ErrNotExist) {
			err = os.Rename(tmpPath, final)
			s.mu.Unlock()
			if err != nil {
				return "", fmt.Errorf("publishing %s: %w", candidate, err)
			}
			return final, nil
		}
		s.mu.Unlock()
	}
	return "", fmt.Errorf("publishing %s: 1000 files with that name already exist", name)
}

// chooseExt picks a file extension from the content itself, falling back to the declared type.
//
// http.DetectContentType implements the WHATWG "MIME sniffing" algorithm: it looks for magic
// numbers in the first 512 bytes (FF D8 FF = JPEG, "%PDF-" = PDF, "ftyp" = MP4, PK = ZIP, ...).
//   - sniffed type is specific        -> use it (the bytes don't lie; a header can)
//   - else the declared type is specific (e.g. video/quicktime, which sniffing doesn't know)
//     -> use that
//   - else ".txt" only if the bytes really look like text; otherwise no extension, which is more
//     honest than a wrong one.
func chooseExt(declared string, head []byte) string {
	sniffed := http.DetectContentType(head)
	if mt := mediaType(sniffed); !isGeneric(mt) {
		return extFor(mt)
	}
	if mt := mediaType(declared); !isGeneric(mt) {
		return extFor(mt)
	}
	if mediaType(sniffed) == "text/plain" && len(head) > 0 {
		return ".txt"
	}
	return ""
}

func mediaType(contentType string) string {
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return ""
	}
	return mt
}

// isGeneric: types that say nothing useful about what the file is.
func isGeneric(mt string) bool {
	return mt == "" || mt == "application/octet-stream" || mt == "text/plain"
}

// extFor maps a media type to its usual extension. Go's own list for image/jpeg is
// [.jfif .jpe .jpeg .jpg] (alphabetical), so common types are pinned explicitly.
func extFor(mt string) string {
	common := map[string]string{
		"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp",
		"image/bmp": ".bmp", "application/pdf": ".pdf", "application/zip": ".zip",
		"video/mp4": ".mp4", "video/webm": ".webm", "audio/mpeg": ".mp3", "audio/wave": ".wav",
		"audio/wav": ".wav", "application/ogg": ".ogg", "audio/ogg": ".ogg", "text/plain": ".txt",
		"text/html": ".html", "video/quicktime": ".mov",
	}
	if e, ok := common[mt]; ok {
		return e
	}
	if exts, _ := mime.ExtensionsByType(mt); len(exts) > 0 {
		return exts[0]
	}
	return ""
}

// prefixWriter keeps the first max bytes written to it and discards the rest. It sits in the
// MultiWriter next to the file and the hasher, so sniffing costs no extra read.
type prefixWriter struct {
	buf []byte
	max int
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	if room := p.max - len(p.buf); room > 0 {
		p.buf = append(p.buf, b[:min(room, len(b))]...)
	}
	return len(b), nil // always "accept" everything, or MultiWriter would stop
}

// trackingReader remembers the error from the READ side, so Save can tell "the phone hung up"
// (a 400-type problem) apart from "the disk failed" (a 500/507-type problem). io.Copy alone
// returns either kind as just "an error".
type trackingReader struct {
	r   io.Reader
	err error
}

func (t *trackingReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if err != nil && err != io.EOF {
		t.err = err
	}
	return n, err
}
