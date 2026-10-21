# Detection rules

Every scan runs these rules; none needs an AI provider. Findings about one
workload are grouped into one problem, which takes its title from the most
specific cause (for example, a crash loop explains the Service without
endpoints in front of it).

## Pods and containers

| Rule | Severity | Title | Fires when |
|---|---|---|---|
| `oomkilled` | critical | *Deployment shop/web keeps running out of memory* | A container is crash-looping and was last killed for exceeding its memory limit |
| `oomkilled` | warning | *Deployment shop/web was OOM-killed* | A container was OOM-killed in the last hour but is running again |
| `image-pull` | critical | *Deployment shop/web cannot pull image shop/web:2.1* | `ErrImagePull`, `ImagePullBackOff`, `InvalidImageName` or `ErrImageNeverPull`; the detail explains the likely cause: the tag or repository does not exist, the registry refused the credentials, or the registry cannot be reached |
| `container-config` | critical | *Deployment shop/web cannot start container web* | `CreateContainerConfigError` (a missing Secret or ConfigMap), `CreateContainerError` or `RunContainerError` |
| `crashloop` | critical | *Deployment shop/web is crash-looping* | `CrashLoopBackOff`, or a container that keeps exiting non-zero between restarts; the detail gives the exit code and its meaning (1 application error, 127 command not found, 137 SIGKILL: out of memory or killed by the kubelet, 139 segmentation fault, …), the termination message and failing liveness probes |
| `unschedulable` | critical | *Deployment shop/web cannot be scheduled* | A pod stays unschedulable for 2 minutes; the scheduler's reason is the detail |
| `pods-rejected` | critical | *Deployment shop/web cannot create pods* | A ReplicaSet, StatefulSet, DaemonSet or Job is missing pods because admission rejects them (security context constraints, Pod Security, quotas, admission policies); the detail quotes the rejection and how to fix it |
| `mount-failed` | critical | *Deployment shop/web cannot mount its volumes* | A pod is pending for 2 minutes with `FailedMount` events |
| `not-ready` | warning | *Deployment shop/web is not ready* | A running pod has not been ready for 3 minutes; notes a failing readiness probe |
| `evicted` | warning | *Deployment shop/web had a pod evicted* | A pod created in the last 6 hours was evicted |

## Workloads

| Rule | Severity | Title | Fires when |
|---|---|---|---|
| `workload-down` | critical | *Deployment shop/web has no available replicas* | A Deployment, StatefulSet or DaemonSet wants pods but none has been available for 2 minutes |
| `rollout-stuck` | warning | *Deployment shop/web rollout is stuck* | A Deployment exceeded its progress deadline |
| `job-failed` | warning | *Job shop/migrate failed* | A Job failed in the last 6 hours (grouped under its CronJob) |
| `rollout-degraded` | critical | *Argo rollout shop/checkout is degraded* | An Argo Rollouts `Rollout` is degraded |

## Networking and certificates

| Rule | Severity | Title | Fires when |
|---|---|---|---|
| `no-endpoints` | warning | *Service shop/web has no ready endpoints* | A Service with a selector, older than 2 minutes, has no ready endpoints: either no pod matches the selector (a typo) or none of them is ready. Knative revisions scaled to zero and CloudNativePG replica Services of single-instance clusters are expected to be empty and are skipped |
| `route-not-accepted` | warning | *HTTPRoute shop/web is not accepted by its gateway* | A Gateway API route is rejected by its Gateway |
| `route-backend-unresolved` | warning | *HTTPRoute shop/web points at a backend that does not resolve* | A route's backend Service does not exist or has no matching port |
| `certificate-not-ready` | warning | *Certificate shop/web-tls is not ready* | A cert-manager `Certificate` has not been ready for 2 minutes |

## GitOps

| Rule | Severity | Title | Fires when |
|---|---|---|---|
| `argocd-degraded` | critical | *Argo CD application shop is Degraded* | An Argo CD `Application` is degraded or missing |
| `argocd-out-of-sync` | warning | *Argo CD application shop is out of sync* | An application is out of sync with no sync running (new applications get 5 minutes) |

## Storage and nodes

| Rule | Severity | Title | Fires when |
|---|---|---|---|
| `pvc-pending` | warning | *PersistentVolumeClaim shop/data is not bound* | A PVC stays pending for 2 minutes |
| `node-not-ready` | critical | *Node worker-1 is not ready* | A node's `Ready` condition has not been true for a minute |
| `node-pressure` | warning | *Node worker-1 has memory pressure* | A node reports memory, disk or PID pressure |

