// Package server is beam's HTTP API (see docs/PROTOCOL-v0.md).
//
// M1: GET /v0/ping, bearer-token auth, failed-auth rate limiting, request logging.
// M2: POST /v0/text puts text on the clipboard (text.go).
// M4: POST /v0/file streams a file into the download folder (file.go).
package server

import (
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// Rate-limit defaults: 5 failed attempts back-to-back, then one every 12 s (5/min sustained).
const (
	failBurst   = 5
	failPer     = 12 * time.Second
	maxLimitKey = 4096 // bounds limiter memory; a home LAN has a few dozen addresses
)

// Options is everything the server needs. A struct instead of a long parameter list so adding
// a field later doesn't break every caller.
type Options struct {
	Name      string
	Version   string
	Token     string
	Logger    *slog.Logger
	Now       func() time.Time // nil = time.Now; tests inject a fake clock
	Clipboard Clipboard        // required
	Files     FileStore        // required
	Notifier  Notifier         // optional: nil = no notifications
}

type Server struct {
	name      string
	version   string
	tokenHash [sha256.Size]byte // we keep only the hash; see validToken in auth.go
	limiter   *failLimiter
	log       *slog.Logger
	now       func() time.Time
	started   time.Time
	clip      Clipboard
	files     FileStore
	notify    Notifier
}

func New(o Options) *Server {
	if o.Clipboard == nil {
		// A wiring bug in main, not a runtime condition: fail immediately and loudly.
		panic("server.New: Options.Clipboard is required")
	}
	if o.Files == nil {
		panic("server.New: Options.Files is required")
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	log := o.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Server{
		name:      o.Name,
		version:   o.Version,
		tokenHash: sha256.Sum256([]byte(o.Token)),
		limiter:   newFailLimiter(failBurst, failPer, maxLimitKey, now),
		log:       log,
		now:       now,
		started:   now(),
		clip:      o.Clipboard,
		files:     o.Files,
		notify:    notifierOrNoop(o.Notifier),
	}
}

// Handler builds the routing table. Order of wrapping, outermost first:
//
//	logRequests -> mux -> requireAuth (per route) -> handler
//
// Logging is outermost so even 401/404/405/429 responses get logged.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v0/ping", s.handlePing)
	mux.Handle("POST /v0/text", s.requireAuth(http.HandlerFunc(s.handleText)))
	mux.Handle("POST /v0/file", s.requireAuth(http.HandlerFunc(s.handleFile)))
	return s.logRequests(mux)
}

// NewHTTPServer applies the timeouts from DESIGN.md §4.4. There is deliberately no global
// ReadTimeout or WriteTimeout: they would kill multi-GB uploads in M4. Per-request deadlines
// via http.ResponseController come with those handlers.
func NewHTTPServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second, // Slowloris: a client drip-feeding headers forever
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
}

func (s *Server) handlePing(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"name":     s.name,
		"version":  s.version,
		"api":      "v0",
		"uptime_s": int64(s.now().Sub(s.started).Seconds()),
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// clientIP is the TCP peer address. We deliberately ignore X-Forwarded-For: there is no proxy
// in front of beam, so that header would be attacker-controlled and would let anyone pick
// their own rate-limit bucket.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func notifierOrNoop(n Notifier) Notifier {
	if n == nil {
		return noopNotifier{}
	}
	return n
}
