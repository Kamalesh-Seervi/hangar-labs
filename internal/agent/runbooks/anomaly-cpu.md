---
title: CPU usage or throttling above normal
rules: anomaly-cpu anomaly-cpu-throttling
---
Symptoms: a workload uses several times its usual CPU, or the kernel throttles it for a large share of scheduling periods (its CPU limit is too tight), which shows as latency.

Diagnose:
1. The evidence gives the baseline, the current value and when it started; `recent_changes` shows whether a rollout or scaling event lines up.
2. `promql` with minutes=60: `sum by (pod) (rate(container_cpu_usage_seconds_total{namespace="NS", pod=~"NAME-.*", container!=""}[5m]))` and compare with the CPU limit from `describe`.
3. Throttling with low average CPU means bursts hit the limit: compare `rate(container_cpu_cfs_throttled_periods_total[5m])` with `rate(container_cpu_cfs_periods_total[5m])`.
4. `log_patterns`: busy loops, retry storms and GC pressure often leave a recognizable pattern.

Common causes: more traffic, a regression in a new version, retry storms against a failing dependency, garbage-collection pressure near the memory limit, a CPU limit set below real usage.

Fix: roll back a regressing version; raise or remove the CPU limit (keep the request realistic); scale out under load; stop retry storms with backoff.
Verify: CPU returns to its baseline and throttling drops below a few percent.
