---
title: Certificate not ready (cert-manager)
rules: certificate-not-ready
---
Symptoms: an HTTPS endpoint serves no or an old certificate; the cert-manager Certificate is not Ready.

Diagnose: `describe` the Certificate and its CertificateRequest; `events` in the namespace; check that the issuer (ClusterIssuer/Issuer) is Ready.
Common causes: the issuer is not ready, the DNS name is not allowed by the issuer (hangar's lab CA only signs lab domains), ACME challenges cannot complete.
Fix: fix the issuer or the requested names; cert-manager retries automatically.
Verify: the Certificate is Ready and the Secret holds the new certificate.
