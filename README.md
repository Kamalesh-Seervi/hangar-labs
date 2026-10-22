# hangar

**A flight simulator for DevOps.** `hangar up` turns your laptop into a
production-style platform: an OpenShift-like Kubernetes lab with GitOps,
observability and trusted HTTPS on every endpoint. Its AIOps engine detects
problems, and an AI agent finds their root cause, cites its evidence and
proposes fixes that you approve. It's built to practice the day job safely:
OpenShift, Kubernetes, GitOps, Grafana, GCP and IaC.

One CGO-free Go binary. Everything is declared in YAML, and runs on Docker or
Podman.

> **Status: v0.2 (pre-alpha).** The lab engine, catalog, dashboard, background
> service, AIOps engine, AI agent and MCP server work today; drills and
> capsules are on the [roadmap](docs/roadmap.md). Commands and file formats may
> change until v1.0.

**Documentation:** [getting started](docs/getting-started.md), a guide for
every profile, AIOps and MCP, troubleshooting and references, all indexed in
[docs/](docs/README.md), plus tested [examples](docs/examples/README.md) to
copy.

```text
$ hangar up
✓ Lab dev is ready (2m41s).

Endpoints
  Argo CD        https://argocd.hangar.localhost:8443   (login: hangar creds argocd)
  Grafana        https://grafana.hangar.localhost:8443  (login: hangar creds grafana)
  podinfo        https://podinfo.hangar.localhost:8443
```

## What you get

| | |
|---|---|
| 🛫 **Declarative labs** | A `hangar.yaml` blueprint is reconciled like a Kubernetes controller: `plan` shows the diff, `up` converges, and failed modules are repaired on the next run. |
| 🧭 **OpenShift-like platform on kind** | Gateway API routing (the OpenShift Router role) on `*.hangar.localhost`, cert-manager, metrics-server and multi-node clusters. Every module lists its OpenShift and GCP equivalent. |
| 🎩 **OpenShift's rules, locally** | Security context constraints (restricted-v2, anyuid) emulated with native admission policies: pods run as an arbitrary UID with root group, and images that need root fail exactly as they would on OpenShift. Tekton stands in for OpenShift Pipelines. |
| 🔐 **Real TLS, safely** | A local CA that is **name-constrained** to lab domains (`localhost`, `test`, `internal`, `home.arpa`…), so trusting it with `hangar trust` can never let it impersonate real sites. |
| 📦 **Curated catalog** | Argo CD, Argo Rollouts, Gitea, kube-prometheus-stack, Loki, Tempo and the OpenTelemetry Collector, pinned and pre-wired. Credentials come from `hangar creds`. |
| 🐙 **Your GitHub, or Gitea in the lab** | Argo CD syncs from a Gitea server inside the lab (offline, safe to break), or straight from your repositories on github.com or GitHub Enterprise Server: `spec.git.provider: github` skips Gitea and registers the repositories with a token from the keychain or your `gh` login. |
| ⚡ **Fast, offline-friendly pulls** | Pull-through registry caches for Docker Hub, GHCR, Quay and registry.k8s.io survive lab rebuilds, plus a local registry at `localhost:5001` for your own images. |
| 🏢 **Works behind corporate proxies** | It detects when a proxy is slower than the direct route (common with VPNs) and bypasses it for image pulls. It also isolates broken credential helpers and keeps cluster traffic off the proxy. |
| 🖥️ **Dashboard** | Mission control for everything the CLI does: a lab wizard with live capacity estimates, a dependency graph, YAML editors with live validation and backups, problems, investigations, approvals, chat with the agent, Cloud Run, GCP and IaC, AI providers (with model picking), notifications, attached clusters, MCP servers and client configs, jobs, a console that runs any `hangar` command, and the background service. A ⌘K palette finds any page, lab, problem or CLI command. Dark by default, live over SSE, keyboard- and screen-reader-friendly, loopback-only with single-use sign-in links and a strict CSP. |
| 🔁 **Background service** | `hangar daemon install` runs the dashboard and jobs under launchd (macOS) or systemd (Linux), and scans labs for problems every minute, notifying Slack, Teams, Google Chat, Discord, webhooks or the desktop. |
| 🚨 **AIOps without AI** | Deterministic rules catch crash loops (with exit-code meaning), OOM kills, image pull failures, unschedulable pods, Services without endpoints, failing routes, certificates, Argo CD apps and nodes. Findings about one workload become one problem that resolves on its own. |
| 📈 **Anomalies, forecasts and log diffs** | Each workload's error rate, p95 latency, traffic, CPU, throttling and memory are judged against its own history (median/MAD and EWMA baselines must both agree, so spikes and slow drifts stay quiet). Steady memory growth is projected to the limit: *"reaches its 256 MiB limit in about 18m"*, before the OOM kill. During a rollout, logs of the old and new revision are mined into templates (Drain), and errors that only the new revision logs become a finding. |
| 🧠 **AI root-cause analysis** | `hangar investigate` runs an agent with read-only tools (describe, logs, log patterns, events, recent changes with image/env diffs, the GitHub commits and pull requests behind Argo CD deploys, topology, PromQL, LogQL, runbooks). Every claim in its report cites the tool calls behind it, and hangar lowers the confidence of claims that don't. |
| ✅ **Fixes you approve** | In labs the agent proposes rollbacks, patches, scaling and restarts with a diff and a rollback plan, or, for objects Argo CD manages, a pull request to the GitOps repository; nothing changes until you `hangar approve` it (or click Approve). Everything is audited. |
| 🔒 **Safe on real clusters** | `hangar attach` adds an existing cluster strictly read-only (enforced in the HTTP transport), with a data policy that decides which models may see its data. Secret values are never read, and all tool output is redacted. |
| 🔌 **MCP server and any LLM** | `hangar mcp` serves the same tools to VS Code Copilot, Claude, Cursor or the Copilot CLI. Investigations run on GitHub Copilot (your Copilot sign-in), Claude, Gemini (API key or Vertex AI with your gcloud credentials), Ollama, OpenAI or any OpenAI-compatible endpoint such as LiteLLM. |

