package server

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fileResp struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func postFile(env testEnv, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/v0/file", bytes.NewReader(body))
	req.RemoteAddr = "192.168.29.78:50000"
	req.Header.Set("Authorization", "Bearer "+testToken)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	env.h.ServeHTTP(rec, req)
	return rec
}

func decodeFileResp(t *testing.T, rec *httptest.ResponseRecorder) fileResp {
	t.Helper()
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", rec.Code, rec.Body)
	}
	var r fileResp
	if err := json.NewDecoder(rec.Body).Decode(&r); err != nil {
		t.Fatal(err)
	}
	return r
}

func onDisk(t *testing.T, env testEnv, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(env.store.Dir(), name))
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	return b
}

func randomFile(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestFile_RawUpload(t *testing.T) {
	env := newTestEnv(t)
	data := randomFile(t, 2<<20)
	sum := sha256.Sum256(data)

	rec := postFile(env, data, map[string]string{
		"Content-Type":    "video/mp4",
		"X-Beam-Filename": "my%20trip%20%F0%9F%9A%80.mp4", // "my trip 🚀.mp4", percent-encoded
		"X-Beam-SHA256":   hex.EncodeToString(sum[:]),
	})
	r := decodeFileResp(t, rec)
	if r.Name != "my trip 🚀.mp4" || r.Size != int64(len(data)) || r.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("response = %+v", r)
	}
	if !bytes.Equal(onDisk(t, env, r.Name), data) {
		t.Fatal("saved file differs from upload")
	}
}

func TestFile_RawUploadWithoutNameGetsGeneratedName(t *testing.T) {
	env := newTestEnv(t)
	r := decodeFileResp(t, postFile(env, []byte("png bytes"), map[string]string{"Content-Type": "image/png"}))
	if !strings.HasPrefix(r.Name, "beam-") || !strings.HasSuffix(r.Name, ".png") {
		t.Fatalf("name = %q, want beam-<time>.png", r.Name)
	}
}

func TestFile_Multipart(t *testing.T) {
	env := newTestEnv(t)
	data := randomFile(t, 1<<20)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("note", "an ordinary form field before the file") // must be skipped
	fw, _ := mw.CreateFormFile("file", "IMG_2041.jpg")
	fw.Write(data)
	mw.Close()

	rec := postFile(env, buf.Bytes(), map[string]string{"Content-Type": mw.FormDataContentType()})
	r := decodeFileResp(t, rec)
	if r.Name != "IMG_2041.jpg" || r.Size != int64(len(data)) {
		t.Fatalf("response = %+v", r)
	}
	if !bytes.Equal(onDisk(t, env, r.Name), data) {
		t.Fatal("saved file differs from upload")
	}
}

func TestFile_MultipartWithoutFile(t *testing.T) {
	env := newTestEnv(t)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("note", "no file here")
	mw.Close()
	if rec := postFile(env, buf.Bytes(), map[string]string{"Content-Type": mw.FormDataContentType()}); rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestFile_HashMismatchIs422AndNothingIsKept(t *testing.T) {
	env := newTestEnv(t)
	wrong := sha256.Sum256([]byte("different"))
	rec := postFile(env, []byte("hello"), map[string]string{
		"X-Beam-Filename": "a.txt",
		"X-Beam-SHA256":   hex.EncodeToString(wrong[:]),
	})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}
	if _, err := os.Stat(filepath.Join(env.store.Dir(), "a.txt")); err == nil {
		t.Fatal("a file with the wrong hash was kept")
	}
}

func TestFile_HeaderValidation(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"bad sha", map[string]string{"X-Beam-SHA256": "xyz"}, http.StatusBadRequest},
		{"short sha", map[string]string{"X-Beam-SHA256": "abcd"}, http.StatusBadRequest},
		{"bad percent-encoding", map[string]string{"X-Beam-Filename": "100%.txt"}, http.StatusBadRequest},
		{"multipart without boundary", map[string]string{"Content-Type": "multipart/form-data"}, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rec := postFile(newTestEnv(t), []byte("x"), tc.headers); rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.want, rec.Body)
			}
		})
	}
}

func TestFile_SizeLimits(t *testing.T) {
	env := newTestEnv(t)

	// No Content-Length (chunked upload) -> 411, before reading anything.
	req := httptest.NewRequest("POST", "/v0/file", strings.NewReader("x"))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.ContentLength = -1
	rec := httptest.NewRecorder()
	env.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusLengthRequired {
		t.Fatalf("no Content-Length: status = %d, want 411", rec.Code)
	}

	// Announced size over the limit -> 413, also before reading anything.
	req = httptest.NewRequest("POST", "/v0/file", strings.NewReader("x"))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.ContentLength = maxFileBytes + multipartOverhead + 1
	rec = httptest.NewRecorder()
	env.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("too large: status = %d, want 413", rec.Code)
	}
}

func TestFile_PathTraversalStaysInDownloadFolder(t *testing.T) {
	env := newTestEnv(t)
	r := decodeFileResp(t, postFile(env, []byte("x"), map[string]string{"X-Beam-Filename": "..%5C..%5CWindows%5Cwin.ini"}))
	if r.Name != "win.ini" {
		t.Fatalf("name = %q, want win.ini", r.Name)
	}
	if _, err := os.Stat(filepath.Join(env.store.Dir(), "win.ini")); err != nil {
		t.Fatal("file should be inside the download folder")
	}
}

func TestFile_RequiresAuth(t *testing.T) {
	env := newTestEnv(t)
	req := httptest.NewRequest("POST", "/v0/file", strings.NewReader("x"))
	rec := httptest.NewRecorder()
	env.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}
