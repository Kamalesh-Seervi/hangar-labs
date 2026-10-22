# hangar documentation

hangar is a flight simulator for DevOps: one Go binary that builds a
production-style Kubernetes platform on your laptop, watches it with an AIOps
engine, and lets an AI agent explain and fix what breaks, with your approval.

New here? Start with **[Getting started](getting-started.md)**, then read
**[Concepts](concepts.md)** for the ideas everything else builds on.

## Learn

| Page | What it covers |
|---|---|
| [Getting started](getting-started.md) | Install, check your machine, create your first lab, day-two commands |
| [Concepts](concepts.md) | Labs, blueprints, profiles, modules, endpoints, credentials, caches, jobs |
| [Blueprint reference](blueprint.md) | Every field of `hangar.yaml`, with examples |
| [Configuration](configuration.md) | The global `config.yaml`, environment variables, paths, exit codes |
| [Architecture](architecture.md) | How the engine, jobs, AIOps and the agent fit together; code layout |

## Use the platform

| Guide | Profile | What you get |
|---|---|---|
| [GitOps](guides/gitops.md) | `gitops` | Argo CD, Argo Rollouts, and Gitea or your GitHub |
| [Observability](guides/observability.md) | `observability` | Prometheus, Grafana, Loki, Tempo, OpenTelemetry |
| [Cloud Run and GCP](guides/cloud-run-and-gcp.md) | `gcp` | Cloud Run on Knative, GCP emulators |
| [Databases](guides/databases.md) | `data` | PostgreSQL on CloudNativePG, Valkey, pgweb |
| [Infrastructure as code](guides/infrastructure-as-code.md) | `iac` | Crossplane, OpenTofu/Terraform projects, plan and drift summaries |
| [OpenShift-like platform](guides/openshift.md) | `ocp-like` | Security context constraints, Tekton, Routes vs HTTPRoutes |
| [Secrets and security](guides/security.md) | `security` | OpenBao, External Secrets, Trivy |

## AIOps and AI

| Guide | What it covers |
|---|---|
| [AIOps](guides/aiops.md) | Problems, detection rules, anomalies, forecasts, log diffs, investigations, approvals |
| [AI providers](guides/ai-providers.md) | GitHub Copilot, Claude, Gemini and Vertex AI, Ollama, OpenAI-compatible APIs |
| [Attached clusters](guides/attached-clusters.md) | Read-only AIOps on real clusters, data policies |
| [Notifications](guides/notifications.md) | Slack, Teams, Google Chat, Discord, webhooks, desktop |
| [MCP server](guides/mcp.md) | hangar's tools in VS Code, Claude, Cursor and the Copilot CLI, and external MCP servers' tools (such as GitHub's) for hangar's agent |

## Run and operate

| Page | What it covers |
|---|---|
| [Dashboard and background service](guides/dashboard.md) | The web UI, the daemon, jobs |
| [Corporate networks](guides/corporate-networks.md) | Proxies, VPNs, credential helpers |
| [Troubleshooting](troubleshooting.md) | `hangar doctor`, common errors and fixes |

## Reference

| Page | Contents |
|---|---|
| [Command reference](reference/cli/hangar.md) | Every command and flag (generated) |
| [Catalog reference](reference/catalog.md) | Every profile and module, versions, equivalents, endpoints (generated) |
| [Dashboard reference](reference/dashboard.md) | Which dashboard page does what each command does (generated) |
| [Detection rules](reference/detection-rules.md) | What each AIOps rule detects |
| [Examples](examples/README.md) | Blueprints, configuration and manifests to copy |

## Project

| Page | Contents |
|---|---|
| [Roadmap](roadmap.md) | What shipped and what is coming in future releases |
| [Releasing](releasing.md) | How releases and the Homebrew tap are produced |
| [Contributing](../CONTRIBUTING.md) | Development setup and adding catalog modules |
| [Security policy](../SECURITY.md) | Security model and reporting vulnerabilities |
