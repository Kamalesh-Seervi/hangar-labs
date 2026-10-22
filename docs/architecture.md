# Architecture

hangar is one CGO-free Go binary. It plays four roles:

- **CLI.** Every command runs in-process; nothing has to be running first.
- **Server.** `hangar ui` (in a terminal) or `hangar daemon` (at login) serves
  the dashboard, runs background jobs and scans running labs every minute.
- **MCP server.** `hangar mcp` gives AI clients the same tools the agent uses.
- **Agent.** Investigations and questions run wherever you start them: CLI,
  dashboard or MCP.

Nothing of hangar runs inside the cluster. It talks to the Kubernetes API
server from the host, so it can still diagnose a cluster whose workloads, DNS
or networking are broken, and it can watch clusters it did not create.

```mermaid
flowchart LR
  subgraph Host["hangar (host process)"]
    CLI[CLI] --> App[App services]
    UI[Dashboard<br/>templ + htmx + SSE] --> App
    MCP[MCP server] --> Tools
    App --> Engine[Lab engine<br/>plan · DAG apply · repair]
    App --> Jobs[Job runner]
    App --> Scan[AIOps scan<br/>rules · anomalies · log diff]
    Scan --> Problems[Problem engine]
    Problems --> Notify[Notifications]
    App --> Agent[AI agent<br/>budgets · citations]
    Agent --> Tools[Tool registry<br/>redaction · audit · approvals]
    Agent --> LLM[Model providers]
    Jobs --> Bus[Event bus]
    Bus --> UI
    App --> DB[(SQLite, WAL)]
  end
  Engine --> Provider[kind provider]
  Engine --> Registries[Registry caches<br/>host containers]
  Engine --> Helm[Helm v4 SDK]
  Engine --> Apply[Server-side apply<br/>+ readiness waits]
  Catalog[Embedded YAML catalog] --> Engine
  Apply --> Lab[Lab cluster]
  Helm --> Lab
  Scan --> Lab
  Scan --> Attached[Attached clusters<br/>read-only]
  Tools --> Lab
  Tools --> Attached
```

## Processes and locking

All processes share one SQLite database in WAL mode
(`~/.local/state/hangar/hangar.db`). The CLI, the dashboard and MCP clients
therefore see the same labs, jobs, problems, analyses and approvals.

- **One operation per lab.** `up`, `down`, `resume` and `destroy` take a
  file lock (`run/lab-<name>.lock`). A second operation fails at once and
  names the holder (for example `hangar up dev`). The CLI and the dashboard
  never race.
- **One server per hangar home.** The server holds `run/server.lock` and
  records its address and token in `run/server.json` (mode `0600`), which
  `hangar ui` uses to find and open the running server. When the login service starts while `hangar ui`
  runs in a terminal, the service waits and takes over after it exits.
- **One writer.** SQLite allows one writer at a time. The store keeps a
  single-connection write pool, whose transactions start `IMMEDIATE`, and a
  separate read pool that WAL lets run concurrently.