## Install

```sh
brew install Kamalesh-Seervi/tap/hangar   # from the first release
# or, from source (Go 1.26+):
go install github.com/Kamalesh-Seervi/hangar-labs/cmd/hangar@latest
```

Requirements:
- macOS or Linux (amd64/arm64).
- Docker (Docker Desktop, colima, OrbStack) or Podman.
- About 4 GiB of free memory for the base lab; 8+ GiB with observability.

## Quick start

```sh
hangar doctor        # check the container engine, memory, ports and network
hangar init          # write hangar.yaml (choose profiles interactively)
hangar plan          # preview changes; --detailed-exitcode exits 4 if any
hangar up            # create or converge the lab
hangar trust         # once: trust the lab CA in your OS (and browsers)
hangar ui            # open the dashboard
hangar open grafana  # open an endpoint; hangar creds grafana prints its login
```

Day two:

```sh
hangar status        # cluster, modules and endpoints
hangar down          # stop the cluster and keep its state (hangar resume restarts it)
hangar destroy       # delete the cluster and the lab record
```

## Blueprint

```yaml
# hangar.yaml
apiVersion: hangar/v1alpha1
kind: Lab
metadata:
  name: dev
spec:
  provider: kind
  domain: hangar.localhost
  nodes: { controlPlanes: 1, workers: 1 }
  profiles: [gitops, observability]
  git:
    provider: github                     # Argo CD reads GitHub; Gitea is not installed
    repos: [acme/platform-config]        # token from 'hangar git login' or your gh login
  modules:
    podinfo:
      values: { replicaCount: 2 }        # Helm values, merged over hangar's defaults
```

The JSON schema at [`schema/v1alpha1/lab.json`](schema/v1alpha1/lab.json)
gives you completion and validation in VS Code (YAML extension).

## Catalog

