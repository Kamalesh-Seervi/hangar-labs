# Secrets and security: OpenBao, External Secrets and Trivy

The `security` profile sets up secrets management and scanning the way a
platform team would:

| Module | What it does | Equivalent |
|---|---|---|
| `openbao` | Secrets store with a web UI, the open-source fork of HashiCorp Vault | Vault, Google Secret Manager |
| `external-secrets` | Syncs secrets from OpenBao into Kubernetes Secrets | External Secrets Operator for Red Hat OpenShift |
| `trivy-operator` | Scans workloads for vulnerabilities, misconfigurations and exposed secrets | Red Hat Advanced Cluster Security, GKE security posture |

```yaml
spec:
  profiles: [security]
```

## OpenBao

OpenBao configures itself on first start:

- a KV version 2 secrets engine at `secret/`, with a demo secret
  `secret/demo/app`;
- the `userpass` login method with an `admin` user;
- Kubernetes authentication, with a role that lets the External Secrets
  Operator read `secret/*`.

It unseals itself after every restart with a key derived for the lab, so it
is never sealed when you need it, and its data survives `hangar down` and
`hangar resume`. No root token is kept.

### Log in

```sh
hangar creds openbao      # URL, user admin and password
```

The web UI is at `https://bao.hangar.localhost:8443/ui/`; choose the
*Username* method. For the CLI (`brew install openbao`):

```sh
export BAO_ADDR=https://bao.hangar.localhost:8443
export BAO_CACERT=~/.local/state/hangar/ca/ca.crt
bao login -method=userpass username=admin           # prompts for the password
bao kv put secret/shop/db username=shop password=s3cret host=pg-rw.data.svc port=5432
bao kv get secret/shop/db
```

The `vault` CLI works as well, with `VAULT_ADDR` and `VAULT_CACERT`.

## Sync secrets into Kubernetes

The `openbao` ClusterSecretStore is ready for every namespace. Pick whole
secrets or single fields; examples in [examples/security](../examples/security):

```sh
kubectl create namespace shop
kubectl -n shop apply -f docs/examples/security/external-secret.yaml
kubectl -n shop get externalsecret db           # STATUS SecretSynced
kubectl -n shop get secret db -o jsonpath='{.data.password}' | base64 -d
```

[external-secret-templated.yaml](../examples/security/external-secret-templated.yaml)
builds the Secret an app expects from individual fields, such as a
`DATABASE_URL` with the password URL-encoded:

```yaml
target:
  name: db-url
  template:
    engineVersion: v2
    data:
      DATABASE_URL: "postgresql://{{ .username }}:{{ .password | urlquery }}@{{ .host }}:{{ .port }}/shop?sslmode=require"
```

Changes in OpenBao reach the Secret within `refreshInterval`. Deleting the
ExternalSecret deletes the Secret it created.

### Read-only by design

The operator's OpenBao role can only read `secret/*`. To let it write (for
`PushSecret`) or to read other paths, extend the `external-secrets` policy as
`admin`:

```sh
bao policy read external-secrets
```

## Vulnerability and configuration scanning

The Trivy Operator scans every workload in the background (except system
namespaces) and stores the results as resources next to them:

```sh
kubectl get vulnerabilityreports -A          # CVEs per container image
kubectl get configauditreports -A            # misconfigurations, such as missing limits or root containers
kubectl get exposedsecretreports -A          # secrets baked into images
```

Look at one in detail, or list what is critical across the lab:

```sh
kubectl -n data get vulnerabilityreport replicaset-pgweb-f47984d4d-pgweb -o yaml
kubectl get vulnerabilityreports -A -o json | jq -r '.items[] |
  select(.report.summary.criticalCount > 0) |
  "\(.metadata.namespace)/\(.report.artifact.repository):\(.report.artifact.tag)  critical=\(.report.summary.criticalCount)"'
```

Scans report medium, high and critical findings that have a fix. One Trivy
server inside the lab holds the vulnerability database, and scans read images
through the lab's registry caches.

## Security of the lab itself

- The lab gateway listens on `127.0.0.1` only.
- Passwords are derived per lab and never written to disk or logs.
- OpenBao's unseal key is a Secret in the lab, which is right for a lab and
  wrong for production.

See [SECURITY.md](../../SECURITY.md) for hangar's security model.

## Coming later

Kyverno policies and image signature checks are on the
[roadmap](../roadmap.md).
