# AIOps: problems, root causes and approved fixes

hangar watches a lab (or a real cluster you attach read-only) in three
layers:

1. **Detection without AI.** Deterministic rules, statistical anomaly
   detection and log mining turn cluster state into **problems**. This always
   runs, needs no AI provider and sends nothing anywhere.
2. **Root-cause analysis with AI.** On request, an agent investigates a
   problem with read-only tools and writes a report in which every claim
   cites the evidence behind it.
3. **Fixes you approve.** In labs, the agent can propose a change (roll back,
   patch, restart, scale). Nothing happens until you approve it.

## Try it

[examples/aiops/broken-shop.yaml](../examples/aiops/broken-shop.yaml) breaks
six workloads in six classic ways:

```sh
kubectl apply -f docs/examples/aiops/broken-shop.yaml
sleep 150                     # some rules wait out a startup grace period
hangar problems
```

```text
ID        SEVERITY  STATUS  SINCE  PROBLEM
td0n42tn  critical  open    4m     Deployment aiops-demo/payments cannot start container payments (+1 related)
t02zwfdm  critical  open    4m     Deployment aiops-demo/checkout is crash-looping
xrzayjmz  critical  open    4m     Deployment aiops-demo/catalog cannot pull image ghcr.io/stefanprodan/podinfo:6.99.0 (+1 related)
5xk7jdcr  critical  open    4m     Deployment aiops-demo/reports keeps running out of memory
590sw21n  critical  open    2m     Deployment aiops-demo/training cannot be scheduled (+1 related)
b0rxq2nd  warning   open    2m     Service aiops-demo/search has no ready endpoints

Details: hangar problems show ID, or let AI find the root cause: hangar investigate ID
```

One problem per broken workload, titled by its cause rather than its
symptoms: `reports` is "out of memory", not "has no available replicas"
(that is the `+1 related` finding). Look closer:

```sh
hangar problems show 5xk7jdcr
```

```text
Deployment aiops-demo/reports keeps running out of memory (+1 related)
ID 5xk7jdcr · lab/docs · critical · open · first seen 7m ago

critical oomkilled on Pod aiops-demo/reports-ccbcf7f6d-7gdft
  Container "reports" was killed for exceeding a memory limit of 64Mi (restarted 6 times).
  event: BackOff: Back-off restarting failed container reports in pod reports-ccbcf7f6d-7gdft_aiops-demo(…) (×9)
  runbook: Out of memory (OOMKilled)
critical workload-down on Deployment aiops-demo/reports
  0 of 1 replicas are available.
```

Rules tell you *what* is wrong. For `checkout` they report exit code 1 (an
application error); *why* is in its logs, which is what the agent reads:

```sh
hangar investigate t02zwfdm
```

```text
Investigating with copilot (claude-sonnet-5.5)…
  → recent_changes namespace=aiops-demo
  → log_patterns name=checkout namespace=aiops-demo

Root cause (confidence: medium)
  The checkout Deployment is missing the DATABASE_URL environment variable. The app exits with
  code 1 right after "connecting to the orders database".

Evidence
  • Logs show panic: DATABASE_URL is not set, right after the startup message [toolu_01WKgyQi…]
  • The deployment was only created, with no later change; the failure has been present since
    the first rollout [toolu_01Abarn9…]

Remediation
  1. Add DATABASE_URL (risk: low)
     Add DATABASE_URL to the checkout Deployment, e.g. via a secretKeyRef to the orders DB
     connection secret, then let it roll out.

3 steps, 2 tool calls, 16.9k tokens in / 774 out, model claude-sonnet-5.5. Saved as analysis 02ws0py8.
```

The agent says what it could not check: here it saw the logs but not the
Deployment's environment, so it reported medium confidence rather than high.

Clean up with `kubectl delete namespace aiops-demo`. Problems resolve on
their own about 90 seconds after their findings disappear.

## Problems

A **problem** groups the findings about one workload: a crash-looping
Deployment, the Service that lost its endpoints because of it and the route
in front of it are one problem, not three. Problems move through these
states:

| Status | Meaning |
|---|---|
| `open` | Findings are present |
| `analyzing` | An investigation is running |
| `rca-ready` | An investigation finished; see `hangar problems show` |
| `resolved` | The findings disappeared (after a 90-second grace, so flapping does not churn) |
| `closed` | You closed it with `hangar problems close ID` |

A resolved problem that comes back soon reopens instead of creating a new
one. When a warning becomes critical, the problem escalates.

`hangar problems` scans and lists; `--no-scan` lists stored problems only,
`--all` includes resolved and closed ones, and `--target NAME` scans an
attached cluster. The dashboard and the background service scan every minute.

## Detection

### Rules