| Profile | Module | OpenShift equivalent | GCP equivalent |
|---|---|---|---|
| base (always) | gateway, envoy-gateway | OpenShift Router, Routes / Gateway API | External Application Load Balancer, GKE Gateway |
| | cert-manager | cert-manager Operator for Red Hat OpenShift | Certificate Manager |
| | metrics-server | OpenShift Monitoring (resource metrics) | GKE system metrics |
| | podinfo | demo application | demo application |
| gitops | argocd | Red Hat OpenShift GitOps | Config Sync |
| | argo-rollouts | Argo Rollouts (OpenShift GitOps) | Cloud Deploy canary |
| | gitea | GitHub / GitLab (external) | Secure Source Manager |
| observability | kube-prometheus-stack | OpenShift Monitoring | Managed Service for Prometheus |
| | loki | OpenShift Logging (LokiStack) | Cloud Logging |
| | tempo | OpenShift distributed tracing (Tempo) | Cloud Trace |
| | opentelemetry-collector | Red Hat build of OpenTelemetry | Google-Built OpenTelemetry Collector |
| gcp | knative-serving | OpenShift Serverless | Cloud Run |
| | gcp-emulators | — | Pub/Sub, Firestore, Spanner, Cloud Storage and BigQuery |
| data | cloudnative-pg, postgres | Crunchy / EDB Postgres operators (OperatorHub) | Cloud SQL for PostgreSQL |
| | valkey | Redis (OperatorHub) | Memorystore for Valkey |
| | pgweb | pgAdmin | Cloud SQL Studio |
| iac | crossplane | Crossplane (OperatorHub) | Config Connector |
| | crossplane-config | — | Config Connector context |
| ocp-like | tekton | OpenShift Pipelines | Cloud Build |
| | openshift-scc | Security context constraints (restricted-v2, anyuid) | GKE Policy Controller |
| security | openbao | HashiCorp Vault (certified operator) | Secret Manager |
| | external-secrets | External Secrets Operator for Red Hat OpenShift | Secret Manager add-on for GKE |
| | trivy-operator | Red Hat Advanced Cluster Security | Artifact Analysis, GKE security posture |

`hangar module list` and `hangar profile list` show versions and resource
requests. Modules are plain YAML (a pinned Helm chart, values and manifests),
so you can add one without writing Go; see [CONTRIBUTING.md](CONTRIBUTING.md).

## Cloud Run and GCP emulators

The `gcp` profile adds Knative Serving, the API Cloud Run implements, and
emulators for Pub/Sub, Firestore, Spanner, Cloud Storage and BigQuery.

```sh
hangar cloudrun deploy hello --image gcr.io/knative-samples/helloworld-go --env TARGET=lab
curl -k "$(hangar cloudrun url hello)"          # https://hello-cloudrun.hangar.localhost:8443

# Run an existing Cloud Run service in the lab:
gcloud run services describe orders --region us-central1 --format export > orders.yaml
hangar cloudrun deploy -f orders.yaml --image localhost:5001/orders:dev
```

A Cloud Run export deploys as is. Settings that only exist on GCP (Cloud
SQL, VPC access, Google service accounts, Secret Manager, pinned revisions)
are removed, and each one gets a note naming the local equivalent. Services
scale to zero when idle and get URLs under the lab's wildcard certificate.
Images in the lab registry (`localhost:5001`) deploy without a digest lookup.

```sh
hangar gcp forward                    # forward the emulators to this machine
eval "$(hangar gcp env --local)"      # PUBSUB_EMULATOR_HOST=localhost:8085, …
hangar gcp env                        # the in-cluster addresses for workloads
```

Cloud Storage, Pub/Sub and BigQuery also answer over HTTPS through the
gateway, for example `https://storage.hangar.localhost:8443`.

## Infrastructure as code

The `iac` profile installs Crossplane with provider-kubernetes and
provider-helm, already allowed to manage the lab, and a demo `Object` that
proves the chain works (`kubectl get objects`).

For OpenTofu or Terraform, `hangar iac init` writes a project wired to the lab:

```sh
hangar iac init platform && cd platform   # uses tofu if installed, else terraform
tofu init && tofu apply                   # namespace, ConfigMap, Helm release and an HTTPRoute
curl -k https://platform.hangar.localhost:8443
```

State is stored in the lab (the `kubernetes` backend, Secret
`tfstate-default-<name>`), so there are no cloud credentials or local state
files to manage. Existing files are never overwritten without `--force`.

`hangar iac plan` summarizes any OpenTofu or Terraform project: what a plan
would change and what was changed outside the tool. It names attributes but
never prints their values, so the output is safe to paste into a ticket.

```sh
hangar iac plan platform
# Plan: 0 to add, 1 to change, 0 to destroy (tofu 1.10.6)
#   ~  kubernetes_config_map_v1.settings  data
hangar iac plan platform --refresh-only --exit-code   # exit 4 on drift, for CI
```

## OpenShift-like projects

