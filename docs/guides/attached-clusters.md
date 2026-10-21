# Attached clusters

Point hangar's AIOps at a real cluster (production OpenShift, GKE, anything
in your kubeconfig) without giving it the power to change anything.

```sh
hangar attach prod --context prod-openshift --data-policy redacted-cloud
hangar targets                                    # attached clusters
hangar problems --target prod
hangar investigate 7x2k9q1m                       # problems remember their target
hangar ask --target prod "which pods restarted in the last hour, and why?"
hangar detach prod
```

`--kubeconfig` selects a file other than `$KUBECONFIG` or `~/.kube/config`.
hangar uses your existing credentials and RBAC: it sees what your context
may read, and nothing more.

## Read-only, enforced

The guarantee does not rely on the AI behaving. hangar's HTTP transport for
attached clusters refuses, before any request leaves the process:

- every write: create, update, patch, delete;
- `exec`, `attach` and port-forwarding into pods;
- the kubelet proxy (`nodes/proxy`).

The agent gets no change tools for attached clusters, and neither do MCP
clients. Secret values are never read, only their metadata.

## Data policies

Each attached cluster has a data policy that decides which AI providers may
see its data:

| Policy | Allowed providers | What else happens |
|---|---|---|
| `local-only` (default) | Local models only (Ollama) | `hangar mcp` refuses to serve the cluster |
| `redacted-cloud` | Any provider | On top of the usual redaction, emails and IP addresses are replaced by stable pseudonyms |
| `cloud` | Any provider | The usual redaction |

The usual redaction applies to every target: tokens, private keys, cloud and
Git credentials, URL passwords, sensitive assignments and high-entropy
strings are removed from all tool output.

Change the policy by attaching again with a different `--data-policy`.

Check your employer's policy before sending data from work clusters to any
cloud model.

## What works on attached clusters

| Feature | Attached cluster |
|---|---|
| Rules (`hangar problems --target`) | Yes |
| Anomalies and memory forecasts | Yes, when it runs a Prometheus that hangar finds (kube-prometheus-stack or Prometheus community chart naming), reached through the API server's service proxy |
| Log patterns during rollouts | Yes (pod logs) |
| `logql` | When it runs a Loki |
| Investigations and `ask` | Yes, read-only, within the data policy |
| Approvals and fixes | No: there are no change tools |
| Notifications | Yes; filter with `--targets` on a channel |

Metrics and logs are read through the Kubernetes API (service proxy), so no
extra network access or port-forwarding is needed, and the same RBAC
applies.
