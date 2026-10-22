package app

import (
	"context"
	"crypto/x509"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/pki"
)

// TrustStatus describes hangar's certificate authority and whether this
// machine trusts it.
type TrustStatus struct {
	CertPath    string    `json:"certPath"`
	Fingerprint string    `json:"fingerprint"`
	Subject     string    `json:"subject"`
	NotAfter    time.Time `json:"notAfter"`
	Permitted   []string  `json:"permitted"`
	// Trusted reports whether the operating system's verifier accepts the CA.
	Trusted bool `json:"trusted"`
	// Manual and Notes come from the trust plan for this OS.
	Manual []string `json:"manual,omitempty"`
	Notes  []string `json:"notes,omitempty"`
}

// CATrustStatus loads the CA (creating it on first use) and checks whether
// the system trust store accepts it.
func (a *App) CATrustStatus() (TrustStatus, error) {
	ca, err := a.CA()
	if err != nil {
		return TrustStatus{}, err
	}
	st := TrustStatus{
		CertPath: ca.CertPath(), Fingerprint: ca.Fingerprint(), Subject: ca.Cert.Subject.CommonName,
		NotAfter: ca.Cert.NotAfter, Permitted: pki.PermittedDomains, Trusted: systemTrusts(ca.Cert),
	}
	if plan, err := pki.PlanTrust(ca, pki.HostGOOS(), false); err == nil {
		st.Manual, st.Notes = plan.Manual, plan.Notes
	}
	return st, nil
}

// systemTrusts reports whether the platform verifier (on macOS the
// Security framework, which honors the login keychain's trust settings)
// accepts cert.
func systemTrusts(cert *x509.Certificate) bool {
	_, err := cert.Verify(x509.VerifyOptions{KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
	return err == nil
}

// TrustCA adds the CA to (or with remove, removes it from) the operating
// system trust store. Commands that need sudo are returned for the user
// to run.
func (a *App) TrustCA(ctx context.Context, remove bool) (pki.TrustPlan, error) {
	ca, err := a.CA()
	if err != nil {
		return pki.TrustPlan{}, err
	}
	plan, err := pki.PlanTrust(ca, pki.HostGOOS(), remove)
	if err != nil {
		return pki.TrustPlan{}, err
	}
	if len(plan.Commands) > 0 {
		if err := pki.ApplyTrust(ctx, a.Exec(), plan); err != nil {
			return plan, err
		}
	}
	return plan, nil
}