The `ocp-like` profile brings OpenShift's developer-facing rules to the lab.
Label a namespace and its pods are admitted the way OpenShift's default
restricted-v2 security context constraint admits them:

```sh
kubectl create namespace shop
kubectl label namespace shop hangar.dev/scc=restricted-v2

kubectl -n shop create deployment web --image=nginx
kubectl -n shop logs deploy/web
# mkdir() "/var/cache/nginx/client_temp" failed (13: Permission denied)
```

Pods get a UID from the namespace's `openshift.io/sa.scc.uid-range` (default
1000680000), root group, RuntimeDefault seccomp, no privilege escalation and
no capabilities. Root and other UIDs outside the range, privileged
containers, host namespaces, host ports and hostPath volumes are rejected
with OpenShift's message:

```text
unable to validate against any security context constraint: provider "restricted-v2":
spec.securityContext.runAsUser: Invalid value: 0: must be in the ranges: [1000680000, 1000689999]
```

| OpenShift | hangar |
|---|---|
| `oc adm policy add-scc-to-user anyuid -z builder` | `kubectl annotate namespace shop hangar.dev/scc-anyuid=builder` |
| A project whose workloads all run as anyuid | `kubectl label namespace shop hangar.dev/scc=anyuid --overwrite` |

The emulation is a MutatingAdmissionPolicy and a ValidatingAdmissionPolicy
(Kubernetes 1.36+): CEL evaluated by the API server, with no webhook or
controller to run. `hangar problems` reports workloads whose pods are
rejected, with the reason and how to fix it. The `scc-demo` namespace is
ready to try.

The lab routes with the Gateway API (which recent OpenShift releases also
support) in the OpenShift Router's role. A Route translates field by field:

| Route | HTTPRoute |
|---|---|
| `spec.host: shop.apps.example.com` | `hostnames: [shop.hangar.localhost]`, with `parentRefs: [{name: hangar, namespace: hangar-system}]` |
| `spec.path: /api` | `rules[].matches: [{path: {type: PathPrefix, value: /api}}]` |
| `spec.to` and `spec.alternateBackends` with weights | `rules[].backendRefs` with `weight` (a canary split) |
| `spec.port.targetPort` (a pod port) | `backendRefs[].port`, the Service port in front of it |
| `tls.termination: edge` | Nothing to do: the gateway terminates TLS with the lab's wildcard certificate |
| `tls.insecureEdgeTerminationPolicy: Redirect` | A rule on the `http` listener with a `RequestRedirect` filter to `https` |
| `tls.termination: passthrough` or `reencrypt` | A TLSRoute, or a BackendTLSPolicy for re-encryption |
| `haproxy.router.openshift.io/timeout: 30s` | `rules[].timeouts.request: 30s` |
| `haproxy.router.openshift.io/rewrite-target: /` | A `URLRewrite` filter with `ReplacePrefixMatch` |

Tekton plays OpenShift Pipelines, with the Dashboard at
`https://tekton.hangar.localhost:8443`. The `pipelines-demo` project is
restricted the same way, and its `hello` Pipeline prints the UID it runs as:

```sh
kubectl create -f - <<'YAML'
apiVersion: tekton.dev/v1
kind: PipelineRun
metadata: {generateName: hello-, namespace: pipelines-demo}
spec: {pipelineRef: {name: hello}}
YAML
# Running as: uid=1000690000 gid=0(root) groups=0(root),1000690000
```

## Secrets and scanning

The `security` profile runs OpenBao (the open-source fork of Vault) with the
External Secrets Operator wired to it, the way a platform team would set
them up:

```sh
hangar creds openbao        # the UI at https://bao.hangar.localhost:8443/ui/, method userpass, user admin

export BAO_ADDR=https://bao.hangar.localhost:8443 BAO_SKIP_VERIFY=true
bao login -method=userpass username=admin
bao kv put secret/shop/db password=s3cret
```

```yaml
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata: {name: db, namespace: shop}
spec:
  secretStoreRef: {kind: ClusterSecretStore, name: openbao}
  target: {name: db}
  dataFrom: [{extract: {key: shop/db}}]
```

OpenBao configures itself on first start (KV v2 at `secret/`, Kubernetes
auth for the operator, the admin login) and unseals itself after every
restart with a key derived for the lab, so it is never sealed when you need
it. Its data survives `hangar down` and `hangar resume`.

The Trivy Operator scans every workload in the background and keeps the
results in the cluster:

```sh
kubectl get vulnerabilityreports -A      # CVEs per image, with fixed versions
kubectl get configauditreports -A        # misconfigurations, such as missing limits
kubectl get exposedsecretreports -A      # secrets baked into images
```

## Dashboard and background service

```sh
hangar ui                 # serve in this terminal (Ctrl-C stops it), or attach to the service
hangar daemon install     # run it at login (launchd / systemd --user)
hangar daemon status      # service, server and log location
hangar daemon logs -f
```

The dashboard does everything the CLI does: each command has a page (see the
[dashboard guide](docs/guides/dashboard.md) and the
[command-to-page map](docs/reference/dashboard.md)), and its console runs any
`hangar` command. It listens on `127.0.0.1:4264` only. It rejects foreign `Host`
headers (DNS rebinding) and cross-origin writes, and needs a sign-in link from
`hangar ui`. Browsers are opened with single-use links, so the long-lived
token never appears in process listings or browser history.

## AIOps

```sh
hangar problems                      # scan the lab (rules only, no AI needed)
hangar ai add copilot --type copilot --model gpt-5-mini   # or: anthropic, gemini, ollama, openai-compatible
hangar ai test                       # check the provider and its tool calling
hangar investigate wtwngtyg          # AI root cause for a problem (ID from 'hangar problems')
hangar approve v0c4bb49              # review the proposed fix's diff, then apply it
hangar ask "why is podinfo slow?"    # free-form questions, answered with tools
```

An investigation (abridged) against a lab whose `web` Deployment was broken
by a bad rollout:

```text
Investigating with copilot (gpt-5-mini)…
  → recent_changes minutes=120 namespace=shop
  → describe kind=Pod name=web-666ff49568-w5zhl namespace=shop
  → logs namespace=shop pod=web-666ff49568-w5zhl previous=true
  → rollout_undo name=web namespace=shop
    ⚑ change proposed; it waits for your approval

Root cause (confidence: high)
  Revision 4 of Deployment shop/web replaced the container command with one
  that exits when DATABASE_URL is missing, so the pod crash-loops and the
  Service has no ready endpoints.
```

The dashboard has the same flow: **Problems** → **Investigate** (live tool
calls over SSE) → report → **Approvals**. Reports export as Markdown
postmortems with `--export`.

### Detection without AI

Every scan runs three kinds of deterministic detection; their findings about
one workload become one problem, titled by the most specific cause:

- **Rules** read cluster state: crash loops, OOM kills, pull failures,
  pending pods, pods rejected at admission (security context constraints,
  Pod Security, quotas), unready workloads, routes, certificates, Argo CD
  and nodes.
- **Anomalies** come from the lab's Prometheus (the observability profile):
  per-workload error rate, p95 latency, request rate, CPU, CPU throttling and
  memory over the last two hours. A change counts only when a robust baseline
  (median and MAD) and an exponentially weighted one both find the last five
  minutes far off, by an absolute and a relative margin. One spike or a slow
  drift is not an anomaly. A fitted memory trend is projected to the pods'
  limit, so a leak is reported with the time left before the OOM kill.
