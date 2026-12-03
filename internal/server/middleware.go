package server

import (
	"net/http"
	"time"
)

// statusRecorder wraps http.ResponseWriter to remember the status code and byte count, which
// the standard ResponseWriter doesn't expose. This is the classic Go middleware trick: embed
// the interface, override the methods you need to observe.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK // Write without WriteHeader means an implicit 200
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the real ResponseWriter through this wrapper.
// Without it, M4's per-request deadlines and Flush would fail with "feature not supported".
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// logRequests logs one line per request. Only the PATH, never the query string or headers:
// those are where secrets end up.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		s.log.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"bytes", rec.bytes,
			"ms", float64(time.Since(start).Microseconds())/1000,
			"remote", clientIP(r),
		)
	})
}
