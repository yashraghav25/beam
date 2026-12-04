package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yashraghav25/beam/internal/clipboard"
	"github.com/yashraghav25/beam/internal/store"
)

const testToken = "Zm9vYmFyYmF6cXV4cXV1eGNvcmdlZ3JhdWx0Z2FycGx5" // any string works for the server

func newTestServer(t *testing.T) (http.Handler, *fakeClock) {
	h, clk, _ := newTestServerWithClip(t)
	return h, clk
}

func newTestServerWithClip(t *testing.T) (http.Handler, *fakeClock, *clipboard.Fake) {
	env := newTestEnv(t)
	return env.h, env.clk, env.clip
}

// testEnv is a server wired to a fake clipboard and a real file store in a temp folder.
type testEnv struct {
	h      http.Handler
	clk    *fakeClock
	clip   *clipboard.Fake
	store  *store.Store
	notice *recordingNotifier
}

// recordingNotifier remembers every notice, so tests can check what the user would see.
type recordingNotifier struct {
	mu      sync.Mutex
	notices []notice
}

type notice struct{ title, body, path string }

func (r *recordingNotifier) Notify(title, body, path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notices = append(r.notices, notice{title, body, path})
}

func (r *recordingNotifier) all() []notice {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]notice(nil), r.notices...)
}

func newTestEnv(t *testing.T) testEnv {
	t.Helper()
	clk := newFakeClock()
	clip := &clipboard.Fake{}
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec := &recordingNotifier{}
	s := New(Options{
		Name:      "test-laptop",
		Version:   "test",
		Token:     testToken,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)), // keep test output clean
		Now:       clk.Now,
		Clipboard: clip,
		Files:     st,
		Notifier:  rec,
	})
	return testEnv{h: s.Handler(), clk: clk, clip: clip, store: st, notice: rec}
}

// do sends one request from a given client IP and returns the recorded response.
func do(h http.Handler, method, path, auth, ip string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader("hello"))
	req.RemoteAddr = ip + ":50000"
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPing_NoAuthNeeded(t *testing.T) {
	h, clk := newTestServer(t)
	clk.Advance(90 * time.Second)

	rec := do(h, "GET", "/v0/ping", "", "192.168.29.78")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body struct {
		Name    string `json:"name"`
		API     string `json:"api"`
		UptimeS int64  `json:"uptime_s"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Name != "test-laptop" || body.API != "v0" || body.UptimeS != 90 {
		t.Fatalf("unexpected body: %+v", body)
	}
}

func TestAuth(t *testing.T) {
	cases := []struct {
		name string
		auth string
		want int
	}{
		{"no header", "", http.StatusUnauthorized},
		{"wrong token", "Bearer nope", http.StatusUnauthorized},
		{"wrong scheme", "Basic " + testToken, http.StatusUnauthorized},
		{"scheme only", "Bearer", http.StatusUnauthorized},
		{"empty token", "Bearer    ", http.StatusUnauthorized},
		{"token with suffix", "Bearer " + testToken + "x", http.StatusUnauthorized},
		{"correct", "Bearer " + testToken, http.StatusNoContent}, // passes auth, text copied
		{"lowercase scheme", "bearer " + testToken, http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newTestServer(t) // fresh server per case, so the limiter doesn't carry over
			rec := do(h, "POST", "/v0/text", tc.auth, "192.168.29.78")
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			if tc.want == http.StatusUnauthorized && rec.Header().Get("WWW-Authenticate") == "" {
				t.Fatal("401 without WWW-Authenticate header")
			}
		})
	}
}

func TestRateLimit_BlocksAfterFiveFailures_EvenWithCorrectToken(t *testing.T) {
	h, clk := newTestServer(t)
	const attacker = "192.168.29.66"

	for i := 1; i <= 5; i++ {
		if rec := do(h, "POST", "/v0/text", "Bearer wrong", attacker); rec.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d: status = %d, want 401", i, rec.Code)
		}
	}
	rec := do(h, "POST", "/v0/text", "Bearer wrong", attacker)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("6th failure: status = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") != "12" {
		t.Fatalf("Retry-After = %q, want 12", rec.Header().Get("Retry-After"))
	}

	// While blocked, even the right token is refused: no guessing during the block.
	if rec := do(h, "POST", "/v0/text", "Bearer "+testToken, attacker); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("correct token while blocked: status = %d, want 429", rec.Code)
	}

	// A different device on the LAN is unaffected.
	if rec := do(h, "POST", "/v0/text", "Bearer "+testToken, "192.168.29.78"); rec.Code != http.StatusNoContent {
		t.Fatalf("other client: status = %d, want 204", rec.Code)
	}

	// After the refill period the blocked client may try again.
	clk.Advance(12 * time.Second)
	if rec := do(h, "POST", "/v0/text", "Bearer "+testToken, attacker); rec.Code != http.StatusNoContent {
		t.Fatalf("after 12s with correct token: status = %d, want 204", rec.Code)
	}
}

func TestSuccessfulRequestsAreNeverLimited(t *testing.T) {
	h, _ := newTestServer(t)
	for i := 0; i < 100; i++ {
		if rec := do(h, "POST", "/v0/text", "Bearer "+testToken, "192.168.29.78"); rec.Code != http.StatusNoContent {
			t.Fatalf("request %d: status = %d", i, rec.Code)
		}
	}
}

func TestRouting(t *testing.T) {
	h, _ := newTestServer(t)
	cases := []struct {
		method, path string
		want         int
	}{
		{"POST", "/v0/ping", http.StatusMethodNotAllowed},
		{"GET", "/v0/text", http.StatusMethodNotAllowed},
		{"GET", "/nope", http.StatusNotFound},
		{"POST", "/v0/file", http.StatusUnauthorized}, // exists, but needs auth
	}
	for _, tc := range cases {
		if rec := do(h, tc.method, tc.path, "", "192.168.29.78"); rec.Code != tc.want {
			t.Errorf("%s %s: status = %d, want %d", tc.method, tc.path, rec.Code, tc.want)
		}
	}
}

func TestBearerToken(t *testing.T) {
	cases := []struct {
		in, tok string
		ok      bool
	}{
		{"Bearer abc", "abc", true},
		{"BEARER abc", "abc", true},
		{"Bearer  abc ", "abc", true},
		{"Bearer", "", false},
		{"Basic abc", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		tok, ok := bearerToken(tc.in)
		if tok != tc.tok || ok != tc.ok {
			t.Errorf("bearerToken(%q) = (%q, %v), want (%q, %v)", tc.in, tok, ok, tc.tok, tc.ok)
		}
	}
}
