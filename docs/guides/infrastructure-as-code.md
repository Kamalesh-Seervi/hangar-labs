# Infrastructure as code: Crossplane, OpenTofu and Terraform

The `iac` profile and the `hangar iac` commands let you practice
infrastructure as code against the lab, with real state and real drift, and
without cloud credentials.

```yaml
spec:
  profiles: [iac]
```

| Tool | In the lab |
|---|---|
| Crossplane | Crossplane 2 with provider-kubernetes and provider-helm, already allowed to manage the lab |
| OpenTofu / Terraform | `hangar iac init` writes a project whose state lives in the lab |
| Drift detection | `hangar iac plan` summarizes changes and drift, safe to share |

## Crossplane

The profile installs the providers and their cluster-wide `ClusterProviderConfig`
named `default`, and proves the chain works with a demo Object in namespace
`crossplane-demo`:

```sh
kubectl get providers.pkg.crossplane.io        # INSTALLED and HEALTHY True
kubectl -n crossplane-demo get objects.kubernetes.m.crossplane.io
```

Crossplane 2 managed resources are namespaced. Examples in
[examples/iac/crossplane](../examples/iac/crossplane):

| File | Shows |
|---|---|
| [object.yaml](../examples/iac/crossplane/object.yaml) | Any Kubernetes object managed by Crossplane, kept as declared |
| [helm-release.yaml](../examples/iac/crossplane/helm-release.yaml) | A Helm release managed by Crossplane |
| [platform-api/](../examples/iac/crossplane/platform-api) | A self-service API: an `AppEnvironment` resource that composes a quota, limits and settings |

### Build a platform API

The platform-api example is the pattern platform teams use to offer golden
paths. Teams ask for an environment; Crossplane creates what it consists of:

```sh
cd docs/examples/iac/crossplane/platform-api
kubectl apply -f functions.yaml               # composition functions, pulled from the Crossplane registry
kubectl get functions.pkg.crossplane.io       # wait for HEALTHY True
kubectl apply -f definition.yaml -f composition.yaml
kubectl create namespace team-b
kubectl -n team-b apply -f environment.yaml   # what a team writes
kubectl -n team-b get appenvironments         # SYNCED and READY True
kubectl -n team-b get resourcequota dev -o jsonpath='{.spec.hard}'
# {"requests.cpu":"2","requests.memory":"4Gi"}
```

`definition.yaml` declares the API (with validation and defaults),
`composition.yaml` renders resources from it with a Go template, and
`function-auto-ready` reports the environment ready once everything it
composed is. Change `size` to `large` and the quota follows.

## OpenTofu and Terraform

### Start a project

```sh
hangar iac init platform           # uses tofu if installed, else terraform (--tool to choose)
cd platform
tofu init && tofu apply
curl -k https://platform.hangar.localhost:8443
```

The generated project has:

| File | Contents |
|---|---|
| `versions.tf` | The `kubernetes` and `helm` providers, and the `kubernetes` backend: state in the Secret `tfstate-default-platform` in the lab |
| `providers.tf` | Both providers configured from the lab's kubeconfig |
| `variables.tf` | The lab's kubeconfig, name, domain and HTTPS port as defaults |
| `main.tf` | An example: a namespace, a ConfigMap, the podinfo Helm release and an HTTPRoute that publishes it |
| `.gitignore`, `README.md` | |

State in the lab means no cloud bucket and no local state file; `hangar
destroy` removes it with the lab. The project name (from the directory, or
`--name`) names the namespace and the state Secret. Existing files are never
overwritten without `--force`.

### Review plans and catch drift

`hangar iac plan` runs a plan and summarizes it. It shows which attributes
change, never their values, because plans can contain secrets:

```sh
hangar iac plan platform
```

```text
Plan: 4 to add, 0 to change, 0 to destroy (terraform 1.5.7)
  +  helm_release.podinfo
  +  kubernetes_config_map_v1.settings
  +  kubernetes_manifest.route
  +  kubernetes_namespace_v1.this
Outputs that change: url
```

After someone edits a managed resource by hand:

```sh
kubectl -n platform patch configmap settings --type merge -p '{"data":{"message":"edited by hand"}}'
hangar iac plan platform --refresh-only
```

```text
Changed outside terraform:
  ~  kubernetes_config_map_v1.settings  data, metadata
1 resource drifted; 'terraform apply -refresh-only' records the changes in the state.
```

| Flag | Effect |
|---|---|
| `--refresh-only` | Only compare the infrastructure with the state (drift) |
| `--exit-code` | Exit with code 4 when there are changes, for scripts and CI |
| `-o json` | Machine-readable summary: `changes`, `drift`, `outputs`, `summary` |
| `--lock-timeout` | How long to wait for the state lock (default 30s) |

Interrupting a plan with Ctrl-C lets the tool release its state lock before
it stops.

[examples/iac/drift-check.sh](../examples/iac/drift-check.sh) turns this into
a scheduled drift check for CI or cron:

```text
$ ./drift-check.sh platform
Drift in /home/me/platform:
  update	kubernetes_config_map_v1.settings	data, metadata
```

It works with any OpenTofu or Terraform project, not just ones made by
`hangar iac init`.

## Equivalents

| Production | In the lab |
|---|---|
| Config Connector (GCP), Crossplane providers for clouds | Crossplane with the Kubernetes and Helm providers |
| A Terraform state bucket (GCS, S3) | The `kubernetes` backend: a Secret in the lab |
| Terraform Cloud / Atlantis plan reviews | `hangar iac plan` with `--exit-code` |

## Coming later

On the [roadmap](../roadmap.md): an S3 backend on SeaweedFS with locking,
policy checks of plans (conftest, Trivy), Atlantis on Gitea, and drift
detection that ties Git, the cluster and IaC state together.
