// Package pki manages hangar's local certificate authority. The CA signs the
// lab gateway's certificates (through cert-manager) so lab endpoints get
// trusted HTTPS once the CA is added to the OS trust store (`hangar trust`).
//
// The CA is name-constrained to reserved development domains and loopback
// addresses: even if its private key leaked, it could not be used to
// impersonate real websites.
package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/fsutil"
)

// PermittedDomains are the only DNS domains the CA may sign for: special-use
// and private names that can never belong to a public website.
var PermittedDomains = []string{"localhost", "test", "internal", "home.arpa", "sslip.io", "nip.io"}

// File names inside the CA directory.
const (
	CertFile = "ca.crt"
	KeyFile  = "ca.key"
)

const validity = 5 * 365 * 24 * time.Hour

// CA is a loaded certificate authority.
type CA struct {
	Cert    *x509.Certificate
	CertPEM []byte
	KeyPEM  []byte
	Dir     string
}

// CertPath is the CA certificate file, for trust stores.
func (c *CA) CertPath() string { return filepath.Join(c.Dir, CertFile) }

// Fingerprint returns the SHA-256 fingerprint of the certificate.
func (c *CA) Fingerprint() string {
	sum := sha256.Sum256(c.Cert.Raw)
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

// DomainPermitted reports whether the CA may sign for a domain and its subdomains.
func DomainPermitted(domain string) bool {
	d := strings.ToLower(strings.TrimSuffix(domain, "."))
	for _, p := range PermittedDomains {
		if d == p || strings.HasSuffix(d, "."+p) {
			return true
		}
	}
	return false
}

// LoadOrCreate loads the CA from dir, creating it on first use. A CA that is
// about to expire (or is unreadable) is reported, never silently replaced,
// because replacing it would invalidate the user's OS trust.
func LoadOrCreate(dir string, now time.Time) (*CA, bool, error) {
	ca, err := Load(dir)
	if err == nil {
		if now.After(ca.Cert.NotAfter.Add(-30 * 24 * time.Hour)) {
			return ca, false, errdefs.WithHint(
				errdefs.Newf(errdefs.KindFailedPrecondition, "the hangar CA expires on %s", ca.Cert.NotAfter.Format(time.DateOnly)),
				"rotate it with 'hangar trust --rotate' and re-run 'hangar up'")
		}
		return ca, false, nil
	}
	if !errdefs.IsNotFound(err) {
		return nil, false, err
	}
	ca, err = create(dir, now)
	return ca, err == nil, err
}

// Load reads an existing CA.
func Load(dir string) (*CA, error) {
	certPEM, err := os.ReadFile(filepath.Join(dir, CertFile)) //nolint:gosec // hangar-managed state file
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errdefs.New(errdefs.KindNotFound, "no hangar CA yet")
	}
	if err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, KeyFile)) //nolint:gosec // hangar-managed state file
	if err != nil {
		return nil, fmt.Errorf("reading CA key: %w", err)
	}
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errdefs.Newf(errdefs.KindFailedPrecondition, "%s is not a PEM certificate", filepath.Join(dir, CertFile))
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, errdefs.Wrap(errdefs.KindFailedPrecondition, fmt.Errorf("parsing CA certificate: %w", err))
	}
	kb, _ := pem.Decode(keyPEM)
	if kb == nil {
		return nil, errdefs.New(errdefs.KindFailedPrecondition, "CA key is not PEM encoded")
	}
	key, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return nil, errdefs.Wrap(errdefs.KindFailedPrecondition, fmt.Errorf("parsing CA key: %w", err))
	}
	if !key.PublicKey.Equal(cert.PublicKey) {
		return nil, errdefs.New(errdefs.KindFailedPrecondition, "CA key does not match the CA certificate")
	}
	return &CA{Cert: cert, CertPEM: certPEM, KeyPEM: keyPEM, Dir: dir}, nil
}

func create(dir string, now time.Time) (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization:       []string{"hangar"},
			OrganizationalUnit: []string{owner()},
			CommonName:         "hangar local development CA",
		},
		NotBefore:                   now.Add(-time.Hour),
		NotAfter:                    now.Add(validity),
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid:       true,
		IsCA:                        true,
		MaxPathLenZero:              true,
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         PermittedDomains,
		PermittedIPRanges: []*net.IPNet{
			{IP: net.IPv4(127, 0, 0, 0), Mask: net.CIDRMask(8, 32)},
			{IP: net.IPv6loopback, Mask: net.CIDRMask(128, 128)},
		},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("creating CA certificate: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	// Key first: a certificate without its key is useless, the reverse is detected by Load.
	if err := fsutil.WriteFileAtomic(filepath.Join(dir, KeyFile), keyPEM, 0o600); err != nil {
		return nil, err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(dir, CertFile), certPEM, 0o644); err != nil { //nolint:gosec // certificates are public
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &CA{Cert: cert, CertPEM: certPEM, KeyPEM: keyPEM, Dir: dir}, nil
}

// owner identifies the machine and user in the CA subject, so the CA is
// recognizable in a keychain.
func owner() string {
	host, _ := os.Hostname()
	name := "unknown"
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	return name + "@" + host
}