## Metrics (needs Prometheus)

Each workload's golden signals are fetched at one-minute resolution for the
last two hours and compared with the workload's own history, so there is no
threshold to configure. A signal is anomalous only when the median of the
last five minutes is far off both a robust baseline (median and MAD, z-score
3.5 or more) and an exponentially weighted baseline (z-score 3 or more), and
also differs by a minimum absolute amount and ratio. Short spikes and slow
drifts do not count, and a workload needs 30 minutes of history first.

| Rule | Severity | Example title | Also needs |
|---|---|---|---|
| `anomaly-errors` | warning; critical at 50% errors or more | *HTTP error rate of Deployment shop/web is 12.0%, usually 0.1%* | 5 points more errors and at least twice the usual rate |
| `anomaly-latency` | warning | *p95 latency of Deployment shop/web is 1.80s, usually 120ms* | 100 ms slower and at least twice the usual latency |
| `anomaly-traffic-drop` | warning | *Request rate of Deployment shop/web dropped to 0.5/s, usually 4/s* | 0.2 requests/s fewer and at most a third of the usual rate |
| `anomaly-memory` | warning | *Memory use of Deployment shop/web is 410 MiB, usually 120 MiB* | 64 MiB more and at least 1.5 times the usual use |
| `anomaly-cpu` | warning | *CPU usage of Deployment shop/web is 450m CPU, usually 20m CPU* | 50m CPU more and at least twice the usual use |
| `anomaly-cpu-throttling` | warning | *CPU throttling of Deployment shop/web is 40.0%, usually 2.0%* | 15 points more throttled periods and at least twice the usual share |
| `memory-leak` | warning; critical when 15 minutes or less remain | *Memory of Deployment shop/web grows 2 MiB/min and reaches its 256 MiB limit in about 18m* | Steady growth over the last 30 minutes (a linear fit) that would reach the memory limit within 2 hours |

The evidence of each anomaly holds the baseline, a sparkline of the last 30
minutes and the PromQL query, so you can open it in Grafana.

## Logs

| Rule | Severity | Title | Fires when |
|---|---|---|---|
| `new-log-errors` | warning | *Pods of Deployment shop/web log errors that pods of the previous revision do not: …* | During a rollout, error log templates (mined with Drain) appear in the new revision's pods but not in the old revision's |

## Grace periods

Transient states are not problems: unready pods, unschedulable pods, failed
mounts and empty Services get 2 to 3 minutes to settle; Argo CD gets 5
minutes to sync. Problems resolve 90 seconds after their findings
disappear; one that comes back within 15 minutes is reopened rather than
duplicated.

## Runbooks

The agent and MCP clients search runbooks with the `search_runbooks` tool.
hangar ships these, in
[`internal/agent/runbooks/`](../../internal/agent/runbooks/):

| Runbook | Rules |
|---|---|
| `crashloop.md` | `crashloop` |
| `oomkilled.md` | `oomkilled` |
| `image-pull.md` | `image-pull` |
| `container-config.md` | `container-config` |
| `unschedulable.md` | `unschedulable` |
| `not-ready.md` | `not-ready` |
| `no-endpoints.md` | `no-endpoints` |
| `pvc-pending.md` | `pvc-pending` |
| `node-not-ready.md` | `node-not-ready`, `node-pressure` |
| `gateway-route.md` | `route-not-accepted`, `route-backend-unresolved` |
| `certificate.md` | `certificate-not-ready` |
| `argocd.md` | `argocd-degraded`, `argocd-out-of-sync` |
| `new-log-errors.md` | `new-log-errors` |
| `anomaly-errors.md` | `anomaly-errors`, `anomaly-latency`, `anomaly-traffic-drop` |
| `anomaly-cpu.md` | `anomaly-cpu`, `anomaly-cpu-throttling` |
| `memory-leak.md` | `memory-leak`, `anomaly-memory` |

`pods-rejected`, `mount-failed`, `evicted`, `workload-down`, `rollout-stuck`,
`job-failed` and `rollout-degraded` have no runbook yet: the finding's
detail and events usually say enough. Contributions are welcome; see
[CONTRIBUTING.md](../../CONTRIBUTING.md).
