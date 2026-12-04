// Package tlscert gives beam a long-lived self-signed TLS certificate that the phone PINS.
//
// Why self-signed + pinned instead of a "real" certificate: a CA can only certify a public
// domain name, and beam lives at a private LAN address that changes. Pinning is stronger
// anyway: the phone trusts exactly ONE certificate (beam's), not the ~150 CAs a phone trusts by
// default, any of which could in principle issue a certificate for anything.
//
// The pin is the SHA-256 of the whole certificate (that's what HTTP Shortcuts compares), so the
// certificate must stay the same for years. Every phone shortcut breaks if it changes. Hence the
// rules below: create once, never silently regenerate, fail loudly on damage.
package tlscert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yashraghav25/beam/internal/fsutil"
)

const (
	certFile = "cert.pem"
	keyFile  = "key.pem"
	validFor = 20 * 365 * 24 * time.Hour // pinned by fingerprint, so expiry only causes harm
)

// Identity is beam's certificate, ready for tls.Config, plus the fingerprint the phone pins.
type Identity struct {
	Cert        tls.Certificate
	Fingerprint string // SHA-256 of the DER certificate, "AB:CD:...", as HTTP Shortcuts expects
	CertPath    string
}

// LoadOrCreate loads the certificate and key from dir, creating them on first run.
//
// Crash safety through ORDERING. Two files can't be written atomically together, so we write the
// key first and the certificate second. The certificate's existence is the "commit point":
//
//	neither file            -> first run: create both
//	key only                -> a previous creation crashed before the cert was written; no phone
//	                           can have pinned a cert that never existed, so it's safe to redo
//	cert only, or both bad  -> damage (someone deleted or edited the key): STOP with an error.
//	                           Regenerating would silently break every pinned phone shortcut.
func LoadOrCreate(dir, commonName string) (id Identity, created bool, err error) {
	certPath, keyPath := filepath.Join(dir, certFile), filepath.Join(dir, keyFile)
	certPEM, certErr := os.ReadFile(certPath)
	keyPEM, keyErr := os.ReadFile(keyPath)
	certMissing, keyMissing := errors.Is(certErr, fs.ErrNotExist), errors.Is(keyErr, fs.ErrNotExist)

	switch {
	case certErr == nil && keyErr == nil:
		id, err := load(certPEM, keyPEM)
		if err != nil {
			return Identity{}, false, fmt.Errorf("TLS files in %s are damaged (%w). Fix or restore them; deleting BOTH creates a new certificate, which means re-pinning every phone shortcut", dir, err)
		}
		id.CertPath = certPath
		return id, false, nil

	case certMissing && (keyMissing || keyErr == nil):
		id, err := create(dir, certPath, keyPath, commonName)
		if err != nil {
			return Identity{}, false, err
		}
		return id, true, nil

	case certErr == nil && keyMissing:
		return Identity{}, false, fmt.Errorf("%s exists but %s is missing. beam won't silently make a new certificate (that would break every pinned phone shortcut). Restore the key, or delete %s too to start over and re-pin", certPath, keyPath, certPath)

	default:
		return Identity{}, false, fmt.Errorf("reading TLS files in %s: %w", dir, errors.Join(certErr, keyErr))
	}
}

func load(certPEM, keyPEM []byte) (Identity, error) {
	// X509KeyPair also checks that the private key matches the certificate's public key.
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return Identity{}, err
	}
	return Identity{Cert: cert, Fingerprint: Fingerprint(cert.Certificate[0])}, nil
}

func create(dir, certPath, keyPath, commonName string) (Identity, error) {
	// ECDSA P-256: small, fast, and supported by every Android version HTTP Shortcuts runs on.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Identity{}, err
	}
	// Serial numbers must be unique per issuer; 128 random bits is the standard way to get that.
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return Identity{}, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: commonName, Organization: []string{"beam (self-signed)"}},
		NotBefore:    now.Add(-time.Hour), // tolerate a phone clock that's a bit behind
		NotAfter:     now.Add(validFor),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key) // self-signed
	if err != nil {
		return Identity{}, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return Identity{}, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})

	// Key FIRST, certificate SECOND: see LoadOrCreate for why this order is the crash-safety plan.
	if err := fsutil.WriteFileAtomic(keyPath, keyPEM, 0o600); err != nil {
		return Identity{}, err
	}
	if err := fsutil.WriteFileAtomic(certPath, certPEM, 0o644); err != nil {
		return Identity{}, err
	}
	id, err := load(certPEM, keyPEM)
	id.CertPath = certPath
	return id, err
}

// Fingerprint is the SHA-256 of a DER certificate as colon-separated uppercase hex:
// "7B:50:2C:...". This is the string you paste into HTTP Shortcuts' "Check Certificate
// Fingerprint only" field.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}

// ServerConfig is beam's TLS configuration.
//
// HTTP/2 is deliberately not offered (NextProtos is http/1.1 only, and the server sets
// TLSNextProto to an empty map). beam handles one request at a time from one phone, so HTTP/2's
// multiplexing buys nothing, and HTTP/1.1 keeps behaviour identical to what M1-M5 tested
// (e.g. Content-Length handling for uploads).
func ServerConfig(id Identity) *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{id.Cert},
		MinVersion:   tls.VersionTLS12,
		NextProtos:   []string{"http/1.1"},
	}
}
