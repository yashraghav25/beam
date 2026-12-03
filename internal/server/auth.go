package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"math"
	"net/http"
	"strconv"
	"strings"
)

// requireAuth wraps a handler so it only runs for requests carrying the right bearer token.
//
// Order matters:
//  1. Rate-limit check FIRST. A blocked client gets 429 without the token even being looked
//     at, so it can't keep guessing during the block, not even with the right token.
//  2. Token check. Failure charges the limiter and returns 401.
//  3. Success calls the wrapped handler and charges nothing.
func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)
		key := limiterKey(ip)

		if ok, wait := s.limiter.Allow(key); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
			writeError(w, http.StatusTooManyRequests, "too many failed attempts")
			return
		}

		if !s.validToken(r.Header.Get("Authorization")) {
			s.limiter.Fail(key)
			s.log.Warn("auth failed", "remote", ip, "path", r.URL.Path) // never log the header value
			// RFC 6750: a 401 for bearer auth should say which scheme is expected.
			w.Header().Set("WWW-Authenticate", `Bearer realm="beam"`)
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}

		next.ServeHTTP(w, r)
	})
}

// validToken checks an Authorization header value against the configured token.
//
// Two things to notice:
//   - subtle.ConstantTimeCompare takes the same time whether the first byte or the last byte
//     differs. A plain == stops at the first mismatch, and that timing difference can, in
//     principle, be measured to guess a secret one byte at a time.
//   - We compare SHA-256 hashes, not raw tokens. ConstantTimeCompare returns early when the
//     LENGTHS differ, which leaks the length; hashing makes both sides 32 bytes, always.
func (s *Server) validToken(header string) bool {
	tok, ok := bearerToken(header)
	if !ok {
		return false
	}
	got := sha256.Sum256([]byte(tok))
	return subtle.ConstantTimeCompare(got[:], s.tokenHash[:]) == 1
}

// bearerToken extracts the token from "Bearer <token>". The scheme name is case-insensitive
// (RFC 7235), so "bearer x" is accepted too.
func bearerToken(header string) (string, bool) {
	scheme, tok, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	tok = strings.TrimSpace(tok)
	return tok, tok != ""
}