`HANGAR_HOME` moves all of this (config, state and cache) under one
directory, which is how tests and side-by-side installs stay isolated. See
[Files and directories](concepts.md#files-and-directories).

## The lab engine

`hangar plan` compares the blueprint with the lab's record and lists actions:
create or start the cluster, then install, upgrade, keep or remove each
module. A module is upgraded only when the hash of its rendered
configuration (values, manifests, version) changes.

`hangar up` runs the plan:

1. **Lock and plan.** Take the lab lock, plan, and check that the selected
   modules fit the container engine's memory (`--force` skips the check).
2. **Cluster.** Create the kind cluster or start a stopped one, export its
   kubeconfig, and lift the container engine's PID limit on each node
   (Podman's default 2048 is too low for a busy node).
3. **Registries.** Start the local registry and the pull-through caches
   (shared by all labs, kept when a lab is destroyed), and point the nodes'
   containerd at them. Failures here only cost speed, so they are warnings.
4. **API server.** Wait until it answers.
5. **Modules.** Install modules as a DAG: each starts as soon as its
   dependencies are ready, up to 4 at a time. A failed module does not stop
   unrelated modules; only its dependents are skipped. Each install is
   followed by a readiness wait, so dependents never start against a
   half-ready dependency.
6. **Removals.** Uninstall modules no longer selected.

Every step is idempotent, so `hangar up` is also the repair command: rerun it
after a failure, an interrupted run or a container engine restart.

### Installers

Modules are data. A module is a YAML file with one or more installers, which
see the same template context (domain, lab name, derived secrets):

| Installer | What it does |
|---|---|
| `helm` | Installs or upgrades a pinned chart with the Helm v4 SDK. Charts are cached locally, unchanged releases are skipped, and releases stuck in a pending or failed state are recovered automatically. |
| `manifests` | Renders templates, or downloads a pinned URL and checks its SHA-256, then applies the objects with server-side apply (field manager `hangar`). Objects are applied in Helm's install order. Admission webhooks and policies go last, because they can reject later objects until their backends run. |

Readiness uses [kstatus](https://github.com/kubernetes-sigs/cli-utils/tree/master/pkg/kstatus)
for built-in kinds, plus per-module `readyConditions` for custom resources.
A wait that times out reports the objects still not ready and why.

Lab passwords and keys are derived from a per-lab random seed with
HMAC-SHA256 (`password` and `key` template functions). Re-applying a module
therefore keeps its passwords, and no secret is stored in SQLite.

### Certificates

`hangar` creates a local certificate authority whose name constraints only
allow reserved development domains (such as `*.localhost`) and loopback
addresses: even a leaked key could not impersonate a real website.
cert-manager signs the lab gateway's certificates with it. `hangar trust`
adds it to the OS trust store (on macOS, the login keychain, which asks you
to confirm).

## Jobs and live output

`hangar up`, the dashboard's lab actions (up, down, resume) and
investigations started from the dashboard run as jobs. A job's status and an ordered event log are stored in
SQLite, so it can be followed from the CLI or the dashboard without gaps,
cancelled, and marked as interrupted if hangar crashed.

Within a process, an event bus carries job events. Publishing never
blocks. Each subscriber has a bounded buffer, and
when it falls behind its oldest events are dropped and counted, so a stalled
browser tab never stalls an install. The dashboard streams events over
Server-Sent Events and htmx swaps the server-rendered HTML.

## The AIOps pipeline

A scan runs every minute in the server (for running labs), whenever you run
`hangar problems` or scan from the dashboard, and when `hangar mcp` starts.
Each scan does this:

1. **Snapshot.** List the objects that matter from the API server's watch
   cache: pods, workloads, Services, EndpointSlices, events, nodes and PVCs,
   plus HTTPRoutes, cert-manager Certificates, Argo CD Applications and Argo
   Rollouts where their CRDs exist. Ages are measured on the API server's
   clock, so a VM whose clock drifted from the host does not create or hide
   findings.
2. **Rules.** Pure functions turn the snapshot into findings: the
   [detection rules](reference/detection-rules.md). No AI is involved.
3. **Signals.** When the lab runs Prometheus, fetch two hours of golden
   signals per workload through the API server's service proxy, and judge
   them with robust (median/MAD) and exponentially weighted baselines. A
   linear fit forecasts memory leaks. During rollouts, mine the logs of old
   and new pods with Drain and report error templates that only the new
   revision logs. Telemetry has a 30-second budget: a slow Prometheus only
   adds a warning to the scan.
4. **Problems.** Group findings by the workload they belong to (a crashing
   Deployment, its pods and its empty Service are one problem), title each
   problem after its most specific cause, and update the lifecycle: `open`,
   `analyzing`, `rca-ready`, `resolved` (90 seconds after the findings
   clear) and reopened (when they return within 15 minutes).
5. **Notifications.** New, escalated and resolved problems go to the
   configured channels within a short budget. A failed notification is
   logged and never fails the scan.

The API server's service proxy needs only `get` on `services/proxy`, so the
same signals work on attached clusters with a read-only identity and no port
forwarding.

## The agent

An investigation builds an agent for one target:

1. **Provider and data policy.** The target's data policy (`local-only`,
   `redacted-cloud`, `cloud`) must allow the provider; otherwise the
   investigation stops before any data is read.
2. **Tools.** Every target gets the read tools. Only labs also get the change
   tools.

   | Read tools | Change tools (labs only) |
   |---|---|
   | `list_problems`, `get`, `list`, `describe`, `events`, `logs`, `log_patterns`, `topology`, `recent_changes`, `gitops_changes`, `promql`, `logql`, `search_runbooks` | `rollout_restart`, `rollout_undo`, `scale`, `delete_pod`, `patch`, `propose_pull_request` |

3. **Loop.** A ReAct loop with native tool calling. Up to 4 tool calls run
   in parallel. The default budget is 14 steps, 400,000 tokens and 6
   minutes; near the limit the model is asked for its report. A repeated
   call is answered from its first result.
4. **Report.** The model returns a structured report: summary, root cause,
   confidence, evidence and remediation. Each evidence claim cites the tool
   calls that support it. hangar checks the citations against the calls
   that actually ran, lists unsupported claims, and lowers the confidence
   when most claims are unsupported.

With the `copilot` provider, the GitHub Copilot CLI runs the loop itself,
calling hangar's tools through the Copilot SDK. Only hangar's tools are
available: Copilot's own shell and file tools are not, every permission
request is refused, and custom instructions, skills and config discovery
are turned off.

### Every tool call passes through the registry

The registry wraps each call, whether it comes from the agent or an MCP
client:

- **Redaction.** Output is redacted before a model sees it: private keys,
  JWTs, cloud and Git tokens, credentials in URLs and headers, sensitive
  assignments and high-entropy strings. With `redacted-cloud`, email and IP
  addresses become stable placeholders such as `[ip-1]`, so the model can
  still tell that two lines mention the same host.
- **Untrusted framing.** Output is delimited and marked as data, not
  instructions, which defends against prompt injection through logs and
  annotations.
- **Limits.** Each call has a timeout and output is truncated.
- **Audit.** Every call is recorded with its actor.
- **Secrets.** Secret values are never read: tools return Secret metadata
  only.
- **Proposals.** Change tools never act. They file a proposal with a diff (a
  server-side dry run for `patch`) and a rollback note. `hangar approve` or
  the dashboard's Approvals page applies it after you review it.

### Attached clusters are read-only twice

Attached clusters get no change tools, and their Kubernetes client uses an
HTTP transport that rejects every verb except `GET`, `HEAD` and `OPTIONS`
(plus self-access reviews). Even a bug in a tool could not change them.

## The dashboard

The dashboard is server-rendered HTML (templ) made interactive with htmx 2
and Server-Sent Events, with hand-written CSS, a little plain JavaScript and
no build step. Its assets (Inter and JetBrains Mono, Lucide icons, htmx) are
embedded in the binary, content-hashed, gzipped once at startup and cached as
immutable; a test holds them to a size budget.

- **The CLI's services.** Handlers call the same `internal/app` services as
  the commands (AI providers, channels, attached clusters, blueprints, GCP
  forwards, CA trust, MCP servers and client configs), so a button and its
  command behave alike. `web.CLIParity` maps every command to its page; tests
  in `internal/cli` and `internal/web` keep that map complete and routed, and
  it feeds the command palette and the [dashboard reference](reference/dashboard.md).
- **One config store.** `config.yaml` sits behind a `ConfigStore` that hands
  out immutable snapshots, validates every change, writes atomically after a
  backup, refuses stale edits (each edit carries the hash of what it
  changed) and reloads the file when another program edits it.
- **Live updates.** A hub polls cheap signatures of jobs, problems,
  approvals, labs and the config, and pushes counts and refresh hints over
  one SSE stream per tab. Job logs and chat answers stream on their own.
- **Console.** Commands run as the same binary in a subprocess job, without
  a shell, with bounded concurrency and output.
- **Errors.** A failed action answers `422` with a toast built from the
  error's kind and hints, the same ones the CLI prints.

It is a local, single-user tool:

- It listens on loopback only, and rejects foreign `Host` headers (DNS
  rebinding) and cross-origin writes (`http.CrossOriginProtection`).
- Access needs a session cookie, obtained through a single-use sign-in link
  from `hangar ui`. The long-lived token changes on every start and lives in
  a `0600` file.
- It sends a strict Content Security Policy (no inline scripts or styles),
  and htmx's `eval` is disabled.

## Code layout

| Path | Responsibility |
|---|---|
| `cmd/hangar` | `main`: signal handling and exit codes |
| `catalog/` | The embedded module catalog and profiles (YAML, values and manifest templates) |
| `internal/cli` | Cobra commands. Thin: parse input, call `app`, render output |
| `internal/app` | Wires the long-lived services lazily, so `version` and `--help` stay instant, and holds the services the CLI and the dashboard share, including the config store |
| `internal/blueprint` | `hangar.yaml` types, strict parsing, defaults, validation, JSON Schema |
| `internal/config` | The global `config.yaml` and the XDG paths |
| `internal/engine` | Plan, DAG scheduler, lab lifecycle (`up`, `down`, `resume`, `destroy`) |
| `internal/module` | Module and profile specs, template rendering, derived secrets |
| `internal/provider/kind` | The kind provider (kind as a Go library) |
| `internal/container` | Detects Docker (colima, Docker Desktop, OrbStack, Rancher Desktop) or Podman |
| `internal/registry` | Local registry and pull-through caches |
| `internal/helmx` | Helm v4 SDK wrapper: install-or-upgrade, stuck-release recovery, chart cache |
| `internal/kube` | Clients, read-only transport, server-side apply, readiness waits, error classification |
| `internal/pki` | The name-constrained local CA and `hangar trust` |
| `internal/lab` | Lab records: what was applied, where the cluster lives |
| `internal/store` | SQLite (modernc, no CGO): migrations, write and read pools |
| `internal/jobs`, `internal/bus` | Persistent jobs; the non-blocking event bus |
| `internal/aiops` | Snapshot, rules, problem engine, change timeline, anomalies |
| `internal/aiops/signals` | Prometheus and Loki through the API server's service proxy; pod logs |
| `internal/aiops/stats` | Median/MAD and EWMA baselines, linear trends |
| `internal/aiops/logmine` | Drain log template mining |
| `internal/agent` | Tool registry, tools, proposals and approvals, the agent loop, reports, runbooks |
| `internal/llm/...` | Provider interface and the Copilot, Anthropic, Gemini, OpenAI-compatible and scripted test providers |
| `internal/mcpserver` | The MCP server |
| `internal/mcphub` | Connections to external MCP servers, whose tools the agent can use |
| `internal/githost` | A small GitHub and GitHub Enterprise Server REST client: repositories, commits, comparisons, pull requests |
| `internal/chat` | Saved Ask AI conversations |
| `internal/redact` | Secret redaction and pseudonymization |
| `internal/secrets` | `env:` and `keychain:` references, OS keychain access |
| `internal/notify` | Slack, Teams, Google Chat, Discord, webhook and desktop notifications |
| `internal/cloudrun`, `internal/gcpemu` | Cloud Run ↔ Knative conversion, GCP emulator endpoints |
| `internal/iac` | `hangar iac init` scaffolding and `hangar iac plan` summaries |
| `internal/web`, `internal/web/views` | Dashboard server, handlers, live updates, the CLI parity map; templ views, charts and the design system |
| `internal/daemon` | The server, the scan loop, launchd and systemd units |
| `internal/doctor` | Host checks with fixes |
| `internal/errdefs` | Error kinds, which map to exit codes, HTTP statuses and hints |
| `internal/execx`, `internal/retry`, `internal/fsutil` | Commands with timeouts, jittered backoff, atomic files and file locks |
| `internal/termui`, `internal/telemetry` | Terminal output (TTY-aware, `NO_COLOR`); logging |
| `test/e2e` | End-to-end tests on a real kind cluster (build tag `e2e`) |

## Design rules

- **Modules are data, providers are code.** Adding a tool to the catalog
  should never need Go.
- **No globals, no `init()` side effects.** Services are constructed
  explicitly and lazily.
- **Context at every boundary.** Every network call and command has a
  timeout. Ctrl-C cancels cleanly and exits with code 130.
- **Bounded everything.** Concurrency, buffers, output captures, tool
  output, agent budgets.
- **Classified errors.** Errors carry a kind (not found, conflict,
  precondition, transient, unauthorized, …). The kind picks the exit code
  and the HTTP status, and decides whether a retry is worthwhile. Errors
  also carry a hint for the next step, and only transient errors are
  retried, with jittered backoff.
- **Strict input.** Unknown YAML fields are errors, and commands never run
  through a shell.

## Testing

- **Unit tests** run with the race detector and shuffled order. They use
  fake clientsets, `httptest` fakes for Prometheus, Loki and model APIs, and
  a scripted model provider.
- **Fuzz tests** cover the redactor, the Drain miner, the statistics and the
  blueprint parser.
- **End-to-end tests** (`make e2e`) create a real kind cluster, install
  modules, break a workload, check the deterministic problem, run an
  investigation against a scripted model, approve the fix and wait for the
  problem to resolve.
- **Generated files** (CLI reference, catalog reference, templ views, JSON
  Schema) are checked for drift in CI: `make check-generated`.