- **Log diffs** run while a Deployment is mid-rollout. Logs of the old and
  new revision's pods, including crashed instances, are mined into templates
  with [Drain](https://jiemingzhu.github.io/pub/pjhe_icws2017.pdf). Error
  templates that only the new revision logs become a finding, before the
  rollout gives up.

```text
⚠ warning  Memory of Deployment shop/web grows 2 MiB/min and reaches its 256 MiB limit in about 18m
           recent: ▁▁▁▂▂▂▃▃▃▄▄▄▅▅▅▆▆▆▇▇▇█ (160 MiB – 220 MiB)
⚠ warning  New error log pattern in Deployment shop/web since rev 7:
           "error query failed error=dial tcp <*>: connect: connection refused" (×42)
```

The agent's `log_patterns` tool uses the same miner, which turns thousands of
log lines into a few dozen templates. Patterns new in the latest revision are
marked.

| Provider type | Uses | Data leaves this machine |
|---|---|---|
| `copilot` | GitHub Copilot through the Copilot CLI and your Copilot sign-in. Copilot runs the agent loop with hangar's tools only; its shell and file tools are disabled. | yes |
| `anthropic` | Claude on Anthropic's API (or a compatible gateway via `--base-url`). The tools, system prompt and conversation are marked for prompt caching, so each step of an investigation re-reads the shared prefix at a tenth of the price. | yes |
| `gemini` | Gemini on the Gemini API with an API key, or on Vertex AI with `--vertex-project`/`--vertex-location` and your `gcloud auth application-default login` credentials (no key) | yes |
| `ollama` | Local models through the Ollama app | no |
| `openai-compatible` | OpenAI, LiteLLM (including its GitHub Copilot models), GitHub Models, vLLM, LM Studio | treated as yes: a local gateway such as LiteLLM may forward to cloud models |

```sh
hangar ai add claude --type anthropic --model claude-sonnet-4-5 --key-ref env:ANTHROPIC_API_KEY
hangar ai add vertex --type gemini --model gemini-2.5-flash --vertex-project my-project --vertex-location us-central1
hangar ai models vertex              # list the models the endpoint offers
```

API keys live in the OS keychain (`hangar ai login NAME`) or come from
environment variables (`--key-ref env:VAR`); they are never written to the
config file.

### Notifications

```sh
hangar notify add team --type slack --min-severity critical   # or teams, googlechat, discord, webhook
hangar notify login team             # paste the webhook URL; it goes to the OS keychain
hangar notify add laptop --type desktop --events opened,approval
hangar notify test
```

Channels hear about problems that open, escalate (warning to critical) or
resolve, finished root-cause analyses and fixes waiting for approval. Each
message links to the dashboard and gives the next command (`hangar
investigate 7x2k9q1m`). Filter a channel with `--events`, `--min-severity`
and `--targets`. A burst of problems from one target becomes one digest, and
a failing channel never holds up a scan.

### Real clusters

```sh
hangar attach prod --context my-openshift --data-policy redacted-cloud
hangar problems --target prod
hangar ask --target prod "which pods restarted in the last hour?"
```

Attached clusters are read-only: writes, `exec`, `attach`, port-forward and
kubelet proxying are refused in hangar's HTTP transport, and the agent gets
no change tools. The data policy decides which providers may see the data:
`local-only` (the default; Ollama only), `redacted-cloud` (cloud models, with
emails and IP addresses pseudonymized on top of secret redaction) or `cloud`.

### MCP

```sh
hangar mcp config --client vscode --write   # also: claude, cursor, copilot
```

Clients get hangar's tools, the current problems and the runbooks as
resources, and an `investigate_problem` prompt. They follow the agent's rules:
redacted and audited output, read-only attached clusters, and lab changes
that wait for `hangar approve`.

The other way round, hangar's agent can use the tools of external MCP
servers, such as GitHub's:

```sh
hangar mcp server add github --command github-mcp-server --arg stdio
hangar mcp server login github --env GITHUB_PERSONAL_ACCESS_TOKEN
hangar mcp server test github
```

Their read-only tools run directly; every other tool waits for
`hangar approve`. See [External MCP servers](docs/guides/mcp.md#external-mcp-servers).

## Corporate networks

hangar is built to work on a corporate laptop:

- **Egress**: hangar picks automatically between a proxy and direct access.
  When `HTTPS_PROXY` is set and direct access also works, image caches go
  direct; on one corporate network that made pulls 50× faster. Force a mode
  with `HANGAR_EGRESS=proxy` or `direct`. `hangar doctor` reports the choice.
- **Proxies inside the cluster**: hangar registries and cluster-internal names
  are added to `NO_PROXY` for the nodes.
- **Podman credential helpers**: a broken `credHelpers` entry in
  `~/.docker/config.json` (say, gcloud without a login) no longer breaks
  image pulls.
- **VPNs**: VPN clients such as GlobalProtect can break colima/lima SSH. If
  `hangar doctor` can't reach Docker, try Podman or Docker Desktop.

## Configuration

| Setting | Default |
|---|---|
| State and config (or everything under `HANGAR_HOME`) | `$XDG_CONFIG_HOME/hangar`, `$XDG_STATE_HOME/hangar`, `$XDG_CACHE_HOME/hangar` |
| Global config | `config.yaml` in the config directory (`hangar config paths`) |
| `HANGAR_LAB` | lab to operate on when several exist |
| `HANGAR_LOG_LEVEL`, `HANGAR_LOG_FORMAT` | `warn`, `text` (`-v` debug, `-vv` trace) |
| `HANGAR_UI_ADDRESS` | `127.0.0.1:4264` |
| `HANGAR_EGRESS` | `auto` (or `direct`, `proxy`) |

Exit codes:

| Code | Meaning |
|---|---|
| 0 | success |
| 1 | error |
| 2 | usage error |
| 3 | precondition failed (try `hangar doctor`) |
| 4 | changes detected (`plan --detailed-exitcode`) |
| 130 | interrupted |

## How it works

```mermaid
flowchart LR
  CLI[hangar CLI] --> Engine
  UI[Dashboard<br/>templ + htmx + SSE] --> Jobs
  CLI --> Jobs[Job runner]
  Jobs --> Engine[Lab engine<br/>plan · DAG apply · repair]
  Engine --> Provider[kind provider]
  Engine --> Registry[Registry caches]
  Engine --> Helm[Helm SDK]
  Engine --> Kube[Server-side apply<br/>+ kstatus waits]
  Engine --> PKI[Name-constrained CA]
  Jobs --> DB[(SQLite WAL<br/>jobs · labs · problems<br/>analyses · approvals · audit)]
  Catalog[Embedded YAML catalog] --> Engine
  Scan[Snapshot + rules] --> Problems[Problem engine]
  Signals[Prometheus · pod logs<br/>MAD/EWMA · trend · Drain] --> Problems
  Problems --> Agent[AI agent<br/>tools · budgets · citations]
  MCP[MCP server] --> Tools
  Agent --> Tools[Tool registry<br/>redaction · audit · approvals]
  Tools --> Kube
  Agent --> LLM[Copilot · Claude · Gemini/Vertex ·<br/>Ollama · OpenAI-compatible]
```

- **Engine.** It hashes each module's rendered configuration, then installs
  modules in dependency order, in parallel levels. Unchanged modules are
  skipped; failed ones are repaired, including Helm's stuck pending releases.
- **Jobs.** Long operations run as jobs with persistent event logs. The CLI
  and the dashboard follow the same job, across processes.
- **State.** SQLite stores lab records and job history, never secrets.
  Passwords are derived from a per-lab seed, so re-applying a module keeps
  the same passwords.
- **AIOps.** A scan lists the cluster from the API server's watch cache,
  runs the rules, judges metrics from Prometheus (through the API server's
  service proxy, so it works on read-only clusters) and mines the logs of
  rollouts in progress. It groups findings by the workload they belong to,
  so a crash-looping Deployment and its endpoint-less Service are one problem.
  The agent's tools run through one registry shared with the MCP server:
  output is redacted, framed as untrusted data (prompt-injection defense),
  truncated and audited; repeated calls are answered from the first result;
  and change tools file proposals instead of acting.

## Roadmap

| Release | Scope |
|---|---|
| **v0.1** | ✅ The lab: declarative blueprints, the kind provider, registry caches, a local CA, core, GitOps and observability profiles, the dashboard and the background service |
| **v0.2** | ✅ AIOps and AI: detection rules and a problem engine, metric anomalies and memory-leak forecasts, rollout log diffs (Drain), a root-cause agent with cited evidence and approval-gated fixes, read-only attached clusters with data policies, the MCP server, providers for GitHub Copilot, Anthropic, Gemini (API and Vertex AI), Ollama and OpenAI-compatible APIs, and notifications |
| v0.3 | The flight simulator: drills with an AI coach, model benchmarks (DevOpsBench), an OpenShift Local (CRC) provider, backups and snapshots, Kafka, and `hangar cloudrun promote`. Done early: the gcp, data, iac, ocp-like and security profiles |
| v0.4 | Incident capsules (record, share, replay) and unified Git ↔ cluster ↔ IaC drift |

Details, later ideas and what is out of scope: [docs/roadmap.md](docs/roadmap.md).

## Development

```sh
make help             # list targets
make build            # bin/hangar
make test             # unit tests (race detector, shuffled)
make lint             # golangci-lint v2
make generate         # regenerate templ views, the JSON schema and the CLI, catalog and dashboard docs
make check-generated  # fail if generated files are stale
make e2e              # real kind cluster (needs Docker or Podman)
```

See [CONTRIBUTING.md](CONTRIBUTING.md) and [SECURITY.md](SECURITY.md).

## License

[Apache-2.0](LICENSE)
