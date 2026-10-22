# Roadmap

hangar grows in releases that each stand on their own. This page lists what
is done, what comes next, and what is out of scope for now. Dates are not
promised; the order is.

| Release | Theme | Status |
|---|---|---|
| v0.1 | The lab | Done |
| v0.2 | AIOps, AI and MCP | Done |
| v0.3 | Flight simulator: drills, an AI coach, model benchmarks, OpenShift Local | Next; its platform profiles are already done |
| v0.4 | Incident capsules and unified drift | Planned |

## Done

### v0.1: the lab

- `hangar plan` and `hangar up` for declarative labs (`hangar.yaml`), with a
  DAG scheduler, no-op detection and self-repair.
- The kind provider, with Docker (colima, Docker Desktop, OrbStack, Rancher
  Desktop) and Podman.
- Pull-through image caches and a local registry.
- A name-constrained local CA, HTTPS for every lab URL, and `hangar trust`.
- Core, GitOps and observability profiles.
- The dashboard, jobs, and a background service (launchd and systemd).

### v0.2: AIOps, AI and MCP

- 22 detection rules on cluster state that need no AI, and a problem engine
  that groups findings by workload.
- Metric anomaly detection (median/MAD and EWMA) on six golden signals, and
  memory-leak forecasts.
- Log-pattern mining (Drain) that compares a rollout's new and old pods.
- An AI root-cause agent: tool calling, budgets, cited evidence, and fixes
  that wait for your approval.
- Providers: GitHub Copilot, Anthropic, Gemini (API and Vertex AI), Ollama,
  and OpenAI-compatible APIs.
- Read-only attached clusters, with data policies.
- An MCP server for VS Code, Claude, Cursor and the Copilot CLI.
- Notifications: Slack, Teams, Google Chat, Discord, webhooks and desktop.

### Platform profiles (done early; they ship with v0.3)

- `gcp`: Cloud Run on Knative (`hangar cloudrun`) and emulators for Pub/Sub,
  Firestore, Spanner, Cloud Storage and BigQuery (`hangar gcp`).
- `data`: PostgreSQL on CloudNativePG, Valkey, pgweb.
- `iac`: Crossplane, plus `hangar iac init` and `hangar iac plan` (plan
  summaries and drift for OpenTofu and Terraform).
- `ocp-like`: OpenShift security context constraints (`restricted-v2`,
  `anyuid`) and Tekton (Pipelines, Triggers, Dashboard).
- `security`: OpenBao, External Secrets and the Trivy Operator.

### Dashboard: every CLI feature in the browser (done early; ships with v0.3)

- A page for every command, kept complete by tests, and a ⌘K palette that
  finds pages, labs, problems, actions and CLI commands.
- A lab wizard with live capacity estimates, a module dependency graph, and
  YAML editors for blueprints and `config.yaml` with live validation,
  conflict detection and restorable backups.
- Chat with the agent, with streamed answers and saved conversations.
- Settings for AI providers (keys in the keychain, model picking),
  notifications, attached clusters, GitHub hosts, external MCP servers and
  MCP client configs; Cloud Run, GCP emulator and IaC pages; certificates
  and the background service.
- A console that runs any `hangar` command, streamed, without a shell.
- Dark and light themes, live updates over SSE, keyboard shortcuts, and
  accessible markup checked by tests.

### GitHub as the Git source (done early; ships with v0.3)

- `spec.git.provider: github` reads a lab's repositories from github.com or
  GitHub Enterprise Server instead of running Gitea; `hangar up` registers
  them in Argo CD with a token from the keychain, an environment variable
  or the GitHub CLI.
- The agent's `gitops_changes` follows an object to the commits and pull
  requests behind its Argo CD deploys, and `propose_pull_request` proposes
  GitOps fixes as pull requests, after approval.
- Later: GitLab, and pull requests for attached clusters as an explicit
  opt-in.

## Next: v0.3, the flight simulator

Training is the reason hangar exists: practice real incidents on a real
platform, safely, and measure how you (and AI models) handle them.

- **Drills.** A drill is a YAML file: a pager-style alert, setup steps that
  break the lab (patches, Git commits, Helm values, Terraform state tampering,
  node faults), checks that decide when it is fixed (resource conditions,
  PromQL, HTTP probes, Argo CD health, a clean `tofu plan`), progressive
  hints, a hidden solution, and collateral-damage rules.
- **The drill engine.** `hangar drill list | start | status | hint | check |
  giveup | reset`, with a timer, scoring and history. **Roulette mode**
  breaks something random, like a real on-call shift.
