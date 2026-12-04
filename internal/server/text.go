package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yashraghav25/beam/internal/clipboard"
)

const (
	maxTextBytes     = 64 << 10         // 64 KiB: a lot of text, still tiny in memory
	textReadTimeout  = 10 * time.Second // 64 KiB arrives in milliseconds on your LAN; 10 s is generous
	clipboardTimeout = 2 * time.Second  // how long we wait for a busy clipboard before 503

	// sensitiveClearAfter: how long a secret stays on the clipboard before beam clears it (only
	// if it's still there and nothing newer was copied). Long enough to switch apps and paste.
	sensitiveClearAfter = 30 * time.Second
)

// Clipboard is the only thing the server needs from a clipboard. It's declared HERE, where it
// is used, rather than in the clipboard package: in Go the consumer defines the interface. Tests
// pass clipboard.Fake; production passes the Windows worker. Neither needs to know about this.
type Clipboard interface {
	SetText(ctx context.Context, text string, opt clipboard.Options) error
}

// handleText implements POST /v0/text (docs/PROTOCOL-v0.md). Checks run cheapest-first, and
// everything is validated BEFORE touching the clipboard, so a bad request never clobbers what
// the user had copied.
func (s *Server) handleText(w http.ResponseWriter, r *http.Request) {
	// Per-request read deadline. This goes through statusRecorder.Unwrap (middleware.go) to
	// reach the real connection. httptest's recorder doesn't support it, hence the ignored error.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(textReadTimeout))

	if !isPlainUTF8(r.Header.Get("Content-Type")) {
		writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be text/plain; charset=utf-8")
		return
	}
	var opt clipboard.Options
	switch r.Header.Get("X-Beam-Sensitive") {
	case "", "0":
	case "1":
		opt = clipboard.Options{Sensitive: true, ClearAfter: sensitiveClearAfter}
	default:
		// Strict on purpose: a typo like "true" or "yes" must not silently copy a password as
		// ordinary text, without its protections.
		writeError(w, http.StatusBadRequest, `X-Beam-Sensitive must be "0" or "1"`)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxTextBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "text is larger than 64 KiB")
			return
		}
		writeError(w, http.StatusBadRequest, "could not read body")
		return
	}
	switch {
	case len(body) == 0:
		writeError(w, http.StatusBadRequest, "empty body")
		return
	case !utf8.Valid(body):
		writeError(w, http.StatusBadRequest, "body is not valid UTF-8")
		return
	case bytes.IndexByte(body, 0) >= 0:
		// The Windows clipboard ends text at the first NUL, so the rest would silently vanish.
		writeError(w, http.StatusBadRequest, "body contains a NUL byte")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), clipboardTimeout)
	defer cancel()
	start := time.Now()
	err = s.clip.SetText(ctx, string(body), opt)
	clipMs := float64(time.Since(start).Microseconds()) / 1000

	if err != nil {
		if errors.Is(err, clipboard.ErrBusy) {
			s.log.Warn("clipboard busy", "clipboard_ms", clipMs)
			w.Header().Set("Retry-After", "1")
			writeError(w, http.StatusServiceUnavailable, "clipboard busy, retry")
			return
		}
		s.log.Error("set clipboard failed", "err", err)
		writeError(w, http.StatusInternalServerError, "could not set clipboard")
		return
	}

	// Log sizes and timings, never the text itself.
	attrs := []any{"bytes", len(body), "sensitive", opt.Sensitive, "clipboard_ms", clipMs}
	if sent, ok := sentAtMillis(r); ok {
		// Phone clock vs laptop clock: only as good as their NTP sync (tens of ms). A rough
		// end-to-end number; clipboard_ms above is the exact laptop-side cost.
		attrs = append(attrs, "since_phone_ms", s.now().UnixMilli()-sent)
	}
	s.log.Info("text copied", attrs...)
	s.noticeTextCopied(utf8.RuneCount(body), opt.Sensitive)
	w.WriteHeader(http.StatusNoContent)
}

// isPlainUTF8 accepts "text/plain" with no charset or with charset utf-8, in any letter case.
func isPlainUTF8(contentType string) bool {
	mt, params, err := mime.ParseMediaType(contentType)
	if err != nil || mt != "text/plain" {
		return false
	}
	cs, ok := params["charset"]
	return !ok || strings.EqualFold(cs, "utf-8") || strings.EqualFold(cs, "utf8")
}

// sentAtMillis reads the optional X-Beam-Sent-At header (Unix epoch milliseconds).
func sentAtMillis(r *http.Request) (int64, bool) {
	v := r.Header.Get("X-Beam-Sent-At")
	if v == "" {
		return 0, false
	}
	ms, err := strconv.ParseInt(v, 10, 64)
	return ms, err == nil && ms > 0
}
