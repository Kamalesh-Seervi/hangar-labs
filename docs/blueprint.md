# Blueprint reference (`hangar.yaml`)

A blueprint declares one lab. hangar validates it strictly: unknown or
duplicate fields are errors, so typos never pass silently. The JSON schema at
[`schema/v1alpha1/lab.json`](../schema/v1alpha1/lab.json) gives editors
completion and validation; `hangar init` adds the schema line for the VS Code
YAML extension.

## Complete example

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/Kamalesh-Seervi/hangar-labs/main/schema/v1alpha1/lab.json
apiVersion: hangar/v1alpha1
kind: Lab
metadata:
  name: platform                 # lowercase letters, digits and dashes, at most 40 characters
  description: Team platform sandbox
spec:
  provider: kind                 # kind (default); crc is reserved for OpenShift Local
  kubernetesVersion: ""          # e.g. v1.36; empty = hangar's tested default
  nodes:
    controlPlanes: 1             # 1, or 3 for an HA control plane
    workers: 2                   # 0 runs workloads on the control plane
  domain: hangar.localhost       # endpoints are https://<host>.<domain>
  ports:
    https: 0                     # host ports on 127.0.0.1; 0 = automatic
    http: 0
  profiles: [gitops, observability, ocp-like]
  modules:
    gitea:
      enabled: false             # skip a module a profile brings in
    crossplane:
      enabled: true              # add one module without its profile
    podinfo:
      values:                    # Helm values merged over hangar's defaults
        replicaCount: 2
    argocd:
      version: 10.10.5           # override the pinned chart version (at your own risk)
  git:
    provider: github             # Argo CD reads GitHub instead of the in-lab Gitea
    url: https://github.example.com   # GitHub Enterprise Server; omit for github.com
    repos: [platform/deploy]     # registered in Argo CD with the host's token
  budget:
    memory: 12Gi                 # refuse to install modules that request more
```

## Fields

### `apiVersion`, `kind`

Always `hangar/v1alpha1` and `Lab`.

### `metadata`

| Field | Required | Description |
|---|---|---|
| `name` | yes | The lab's name: lowercase letters, digits and dashes, at most 40 characters. It names the cluster (`hangar-<name>`) and the lab's state directory. |
| `description` | no | Free text shown in the dashboard. |

### `spec.provider`

`kind` (the default) runs the cluster's nodes as containers in Docker or
Podman. `crc` (OpenShift Local) is accepted by the schema and reserved for
the upcoming provider; see the [roadmap](roadmap.md).

### `spec.kubernetesVersion`

The Kubernetes version of the kind node image, such as `v1.36` or `v1.36.2`.
Leave it empty for the version hangar is tested with. Catalog modules are
tested against that default.

### `spec.nodes`

| Field | Default | Description |
|---|---|---|
| `controlPlanes` | `1` | `1`, or `3` for a highly available control plane |
| `workers` | `0` in the schema, `1` from `hangar init` | Worker nodes. With `0`, workloads run on the control plane. |

More workers do not add capacity, since all nodes share the container
engine's CPU and memory. Use them to practice scheduling, affinity, node
drains and failures.

### `spec.domain`

The DNS domain of endpoints, `hangar.localhost` by default. Names under
`.localhost` resolve to your machine with no DNS setup.

Some tools (git, curl in containers, some language resolvers) do not resolve
`*.localhost`. For those, use a wildcard DNS service that points at
`127.0.0.1`, such as `127.0.0.1.nip.io` or `127.0.0.1.sslip.io`: hangar's CA
may sign names under `nip.io` and `sslip.io`.

### `spec.ports`

Host ports of the lab gateway on `127.0.0.1`. With `0` (the default) hangar
uses `443` and `80` when the container engine can bind them, so URLs need no
port (common with Docker Desktop), and otherwise `8443` and `8080`, or the
next free pair (common with Podman and colima). Set fixed ports to keep URLs
stable while you run several labs.

### `spec.profiles`

Profiles installed on top of the always-present `base` profile: `gitops`,
`observability`, `gcp`, `data`, `iac`, `ocp-like` and `security`. `hangar
profile list` shows what each contains, and the [catalog
reference](reference/catalog.md) has the details.

### `spec.modules`

Per-module settings, keyed by module name (`hangar module list`):

| Field | Description |
|---|---|
| `enabled` | `false` skips a module that a profile brings in. `true` installs a module without its profile. A module that another selected module depends on cannot be disabled. |
| `version` | Overrides the pinned Helm chart version. Versions other than the pinned one are not tested. |
| `values` | Helm values merged over the values hangar renders. Maps are merged key by key; lists and scalars replace hangar's value. Turning off a component that has an endpoint (for example `alertmanager: {enabled: false}` for `kube-prometheus-stack`) also removes its URL; the [catalog reference](reference/catalog.md) marks such endpoints. |

Settings for a module that the lab does not include are ignored with a
warning.

### `spec.git`

Where Argo CD (the `gitops` profile) reads the lab's repositories from.

| Field | Default | Description |
|---|---|---|
| `provider` | `gitea` | `gitea` runs a Git server inside the lab. `github` reads from github.com or GitHub Enterprise Server instead, and Gitea is not installed (unless `spec.modules.gitea.enabled` is `true`). |
| `url` | `https://github.com` | With `github`: the host's web URL, such as `https://github.example.com` for GitHub Enterprise Server. |
| `repos` | none | With `github`: repositories that `hangar up` registers in Argo CD with the host's token, as `owner/name` or HTTPS URLs on the host. At most 50. |

The token comes from `hangar git login` (or `--env VAR`), or from your
GitHub CLI login; it never appears in the blueprint, so the file is safe to
commit. Repositories you remove from `repos` are unregistered at the next
`hangar up`, and `hangar plan` lists both as `register` and `unregister`
actions. See [GitOps](guides/gitops.md#github-instead-of-gitea).

### `spec.budget`

Your own limit on what the lab's modules may request, which keeps a
laptop-friendly lab from growing by accident: `hangar up` refuses to install
modules whose memory requests add up to more than `budget.memory` (for
example `12Gi`). `budget.cpus` is accepted for the future but not enforced,
since all nodes share the container engine's CPUs and CPU overcommit is
harmless.

Independently of the budget, `hangar up` checks that the modules' memory
estimates fit into the container engine. `hangar up --force` skips both
checks.

## Workflow

```sh
hangar plan                       # what would change
hangar plan --detailed-exitcode   # exit code 4 when there are changes (CI)
hangar up                         # apply
hangar up -f other.yaml           # use another blueprint file
```

Removing a profile or module from the blueprint uninstalls it on the next
`hangar up`.

More blueprints to copy are in [examples/blueprints](examples/README.md#lab-blueprints).
