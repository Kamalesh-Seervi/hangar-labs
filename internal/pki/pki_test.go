package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

var now = time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)

func TestLoadOrCreate(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "ca")
	ca, created, err := LoadOrCreate(dir, now)
	if err != nil || !created {
		t.Fatalf("create = %v, %v", created, err)
	}
	if !ca.Cert.IsCA || !ca.Cert.MaxPathLenZero || len(ca.Cert.PermittedDNSDomains) == 0 || !ca.Cert.PermittedDNSDomainsCritical {
		t.Fatalf("CA properties = %+v", ca.Cert)
	}
	if st, _ := os.Stat(filepath.Join(dir, KeyFile)); st.Mode().Perm() != 0o600 {
		t.Fatalf("key permissions = %v", st.Mode().Perm())
	}
	again, created, err := LoadOrCreate(dir, now.Add(24*time.Hour))
	if err != nil || created || again.Fingerprint() != ca.Fingerprint() {
		t.Fatalf("reload = %v, %v", created, err)
	}
	if len(ca.Fingerprint()) != 64 {
		t.Fatalf("fingerprint = %q", ca.Fingerprint())
	}
}

func TestExpiringCAIsReportedNotReplaced(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ca, _, err := LoadOrCreate(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	late := ca.Cert.NotAfter.Add(-7 * 24 * time.Hour)
	same, created, err := LoadOrCreate(dir, late)
	if !errdefs.Is(err, errdefs.KindFailedPrecondition) || created || same.Fingerprint() != ca.Fingerprint() {
		t.Fatalf("expiring CA: created=%v err=%v", created, err)
	}
}

func TestLoadRejectsMismatchedKey(t *testing.T) {
	t.Parallel()
	a, b := t.TempDir(), t.TempDir()
	if _, _, err := LoadOrCreate(a, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadOrCreate(b, now); err != nil {
		t.Fatal(err)
	}
	keyB, _ := os.ReadFile(filepath.Join(b, KeyFile))
	if err := os.WriteFile(filepath.Join(a, KeyFile), keyB, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(a); !errdefs.Is(err, errdefs.KindFailedPrecondition) {
		t.Fatalf("mismatched key err = %v", err)
	}
}

// issue signs a leaf certificate with the CA, as cert-manager would.
func issue(t *testing.T, ca *CA, dnsNames []string, ips []net.IP) *x509.Certificate {
	t.Helper()
	kb, _ := pem.Decode(ca.KeyPEM)
	caKey, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(42), Subject: pkix.Name{CommonName: "leaf"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		DNSNames: dnsNames, IPAddresses: ips,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func TestNameConstraintsProtectRealDomains(t *testing.T) {
	t.Parallel()
	ca, _, err := LoadOrCreate(t.TempDir(), now)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	verify := func(leaf *x509.Certificate, name string) error {
		_, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: name, CurrentTime: now})
		return err
	}
	ok := issue(t, ca, []string{"*.hangar.localhost", "hangar.localhost"}, nil)
	if err := verify(ok, "argocd.hangar.localhost"); err != nil {
		t.Fatalf("lab certificate must verify: %v", err)
	}
	for _, real := range []string{"www.google.com", "github.com", "evil.localhost.example.com"} {
		leaf := issue(t, ca, []string{real}, nil)
		if err := verify(leaf, real); err == nil || !strings.Contains(err.Error(), "constraint") {
			t.Errorf("the CA must not be able to vouch for %s (err = %v)", real, err)
		}
	}
	lan := issue(t, ca, []string{"lab.test"}, []net.IP{net.ParseIP("192.168.1.10")})
	if err := verify(lan, "lab.test"); err == nil {
		t.Error("non-loopback IP SANs must be rejected")
	}
}

func TestDomainPermitted(t *testing.T) {
	t.Parallel()
	for d, want := range map[string]bool{
		"hangar.localhost": true, "localhost": true, "lab.test": true, "corp.internal": true,
		"127-0-0-1.sslip.io": true, "x.home.arpa": true, "example.com": false, "localhost.com": false, "mytest": false,
	} {
		if DomainPermitted(d) != want {
			t.Errorf("DomainPermitted(%q) != %v", d, want)
		}
	}
}

func TestPlanTrust(t *testing.T) {
	t.Parallel()
	ca := &CA{Dir: "/state/ca"}
	mac, err := PlanTrust(ca, "darwin", false)
	if err != nil || len(mac.Commands) != 1 || mac.Commands[0].Name != "security" || !strings.Contains(mac.Commands[0].String(), "/state/ca/ca.crt") {
		t.Fatalf("darwin plan = %+v, %v", mac, err)
	}
	if rm, _ := PlanTrust(ca, "darwin", true); !strings.Contains(rm.Commands[0].String(), "remove-trusted-cert") {
		t.Fatalf("darwin removal = %+v", rm)
	}
	linux, err := PlanTrust(ca, "linux", false)
	if err != nil || len(linux.Commands) != 0 || len(linux.Manual) != 2 {
		t.Fatalf("linux plan = %+v, %v", linux, err)
	}
	if _, err := PlanTrust(ca, "plan9", false); !errdefs.Is(err, errdefs.KindNotImplemented) {
		t.Fatalf("unsupported OS err = %v", err)
	}
}
