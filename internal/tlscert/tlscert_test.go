package tlscert

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestLoadOrCreate_CreatesOnceThenReloadsSameFingerprint(t *testing.T) {
	dir := t.TempDir()
	a, created, err := LoadOrCreate(dir, "beam test")
	if err != nil || !created {
		t.Fatalf("first run: created=%v err=%v", created, err)
	}
	b, created, err := LoadOrCreate(dir, "beam test")
	if err != nil || created {
		t.Fatalf("second run: created=%v err=%v", created, err)
	}
	if a.Fingerprint != b.Fingerprint {
		t.Fatal("fingerprint changed between runs: every pinned phone would break")
	}

	leaf, err := x509.ParseCertificate(a.Cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if time.Until(leaf.NotAfter) < 10*365*24*time.Hour {
		t.Fatalf("certificate expires %v; a pinned cert should last many years", leaf.NotAfter)
	}
	if info, err := os.Stat(filepath.Join(dir, keyFile)); err == nil && info.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatalf("private key is readable by others: %v", info.Mode())
	}
}

func TestFingerprint_FormatMatchesHTTPShortcuts(t *testing.T) {
	id, _, err := LoadOrCreate(t.TempDir(), "beam test")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^([0-9A-F]{2}:){31}[0-9A-F]{2}$`).MatchString(id.Fingerprint) {
		t.Fatalf("fingerprint %q is not 32 colon-separated uppercase hex bytes", id.Fingerprint)
	}
	sum := sha256.Sum256(id.Cert.Certificate[0])
	if strings.ReplaceAll(id.Fingerprint, ":", "") != fmt.Sprintf("%X", sum) {
		t.Fatal("fingerprint is not the SHA-256 of the DER certificate")
	}
}

// The commit-point rules from LoadOrCreate.
func TestLoadOrCreate_CrashAndDamageRules(t *testing.T) {
	t.Run("key only: crashed mid-creation, safe to redo", func(t *testing.T) {
		dir := t.TempDir()
		LoadOrCreate(dir, "x")
		os.Remove(filepath.Join(dir, certFile))
		if _, created, err := LoadOrCreate(dir, "x"); err != nil || !created {
			t.Fatalf("created=%v err=%v; want a fresh certificate", created, err)
		}
	})
	t.Run("cert only: key deleted, must refuse", func(t *testing.T) {
		dir := t.TempDir()
		LoadOrCreate(dir, "x")
		os.Remove(filepath.Join(dir, keyFile))
		_, _, err := LoadOrCreate(dir, "x")
		if err == nil || !strings.Contains(err.Error(), "won't silently make a new certificate") {
			t.Fatalf("err = %v; want a loud refusal", err)
		}
		if _, err := os.Stat(filepath.Join(dir, certFile)); err != nil {
			t.Fatal("the existing certificate must be left alone")
		}
	})
	t.Run("corrupted cert: must refuse and leave files", func(t *testing.T) {
		dir := t.TempDir()
		LoadOrCreate(dir, "x")
		os.WriteFile(filepath.Join(dir, certFile), []byte("garbage"), 0o644)
		if _, _, err := LoadOrCreate(dir, "x"); err == nil || !strings.Contains(err.Error(), "damaged") {
			t.Fatalf("err = %v; want 'damaged'", err)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, certFile)); string(got) != "garbage" {
			t.Fatal("damaged file was overwritten; the user may want to inspect or restore it")
		}
	})
	t.Run("mismatched key: must refuse", func(t *testing.T) {
		a, b := t.TempDir(), t.TempDir()
		LoadOrCreate(a, "x")
		LoadOrCreate(b, "x")
		otherKey, _ := os.ReadFile(filepath.Join(b, keyFile))
		os.WriteFile(filepath.Join(a, keyFile), otherKey, 0o600)
		if _, _, err := LoadOrCreate(a, "x"); err == nil {
			t.Fatal("a key that doesn't match the certificate must be rejected")
		}
	})
}

// pinnedClient behaves like HTTP Shortcuts with "Check Certificate Fingerprint only": it ignores
// normal CA validation and accepts ONLY a certificate whose SHA-256 matches the pin.
func pinnedClient(pin string) *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true, // skip CA checks... (safe ONLY because of the next line)
				VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
					if len(rawCerts) == 0 || Fingerprint(rawCerts[0]) != pin {
						return errors.New("certificate fingerprint does not match the pin")
					}
					return nil
				},
			},
		},
	}
}

// TestPinning_EndToEnd: a real TLS server with beam's certificate. The right pin connects; a
// different certificate (an attacker's, or beam after an accidental regeneration) is refused.
func TestPinning_EndToEnd(t *testing.T) {
	id, _, err := LoadOrCreate(t.TempDir(), "beam test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "proto=%s", r.Proto)
	}))
	srv.TLS = ServerConfig(id)
	srv.StartTLS()
	defer srv.Close()

	resp, err := pinnedClient(id.Fingerprint).Get(srv.URL)
	if err != nil {
		t.Fatalf("correct pin refused: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "proto=HTTP/1.1" {
		t.Fatalf("got %q; want HTTP/1.1 (HTTP/2 is deliberately not offered)", body)
	}

	impostor, _, _ := LoadOrCreate(t.TempDir(), "beam test") // same name, different key
	if _, err := pinnedClient(impostor.Fingerprint).Get(srv.URL); err == nil {
		t.Fatal("a client pinned to a DIFFERENT certificate connected; pinning is not working")
	}

	// And a normal client (CA validation, no pin) must refuse the self-signed certificate.
	if _, err := (&http.Client{Timeout: 5 * time.Second}).Get(srv.URL); err == nil {
		t.Fatal("an ordinary client accepted a self-signed certificate")
	}
}
