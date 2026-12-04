package server

import (
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"time"

	"github.com/yashraghav25/beam/internal/store"
)

const (
	maxFileBytes = 4 << 30 // 4 GiB per upload
	// Multipart adds boundaries and part headers around the file; this allowance covers them.
	multipartOverhead = 1 << 20
	// uploadIdleTimeout: an upload may be SLOW, but if no bytes arrive for this long the phone
	// has gone away (left Wi-Fi, app killed) and we free the connection and delete the .part.
	uploadIdleTimeout = 30 * time.Second
)

// FileStore is what the server needs to save uploads (store.Store in production and tests).
type FileStore interface {
	Save(req store.SaveRequest, r io.Reader) (store.Result, error)
}

// handleFile implements POST /v0/file (docs/PROTOCOL-v0.md). Two body styles:
//
//   - raw: the request body IS the file. Name from X-Beam-Filename (optional, percent-encoded).
//   - multipart/form-data: a normal form upload; the first part that carries a filename is the
//     file. This is what most HTTP clients send for "attach a file", and it includes the name.
//
// Either way the file is streamed straight to disk: memory use is ~32 KiB whatever the size.
func (s *Server) handleFile(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	// We need the size up front: to reject oversized uploads before reading a byte, and to check
	// free disk space. Chunked uploads (no Content-Length) are refused.
	if r.ContentLength < 0 {
		writeError(w, http.StatusLengthRequired, "Content-Length is required")
		return
	}
	if r.ContentLength > maxFileBytes+multipartOverhead {
		writeError(w, http.StatusRequestEntityTooLarge, "file is larger than 4 GiB")
		return
	}

	var wantSHA []byte
	if v := r.Header.Get("X-Beam-SHA256"); v != "" {
		b, err := hex.DecodeString(v)
		if err != nil || len(b) != 32 {
			writeError(w, http.StatusBadRequest, "X-Beam-SHA256 must be 64 hex characters")
			return
		}
		wantSHA = b
	}

	// Idle timeout instead of a total timeout: every Read pushes the deadline 30 s further out.
	// A 4 GiB upload over slow Wi-Fi may take many minutes and that's fine; 30 s of silence isn't.
	body := &idleDeadlineReader{
		r:    http.MaxBytesReader(w, r.Body, maxFileBytes+multipartOverhead),
		rc:   http.NewResponseController(w),
		idle: uploadIdleTimeout,
	}

	req := store.SaveRequest{ContentType: r.Header.Get("Content-Type"), Size: r.ContentLength, SHA256: wantSHA}
	var src io.Reader = body

	mediaType, params, _ := mime.ParseMediaType(req.ContentType)
	if mediaType == "multipart/form-data" {
		part, err := firstFilePart(body, params["boundary"])
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		defer part.Close()
		req.Name = part.FileName()
		req.ContentType = part.Header.Get("Content-Type")
		req.Size = -1 // Content-Length counted the whole form, not just this file
		src = part
	} else {
		if v := r.Header.Get("X-Beam-Filename"); v != "" {
			name, err := url.PathUnescape(v)
			if err != nil {
				writeError(w, http.StatusBadRequest, "X-Beam-Filename is not valid percent-encoding")
				return
			}
			req.Name = name
		}
	}

	res, err := s.files.Save(req, src)
	if err != nil {
		var tooBig *http.MaxBytesError
		switch {
		case errors.As(err, &tooBig):
			writeError(w, http.StatusRequestEntityTooLarge, "file is larger than 4 GiB")
		case errors.Is(err, store.ErrHashMismatch):
			writeError(w, http.StatusUnprocessableEntity, "SHA-256 mismatch; the file was discarded")
		case errors.Is(err, store.ErrNoSpace):
			writeError(w, http.StatusInsufficientStorage, "not enough disk space on the laptop")
		case errors.Is(err, store.ErrIncomplete):
			// The phone probably can't read this (it hung up), but answer anyway.
			writeError(w, http.StatusBadRequest, "upload incomplete; the partial file was discarded")
		default:
			s.log.Error("saving upload failed", "err", err)
			writeError(w, http.StatusInternalServerError, "could not save the file")
			return
		}
		s.log.Warn("upload rejected", "err", err)
		return
	}

	elapsed := time.Since(start)
	s.log.Info("file saved",
		"name", res.Name,
		"bytes", res.Size,
		"ms", elapsed.Milliseconds(),
		"mbps", mbps(res.Size, elapsed),
	)
	s.noticeFileSaved(res.Name, res.Path, res.Size)
	writeJSON(w, http.StatusCreated, map[string]any{"name": res.Name, "size": res.Size, "sha256": res.SHA256})
}

// firstFilePart walks a multipart body and returns the first part with a filename. Parts before
// it (ordinary form fields) are skipped. NextPart streams: nothing is buffered to memory or disk,
// unlike r.ParseMultipartForm, which would spool a large file to a temp file first.
// (Part.FileName already strips directories, but the store sanitizes again: never rely on one
// layer for a security rule.)
func firstFilePart(body io.Reader, boundary string) (*multipart.Part, error) {
	if boundary == "" {
		return nil, errors.New("multipart body without a boundary")
	}
	mr := multipart.NewReader(body, boundary)
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			return nil, errors.New("multipart body contains no file")
		}
		if err != nil {
			return nil, errors.New("malformed multipart body")
		}
		if p.FileName() != "" {
			return p, nil
		}
		p.Close()
	}
}

// idleDeadlineReader extends the connection's read deadline before every Read. The deadline
// reaches the real connection through statusRecorder.Unwrap (middleware.go). httptest's recorder
// doesn't support deadlines, so errors from SetReadDeadline are ignored.
type idleDeadlineReader struct {
	r    io.Reader
	rc   *http.ResponseController
	idle time.Duration
}

func (d *idleDeadlineReader) Read(p []byte) (int, error) {
	_ = d.rc.SetReadDeadline(time.Now().Add(d.idle))
	return d.r.Read(p)
}

func mbps(bytes int64, d time.Duration) float64 {
	if d <= 0 {
		return 0
	}
	return float64(int64(float64(bytes)*8/d.Seconds()/1e6*10)) / 10 // one decimal place
}