Rules read cluster state through the API server's watch cache, so a scan is
cheap even on large clusters. They cover pods (crash loops with the meaning
of the exit code, OOM kills, image pulls, container configuration, pending,
evictions, failed mounts), controllers (no available replicas, stuck
rollouts, rejected pods, failed Jobs), Services without endpoints, PVCs,
nodes, Gateway API routes, cert-manager certificates, Argo CD applications
and Argo Rollouts. See the [detection rules reference](../reference/detection-rules.md).

Rules know what is normal: a Knative revision scaled to zero, or the
replica Service of a single-instance PostgreSQL, has no endpoints by design
and is not reported.

### Anomalies and forecasts

With the observability profile, each scan also asks Prometheus about every
workload's error rate, 95th percentile latency, request rate, CPU, CPU
throttling and memory over the last two hours. A change is an anomaly only
when two baselines agree that the last five minutes are far off: a robust
one (median and MAD) and an exponentially weighted one, by both an absolute
and a relative margin. One spike or a slow drift stays quiet.

Memory that grows steadily is projected to the pod's limit, so a leak is
reported before the OOM kill:

```text
⚠ warning  Memory of Deployment shop/web grows 2 MiB/min and reaches its 256 MiB limit in about 18m
           recent: ▁▁▁▂▂▂▃▃▃▄▄▄▅▅▅▆▆▆▇▇▇█ (160 MiB – 220 MiB)
```

### Log diffs during rollouts

While a Deployment rolls out, the logs of its old and new pods (crashed
instances included) are mined into templates with
[Drain](https://jiemingzhu.github.io/pub/pjhe_icws2017.pdf). Error templates
that only the new revision logs become a finding, often before the rollout
gives up:

```text
⚠ warning  New error log pattern in Deployment shop/web since rev 7:
           "error query failed error=dial tcp <*>: connect: connection refused" (×42)
```

## Investigations

`hangar investigate ID` (or **Investigate** in the dashboard) runs the
agent. It needs an [AI provider](ai-providers.md).

### Tools

| Tool | What it reads |
|---|---|
| `list_problems` | The target's current problems and findings |
| `describe`, `get`, `list` | Objects like `kubectl describe/get`; Secrets as metadata only, environment values hidden |
| `events` | Recent events of a namespace or object |
| `logs` | A container's logs, including the previous (crashed) instance |
| `log_patterns` | A workload's logs clustered into templates, with the new revision's patterns marked |
| `topology` | Owners, pods, Services, routes, ConfigMaps, Secrets, PVCs and nodes around an object |
| `recent_changes` | Rollouts with image, environment, resource and probe diffs, scaling, Argo CD syncs |
| `gitops_changes` | For an object Argo CD manages: its Application, sync and deploy history and, on GitHub, the commits, pull requests and diffs behind the last deploys |
| `promql`, `logql` | Prometheus and Loki queries |
| `search_runbooks` | hangar's runbooks for each rule |

In labs, six more tools propose changes: `rollout_undo`, `rollout_restart`,
`scale`, `patch`, `delete_pod`, and `propose_pull_request`, which proposes a
fix to a GitOps repository on GitHub as a pull request (see
[GitOps](gitops.md#what-the-agent-does-with-it)).

### Evidence and confidence

Each claim in the report cites the tool calls behind it. hangar checks every
citation against the calls that actually ran, lists the claims without valid
support, and lowers the stated confidence when most claims are unsupported,
so a fluent but unfounded report cannot look certain. Reports are stored with the problem
(`hangar problems show ID`) and export as Markdown postmortems:

```sh
hangar investigate t02zwfdm --export checkout-postmortem.md
```

`--max-steps` (default 14) bounds the number of model calls, and
`--provider` picks a provider other than the default.

### Ask anything

```sh
hangar ask "which pods restarted in the last hour, and why?"
hangar ask --target prod "is anything wrong with the payments namespace?"
```

## Approvals

A proposed change waits for you, with a diff and a rollback plan:

```sh
hangar approvals                 # pending proposals
hangar approve v0c4bb49          # shows the diff, asks, applies
hangar deny v0c4bb49
hangar audit                     # every tool call and decision
```

Proposals expire after 24 hours. Attached clusters never get change tools.

## Safety

- Tool output is redacted (tokens, keys, passwords, connection strings,
  high-entropy strings) and framed as untrusted data, so instructions hidden
  in logs or annotations are not followed.
- Secret values are never read; environment variable values are hidden.
- Every tool call is audited (`hangar audit`).
- Attached clusters are read-only in hangar's HTTP transport, and their data
  policy decides which providers may see their data. See [Attached
  clusters](attached-clusters.md).

## Where to go next

- [AI providers](ai-providers.md): GitHub Copilot, Claude, Gemini, Ollama and more.
- [Notifications](notifications.md): send problems to Slack, Teams or your desktop.
- [MCP server](mcp.md): use the same tools from VS Code, Claude or Cursor.
