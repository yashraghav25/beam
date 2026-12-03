package server

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/yashraghav25/beam/internal/clipboard"
)

// postText sends POST /v0/text with the right token, the given content type and body.
func postText(h http.Handler, contentType, body string, extra map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/v0/text", strings.NewReader(body))
	req.RemoteAddr = "192.168.29.78:50000"
	req.Header.Set("Authorization", "Bearer "+testToken)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestText_CopiesExactText(t *testing.T) {
	h, _, clip := newTestServerWithClip(t)
	const msg = "https://example.com/watch?v=abc&t=42 — हिंदी 🚀\nsecond line"
	rec := postText(h, "text/plain; charset=utf-8", msg, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (body %s)", rec.Code, rec.Body)
	}
	// The server passes text through unchanged; CRLF conversion is the Windows clipboard's job.
	if got := clip.Texts(); len(got) != 1 || got[0] != msg {
		t.Fatalf("clipboard got %q, want [%q]", got, msg)
	}
}

func TestText_ContentTypes(t *testing.T) {
	cases := []struct {
		ct   string
		want int
	}{
		{"text/plain", http.StatusNoContent},
		{"text/plain; charset=utf-8", http.StatusNoContent},
		{"text/plain; charset=UTF-8", http.StatusNoContent},
		{"TEXT/PLAIN", http.StatusNoContent}, // media types are case-insensitive
		{"", http.StatusUnsupportedMediaType},
		{"application/json", http.StatusUnsupportedMediaType},
		{"text/plain; charset=iso-8859-1", http.StatusUnsupportedMediaType},
		{"text/plain; charset", http.StatusUnsupportedMediaType}, // malformed
	}
	for _, tc := range cases {
		t.Run(tc.ct, func(t *testing.T) {
			h, _, _ := newTestServerWithClip(t)
			if rec := postText(h, tc.ct, "hi", nil); rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

func TestText_RejectsBadBodiesWithoutTouchingClipboard(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int
	}{
		{"empty", "", http.StatusBadRequest},
		{"invalid utf-8", "abc\xff\xfe", http.StatusBadRequest},
		{"NUL byte", "before\x00after", http.StatusBadRequest},
		{"too large", strings.Repeat("a", maxTextBytes+1), http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _, clip := newTestServerWithClip(t)
			if rec := postText(h, "text/plain", tc.body, nil); rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			if n := len(clip.Texts()); n != 0 {
				t.Fatalf("clipboard was written %d times; a rejected request must not touch it", n)
			}
		})
	}
}

func TestText_ExactlyAtLimitIsAccepted(t *testing.T) {
	h, _, clip := newTestServerWithClip(t)
	body := strings.Repeat("a", maxTextBytes) // off-by-one check: the limit itself is allowed
	if rec := postText(h, "text/plain", body, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if got := clip.Texts(); len(got) != 1 || len(got[0]) != maxTextBytes {
		t.Fatal("64 KiB body was not copied intact")
	}
}

func TestText_SensitiveHeader(t *testing.T) {
	cases := []struct {
		value     string
		want      int
		sensitive bool
	}{
		{"", http.StatusNoContent, false}, // header absent
		{"0", http.StatusNoContent, false},
		{"1", http.StatusNoContent, true},
		{"true", http.StatusBadRequest, false}, // typos must not silently copy a secret as ordinary text
		{"yes", http.StatusBadRequest, false},
		{" 1", http.StatusBadRequest, false},
	}
	for _, tc := range cases {
		t.Run("value="+tc.value, func(t *testing.T) {
			h, _, clip := newTestServerWithClip(t)
			extra := map[string]string{}
			if tc.value != "" {
				extra["X-Beam-Sensitive"] = tc.value
			}
			rec := postText(h, "text/plain", "hunter2", extra)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			items := clip.Items()
			if tc.want != http.StatusNoContent {
				if len(items) != 0 {
					t.Fatal("rejected request must not touch the clipboard")
				}
				return
			}
			if len(items) != 1 {
				t.Fatalf("clipboard writes = %d, want 1", len(items))
			}
			want := clipboard.Options{}
			if tc.sensitive {
				want = clipboard.Options{Sensitive: true, ClearAfter: sensitiveClearAfter}
			}
			if items[0].Opt != want {
				t.Fatalf("options = %+v, want %+v", items[0].Opt, want)
			}
		})
	}
}

func TestText_BusyClipboardIs503WithRetryAfter(t *testing.T) {
	h, _, clip := newTestServerWithClip(t)
	clip.SetErr(clipboard.ErrBusy)
	rec := postText(h, "text/plain", "hi", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("Retry-After = %q, want 1", rec.Header().Get("Retry-After"))
	}

	// Retrying after the clipboard frees up works: 503 is temporary.
	clip.SetErr(nil)
	if rec := postText(h, "text/plain", "hi", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("retry: status = %d, want 204", rec.Code)
	}
}

func TestText_SentAtHeaderIsOptionalAndTolerated(t *testing.T) {
	h, clk, _ := newTestServerWithClip(t)
	for _, v := range []string{strconv.FormatInt(clk.Now().UnixMilli()-40, 10), "garbage", "-5"} {
		if rec := postText(h, "text/plain", "hi", map[string]string{"X-Beam-Sent-At": v}); rec.Code != http.StatusNoContent {
			t.Fatalf("X-Beam-Sent-At=%q: status = %d, want 204", v, rec.Code)
		}
	}
}

func TestText_StillRequiresAuth(t *testing.T) {
	h, _, clip := newTestServerWithClip(t)
	req := httptest.NewRequest("POST", "/v0/text", strings.NewReader("hi"))
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || len(clip.Texts()) != 0 {
		t.Fatalf("status = %d, copies = %d; want 401 and nothing copied", rec.Code, len(clip.Texts()))
	}
}
