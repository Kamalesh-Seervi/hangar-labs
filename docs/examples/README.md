# Examples

Files to copy and adapt. Each one starts with a comment that explains what it
does and how to run it, and each was tested on a real lab. Paths below are
relative to this directory.

```sh
git clone https://github.com/Kamalesh-Seervi/hangar-labs && cd hangar-labs/docs/examples
```

## Lab blueprints

Start a lab from one: `hangar plan -f blueprints/<file>`, then
`hangar up -f blueprints/<file>`. See the [blueprint reference](../blueprint.md).

| File | Lab | Profiles | Memory |
|---|---|---|---|
| [minimal.yaml](blueprints/minimal.yaml) | `minimal` | Base only: gateway, cert-manager, metrics-server, podinfo | About 2 GiB |
| [gitops-observability.yaml](blueprints/gitops-observability.yaml) | `dev` | `gitops`, `observability` | About 6 GiB |
| [openshift-developer.yaml](blueprints/openshift-developer.yaml) | `ocp` | `gitops`, `ocp-like`, `security` | About 5 GiB |
| [gcp-developer.yaml](blueprints/gcp-developer.yaml) | `gcp` | `gcp`, `data`, `iac` | About 5 GiB |
| [everything.yaml](blueprints/everything.yaml) | `everything` | Every profile | 16 GiB or more |

## Configuration

| File | What it shows |
|---|---|
| [config/config.yaml](config/config.yaml) | The global `~/.config/hangar/config.yaml`: AI providers, attached clusters with data policies, notifications, external MCP servers and GitHub hosts. Check it with `hangar config validate`. See [Configuration](../configuration.md). |

## GitOps ([guide](../guides/gitops.md))

| File | What it shows |
|---|---|
| [gitops/app/](gitops/app/) | A small app (Deployment, Service, HTTPRoute) to push to the lab's Gitea |
| [gitops/argocd-application.yaml](gitops/argocd-application.yaml) | An Argo CD Application that deploys that repository, with automated sync and self-heal |
| [gitops/rollout-canary.yaml](gitops/rollout-canary.yaml) | A canary release with Argo Rollouts: traffic steps and a manual pause |

## Observability ([guide](../guides/observability.md))

| File | What it shows |
|---|---|
| [observability/servicemonitor.yaml](observability/servicemonitor.yaml) | Scrape an app's `/metrics` with the lab's Prometheus |
| [observability/prometheusrule.yaml](observability/prometheusrule.yaml) | Alerting rules, evaluated by Prometheus and routed by Alertmanager |
| [observability/grafana-dashboard.yaml](observability/grafana-dashboard.yaml) | A Grafana dashboard as code, loaded from a labeled ConfigMap |
| [observability/telemetrygen.yaml](observability/telemetrygen.yaml) | Synthetic traces, metrics and logs through the OpenTelemetry Collector to Tempo, Prometheus and Loki |

## Cloud Run and GCP ([guide](../guides/cloud-run-and-gcp.md))

| File | What it shows |
|---|---|
| [cloudrun/service.yaml](cloudrun/service.yaml) | A Cloud Run service export, deployed unchanged to the lab with `hangar cloudrun deploy -f` |

## Databases ([guide](../guides/databases.md))

| File | What it shows |
|---|---|
| [data/psql-job.yaml](data/psql-job.yaml) | Connect a workload to PostgreSQL with the credentials CloudNativePG generates |
| [data/database.yaml](data/database.yaml) | A second database, managed declaratively |
| [data/ha-cluster.yaml](data/ha-cluster.yaml) | A three-instance PostgreSQL cluster to practice failover |
| [data/valkey-client.yaml](data/valkey-client.yaml) | Use Valkey (Redis-compatible) from a workload |

## Infrastructure as code ([guide](../guides/infrastructure-as-code.md))

| File | What it shows |
|---|---|
| [iac/drift-check.sh](iac/drift-check.sh) | A CI or cron drift check around `hangar iac plan --refresh-only --exit-code` |
| [iac/crossplane/object.yaml](iac/crossplane/object.yaml) | Kubernetes objects managed through Crossplane |
| [iac/crossplane/helm-release.yaml](iac/crossplane/helm-release.yaml) | A Helm release managed through Crossplane |
| [iac/crossplane/platform-api/](iac/crossplane/platform-api/) | A self-service platform API: an `AppEnvironment` composite resource that becomes a resource quota, a limit range and a ConfigMap in the team's namespace. Apply `functions.yaml`, `definition.yaml`, `composition.yaml`, then `environment.yaml`. |

## OpenShift-like platform ([guide](../guides/openshift.md))

| File | What it shows |
|---|---|
| [openshift/project.yaml](openshift/project.yaml) | An OpenShift-like project: a namespace admitted under `restricted-v2` |
| [openshift/web-restricted.yaml](openshift/web-restricted.yaml) | A web server that runs under `restricted-v2` with the UID the project assigns |
| [openshift/route-equivalents.yaml](openshift/route-equivalents.yaml) | OpenShift Route features (edge TLS with an HTTP redirect, paths, timeouts, rewrites, an A/B split) as HTTPRoutes |
| [openshift/tekton-pipeline.yaml](openshift/tekton-pipeline.yaml) | A Tekton pipeline that clones a repository and validates its manifests |
| [openshift/tekton-pipelinerun.yaml](openshift/tekton-pipelinerun.yaml) | A run of that pipeline (use `kubectl create`, not `apply`) |

## Secrets ([guide](../guides/security.md))

| File | What it shows |
|---|---|
| [security/external-secret.yaml](security/external-secret.yaml) | Sync a secret from OpenBao into a Kubernetes Secret |
| [security/external-secret-templated.yaml](security/external-secret-templated.yaml) | Build the Secret an app expects (a connection URL) from several OpenBao fields |

## AIOps ([guide](../guides/aiops.md))

| File | What it shows |
|---|---|
| [aiops/broken-shop.yaml](aiops/broken-shop.yaml) | Six workloads with classic production problems: a crash loop, an OOM kill, a missing image tag, a Service selector typo, an unschedulable request and a missing ConfigMap. Apply it, wait 2–3 minutes, then run `hangar problems` and `hangar investigate`. |
| [aiops/scc-rejected.yaml](aiops/scc-rejected.yaml) | A root-only workload rejected by the `ocp-like` profile's SCC rules, caught by `pods-rejected` |

## MCP clients ([guide](../guides/mcp.md))

`hangar mcp config --client <client>` prints these for your installation, with the lab pinned, and `--write` merges them into the client's file.

| File | Client |
|---|---|
| [mcp/vscode-mcp.json](mcp/vscode-mcp.json) | VS Code (GitHub Copilot): your user `mcp.json`, or `.vscode/mcp.json` in a workspace |
| [mcp/vscode-mcp-attached-cluster.json](mcp/vscode-mcp-attached-cluster.json) | VS Code, for a read-only attached cluster |
| [mcp/claude_desktop_config.json](mcp/claude_desktop_config.json) | Claude Desktop |
| [mcp/cursor-mcp.json](mcp/cursor-mcp.json) | Cursor: `~/.cursor/mcp.json` |
| [mcp/copilot-cli-mcp-config.json](mcp/copilot-cli-mcp-config.json) | GitHub Copilot CLI: `~/.copilot/mcp-config.json` |
