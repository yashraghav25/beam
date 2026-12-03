package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadOrCreate_CreatesThenReloadsSameToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.json") // parent dir does not exist yet

	first, created, err := LoadOrCreate(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !created {
		t.Fatal("expected created=true on first run")
	}
	if len(first.Token) != 43 {
		t.Fatalf("token length = %d, want 43", len(first.Token))
	}
	if first.Port != DefaultPort {
		t.Fatalf("port = %d, want %d", first.Port, DefaultPort)
	}

	second, created, err := LoadOrCreate(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if created {
		t.Fatal("expected created=false on second run")
	}
	if second != first {
		t.Fatalf("reloaded config differs: %+v vs %+v", second, first)
	}
}

func TestLoadOrCreate_BrokenFileIsAnErrorNotARegeneration(t *testing.T) {
	cases := map[string]string{
		"not json":      "{nope",
		"unknown field": `{"name":"x","port":53318,"token":"` + mustToken(t) + `","prot":1}`,
		"bad port":      `{"name":"x","port":70000,"token":"` + mustToken(t) + `"}`,
		"short token":   `{"name":"x","port":53318,"token":"abc"}`,
		"empty name":    `{"name":"","port":53318,"token":"` + mustToken(t) + `"}`,
		"relative dir":  `{"name":"x","port":53318,"token":"` + mustToken(t) + `","download_dir":"rel/dir"}`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := LoadOrCreate(path); err == nil {
				t.Fatal("expected an error")
			}
			// The broken file must be left alone so the user can fix it.
			got, _ := os.ReadFile(path)
			if string(got) != content {
				t.Fatal("broken config was overwritten")
			}
		})
	}
}

func TestSave_LeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	cfg := Config{Name: "x", Port: 1234, Token: mustToken(t)}
	for i := 0; i < 3; i++ { // overwrite a few times
		if err := Save(path, cfg); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
	if len(entries) != 1 {
		t.Fatalf("want exactly config.json, got %d entries", len(entries))
	}
}

func TestSave_RejectsInvalid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := Save(path, Config{Name: "x", Port: 0, Token: mustToken(t)}); err == nil {
		t.Fatal("expected error for port 0")
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("invalid config was written")
	}
}

func TestNewToken_Unique(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		tok := mustToken(t)
		if seen[tok] {
			t.Fatal("duplicate token")
		}
		seen[tok] = true
	}
}

func mustToken(t *testing.T) string {
	t.Helper()
	tok, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestDownloadDir(t *testing.T) {
	tok := mustToken(t)
	abs := filepath.Join(t.TempDir(), "incoming")

	// An M1-era config file (no download_dir) must still load: the field is optional.
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"name":"x","port":53318,"token":"`+tok+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := LoadOrCreate(path)
	if err != nil {
		t.Fatalf("old config without download_dir: %v", err)
	}
	def, err := cfg.ResolvedDownloadDir()
	if err != nil || !filepath.IsAbs(def) || filepath.Base(def) != "beam" {
		t.Fatalf("default dir = %q, err = %v", def, err)
	}

	cfg.DownloadDir = abs
	if got, _ := cfg.ResolvedDownloadDir(); got != abs {
		t.Fatalf("custom dir = %q, want %q", got, abs)
	}
}
