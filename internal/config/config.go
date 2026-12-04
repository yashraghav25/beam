// Package config loads and creates beam's on-disk configuration.
//
// The file lives in the per-user config directory (%AppData%\beam\config.json on Windows,
// ~/.config/beam/config.json on Linux). It holds the bearer token, so it must never be
// written in place: a crash halfway through would leave a corrupt file and a lost token.
package config

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/yashraghav25/beam/internal/fsutil"
)

const (
	DefaultPort = 53318
	tokenBytes  = 32 // 256 bits: far beyond brute-force range even without the rate limiter
	maxNameLen  = 64
)

// Config is everything beam needs to start. Field tags are the JSON keys in config.json.
type Config struct {
	Name  string `json:"name"`  // shown by /v0/ping so the phone knows which laptop answered
	Port  int    `json:"port"`  // TCP port to listen on
	Token string `json:"token"` // bearer token the phone must send; base64url, no padding

	// DownloadDir is where received files go. Optional: empty means the default,
	// Downloads\beam in your user folder (see ResolvedDownloadDir). Must be absolute if set.
	DownloadDir string `json:"download_dir,omitempty"`
}

// ResolvedDownloadDir returns DownloadDir, or the default if it's empty.
func (c Config) ResolvedDownloadDir() (string, error) {
	if c.DownloadDir != "" {
		return c.DownloadDir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("locating home folder: %w", err)
	}
	return filepath.Join(home, "Downloads", "beam"), nil
}

// DefaultPath returns the config file location for the current user.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locating user config dir: %w", err)
	}
	return filepath.Join(dir, "beam", "config.json"), nil
}

// LoadOrCreate reads the config at path. If no file exists it creates one with a fresh token
// and reports created=true.
//
// Every other problem (unreadable, malformed, invalid) is returned as an error. Silently
// regenerating a broken config would rotate the token and break every paired phone without
// telling anyone why.
func LoadOrCreate(path string) (cfg Config, created bool, err error) {
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		cfg, err := parse(data)
		if err != nil {
			return Config{}, false, fmt.Errorf("config %s: %w", path, err)
		}
		return cfg, false, nil

	case errors.Is(err, fs.ErrNotExist):
		cfg, err := newDefault()
		if err != nil {
			return Config{}, false, err
		}
		if err := Save(path, cfg); err != nil {
			return Config{}, false, err
		}
		return cfg, true, nil

	default:
		return Config{}, false, fmt.Errorf("reading config %s: %w", path, err)
	}
}

func parse(data []byte) (Config, error) {
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields() // a typo like "prot" becomes an error, not a silently ignored key
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("parsing: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate checks every field. It is exported so callers that override fields (e.g. -port)
// can re-validate.
func (c Config) Validate() error {
	if c.Name == "" || len(c.Name) > maxNameLen {
		return fmt.Errorf("name must be 1..%d bytes", maxNameLen)
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("port %d out of range 1..65535", c.Port)
	}
	if c.DownloadDir != "" && !filepath.IsAbs(c.DownloadDir) {
		return fmt.Errorf("download_dir must be an absolute path, got %q", c.DownloadDir)
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Token)
	if err != nil || len(raw) != tokenBytes {
		return fmt.Errorf("token must be %d random bytes, base64url without padding (run with a fresh config to regenerate)", tokenBytes)
	}
	return nil
}

// NewToken returns 32 bytes from the OS CSPRNG, base64url-encoded without padding (43 chars).
// base64url (not standard base64) because '+' and '/' are awkward in headers and URLs.
func NewToken() (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func newDefault() (Config, error) {
	tok, err := NewToken()
	if err != nil {
		return Config{}, err
	}
	name, err := os.Hostname()
	if err != nil || name == "" {
		name = "beam"
	}
	if len(name) > maxNameLen {
		name = name[:maxNameLen]
	}
	return Config{Name: name, Port: DefaultPort, Token: tok}, nil
}

// Save validates cfg and writes it atomically (temp file + fsync + rename, see fsutil). Readers
// see either the old file or the new one, never half of either.
func Save(path string, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("refusing to save invalid config: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return fsutil.WriteFileAtomic(path, data, 0o600)
}
