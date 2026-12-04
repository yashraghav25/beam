package server

import (
	"net/http"
	"strings"
	"testing"
)

func TestNotify_TextCopied_NeverShowsTheText(t *testing.T) {
	env := newTestEnv(t)
	const secretish = "my bank OTP is 482913"
	if rec := postText(env.h, "text/plain", secretish, nil); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code)
	}
	if rec := postText(env.h, "text/plain", "hunter2", map[string]string{"X-Beam-Sensitive": "1"}); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code)
	}
	got := env.notice.all()
	if len(got) != 2 {
		t.Fatalf("notices = %d, want 2", len(got))
	}
	for _, n := range got {
		all := n.title + n.body + n.path
		if strings.Contains(all, "482913") || strings.Contains(all, "hunter2") || strings.Contains(all, "OTP") {
			t.Fatalf("notice leaks shared text: %+v", n)
		}
	}
	if !strings.Contains(got[0].body, "21 characters") {
		t.Fatalf("normal notice should give the size: %+v", got[0])
	}
	if !strings.Contains(got[1].title, "secret") || !strings.Contains(got[1].body, "30 s") {
		t.Fatalf("sensitive notice should say it's a secret that clears: %+v", got[1])
	}
}

func TestNotify_CharactersNotBytes(t *testing.T) {
	env := newTestEnv(t)
	postText(env.h, "text/plain", "हिंदी🚀", nil) // 6 characters, 22 bytes
	if got := env.notice.all(); len(got) != 1 || !strings.Contains(got[0].body, "6 characters") {
		t.Fatalf("notices = %+v, want 6 characters", got)
	}
}

func TestNotify_FileSavedPointsAtTheFile(t *testing.T) {
	env := newTestEnv(t)
	r := decodeFileResp(t, postFile(env, make([]byte, 3<<20), map[string]string{"X-Beam-Filename": "IMG_2041.jpg"}))
	got := env.notice.all()
	if len(got) != 1 {
		t.Fatalf("notices = %d, want 1", len(got))
	}
	if !strings.Contains(got[0].body, r.Name) || !strings.Contains(got[0].body, "3.0 MB") || !strings.HasSuffix(got[0].path, r.Name) {
		t.Fatalf("file notice = %+v", got[0])
	}
}

func TestNotify_NothingOnFailure(t *testing.T) {
	env := newTestEnv(t)
	postText(env.h, "application/json", "{}", nil)                                          // 415
	postText(env.h, "text/plain", "", nil)                                                  // 400
	postFile(env, []byte("x"), map[string]string{"X-Beam-SHA256": strings.Repeat("0", 64)}) // 422
	if got := env.notice.all(); len(got) != 0 {
		t.Fatalf("failed requests must not notify: %+v", got)
	}
}
