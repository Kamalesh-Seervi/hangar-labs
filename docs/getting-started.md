# Getting started

This guide takes you from nothing to a running lab with trusted HTTPS
endpoints, then through the commands you use every day.

## 1. Requirements

| | |
|---|---|
| OS | macOS or Linux, amd64 or arm64 (Windows works through WSL2) |
| Container engine | Docker (Docker Desktop, colima, OrbStack) or Podman |
| Memory for the engine | about 4 GiB for the base lab, 8+ GiB with `observability`, 16+ GiB for every profile at once |
| Optional tools | `kubectl`, OpenTofu or Terraform, `oc`, `gcloud`, Ollama, the GitHub Copilot CLI |

With Podman, use a rootful machine with enough memory:

```sh
podman machine init --cpus 6 --memory 16384 --rootful
podman machine start
```

## 2. Install

```sh
brew install Kamalesh-Seervi/tap/hangar          # from the first release
# or from source, with Go 1.26+:
go install github.com/Kamalesh-Seervi/hangar-labs/cmd/hangar@latest
```

Shell completion comes with the Homebrew package. Otherwise generate it with
`hangar completion zsh|bash|fish`.

## 3. Check your machine

```sh
hangar doctor
```

```text
✓ Container engine      podman 5.5.0 via podman-machine (context podman-machine-default)
  ✓ Engine resources      10 CPUs, 21.8 GiB memory
  ✓ cgroup version        cgroup v2
  ✓ Dashboard port        127.0.0.1:4264 is free
  ✓ Lab DNS               *.hangar.localhost resolves to loopback
  ✓ HTTP proxy            proxy proxy.example.com:83 is reachable, and direct internet access works,
                          bypassing the proxy: image caches go direct (faster)
  ✓ Free disk space       332.7 GiB available
  ✓ kubectl               /opt/homebrew/bin/kubectl
  ✓ OpenTofu / Terraform  /opt/homebrew/bin/terraform
  · Ollama                not installed (optional: private, local AI models)
                          ↳ brew install ollama

✓ Ready to create labs.
```

Every failed check comes with the fix (`↳`). Optional tools only unlock extra
features. If the container engine check fails behind a VPN, read
[Corporate networks](guides/corporate-networks.md).

## 4. Create a lab

```sh
mkdir -p ~/labs/dev && cd ~/labs/dev
hangar init --profiles gitops,observability    # writes hangar.yaml
hangar plan                                    # what 'up' would do
hangar up                                      # create the cluster and install modules
```

`hangar init` without flags asks which profiles to install. The blueprint it
writes is plain YAML that you keep in Git:

```yaml
apiVersion: hangar/v1alpha1
kind: Lab
metadata:
  name: dev
spec:
  provider: kind
  domain: hangar.localhost
  nodes: {controlPlanes: 1, workers: 1}
  profiles: [gitops, observability]
```

`hangar up` prints progress and finishes with the lab's endpoints:

```text
✓ Lab dev is ready (4m12s).

Endpoints
  Argo Rollouts  https://rollouts.hangar.localhost:8443
  Argo CD        https://argocd.hangar.localhost:8443   (login: hangar creds argocd)
  Gitea          https://gitea.hangar.localhost:8443    (login: hangar creds gitea)
  Grafana        https://grafana.hangar.localhost:8443  (login: hangar creds grafana)
  Prometheus     https://prometheus.hangar.localhost:8443
  podinfo        https://podinfo.hangar.localhost:8443

kubectl: export KUBECONFIG=/Users/you/.local/state/hangar/labs/dev/kubeconfig
```

Run `hangar up` again whenever you change `hangar.yaml`. Unchanged modules are
skipped and failed ones are repaired. See the [blueprint
reference](blueprint.md) for every option and [Concepts](concepts.md) for
what happens during `up`.

## 5. Trust the lab's certificates (once)

```sh
hangar trust
```

This adds hangar's certificate authority to your OS trust store; on macOS
you confirm it in a dialog. The CA is **name-constrained**: it can only sign
certificates for development domains (`localhost`, `test`, `internal`,
`home.arpa`, `sslip.io`, `nip.io`) and loopback addresses, so trusting it can
never let anyone impersonate a real website.

## 6. Open things

```sh
hangar open grafana          # opens the endpoint in your browser
hangar creds grafana         # prints the URL, user name and password
hangar ui                    # the hangar dashboard
export KUBECONFIG=$(hangar status -o json | jq -r .lab.kubeconfig)
kubectl get pods -A
```

Passwords are derived from a per-lab secret, so they stay the same when you
re-run `up` and differ between labs. They are never stored in files.

## 7. Push your own images

Every lab has a local registry at `localhost:5001`. Images pushed there are
pulled by the cluster without a registry login:

```sh
docker build -t localhost:5001/shop:dev .
docker push localhost:5001/shop:dev                         # Podman: podman push --tls-verify=false ...
kubectl create deployment shop --image=localhost:5001/shop:dev
```

## 8. Day two

| Task | Command |
|---|---|
| See the lab's cluster, modules and endpoints | `hangar status` |
| List your labs | `hangar ls` |
| Work on another lab | `hangar --lab other status` or `export HANGAR_LAB=other` |
| Preview changes, for CI | `hangar plan --detailed-exitcode` (exit code 4 when there are changes) |
| Stop the cluster and free CPU and memory (data is kept) | `hangar down` |
| Start it again | `hangar resume` |
| Delete the cluster and its data | `hangar destroy` |
| Find problems | `hangar problems` |
| Follow long operations | `hangar jobs list`, `hangar jobs logs ID -f` |

## Next steps

- Explore what each profile gives you in the [guides](README.md#use-the-platform).
- Turn on the AI agent: [AI providers](guides/ai-providers.md), then [AIOps](guides/aiops.md).
- Copy a ready-made blueprint from the [examples](examples/README.md).