- **A starter pack of about 20 drills,** each solved automatically in CI.
  They include bad environment variables, OOM under load, image tag typos,
  unschedulable pods, PVCs with the wrong StorageClass, Service selector
  mismatches, blocking NetworkPolicies, broken CoreDNS, wrong readiness
  ports, RBAC denials, SCC violations, HTTPRoutes to the wrong backend,
  expired certificates, Argo CD drift and sync-wave order, Helm stuck in
  `pending-upgrade`, failing Knative revisions, CloudNativePG failover, a
  sealed OpenBao, Terraform drift and stuck state locks, wrong ServiceMonitor
  selectors, broken collector pipelines, Tekton workspace failures, stopped
  kubelets and disk-pressure evictions. Drills are tagged with the
  certifications they help with (CKA, CKAD, CKS, EX280, EX288, Terraform
  Associate, Google Professional Cloud DevOps Engineer).
- **An AI coach** that answers with Socratic hints, using read-only tools.
  It never gives away the solution.
- **DevOpsBench.** `hangar bench` lets AI models solve the same drills in a
  sandbox. It measures success rate, time to fix, tool calls, tokens and
  cost, and unsafe actions attempted, and exports a leaderboard.
- **OpenShift Local (CRC) provider.** The same blueprint on real OpenShift.
  Modules switch to their operator variants (OpenShift GitOps, OpenShift
  Pipelines), and your Red Hat pull secret stays in the keychain.
- **More platform:**
  - backups: SeaweedFS (S3), CloudNativePG backups with point-in-time
    recovery, and Velero with `hangar snapshot save | restore | list`;
  - Kafka (Strimzi);
  - `hangar cloudrun promote`: deploy a lab service to real Cloud Run, with a
    dry-run diff, confirmation and `managed-by=hangar` labels;
  - a Route converter: OpenShift Routes to HTTPRoutes and back;
  - GitOps install mode: the lab's own modules rendered as Argo CD
    Applications in Gitea, bootstrapped the way platform teams do it;
  - Kyverno policies and image signature checks;
  - a `chaos` profile (Chaos Mesh, k6).
- **More agent tools:** TraceQL searches in Tempo, Argo CD diffs and syncs,
  and `gitops_commit`, which proposes fixes as commits to the GitOps
  repository so that Argo CD applies them.
- **A managed LiteLLM gateway,** for teams that route every model through
  one endpoint.

## v0.4: incidents and drift

- **Incident capsules.** `hangar capsule record | open | replay | to-drill`.
  A capsule (`.hcap`) holds an incident's redacted manifests, events, log
  summaries, metric snapshots, change timeline, topology and root-cause
  report. Share it, replay it offline with a timeline scrubber, let the
  agent investigate it offline with the same tools, or turn a real incident
  into a drill.
- **Unified drift.** One view of the differences between Git and the
  cluster (Argo CD diffs, Helm three-way diffs) and between the cluster and
  infrastructure as code (`plan -refresh-only`, Crossplane conditions).
  Changes are attributed to whoever made them, using `managedFields` (for
  example "changed by kubectl edit"). Scheduled checks feed problems, and
  the agent proposes a commit that reverts or adopts each change.
- **IaC in depth:** an S3 state backend on SeaweedFS with locking, policy
  checks of plans (conftest, Trivy), and Atlantis on Gitea.

## Later

- **Dashboard:** a resource explorer with live logs, and a change timeline.
- **MCP:** approvals through MCP elicitation, in clients that support it,
  instead of the dashboard or `hangar approve`.
- **Catalog:** remote catalogs (Git or OCI, checksum-pinned) for community
  modules and drill packs.
- **Operations:** Prometheus metrics and OpenTelemetry traces for hangar
  itself, exported to the lab's own Prometheus and Tempo.
- **Distribution:** a documentation site, demo recordings, signed and
  notarized macOS binaries, a container image, and deb and rpm packages.
- **Performance:** profile-guided optimization and tracked benchmarks for
  the event bus, the Drain miner, the redactor and the topology builder.

## Out of scope for now

These are not planned. Each could become a module or a provider later if
there is demand:

- Dynatrace (signal sources stay pluggable).
- Remote homelab hosts over SSH, and Proxmox.
- Native Windows (WSL 2 works as Linux).
- Multi-user access, RBAC, and exposing the dashboard beyond `localhost`
  (not before proper authentication such as OIDC exists).
- A k3d provider.
- AWS and Azure emulation (LocalStack).
- Backstage and Red Hat Developer Hub.

## Shape the roadmap

Open an issue to vote for an item or propose one. Modules and drills are
YAML, so they are the easiest place to contribute; see
[CONTRIBUTING.md](../CONTRIBUTING.md).
