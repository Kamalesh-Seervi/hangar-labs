---
title: Memory growing toward the limit (leak)
rules: memory-leak anomaly-memory
---
Symptoms: hangar projects that a workload's working-set memory reaches its limit soon, or memory sits far above its usual level. At the limit the kernel OOM-kills the container (exit code 137).

Diagnose:
1. The finding's evidence shows the growth rate, the limit and a sparkline; confirm with `promql` and minutes=120: `sum by (pod) (container_memory_working_set_bytes{namespace="NS", pod=~"NAME-.*", container!=""})`.
2. `recent_changes`: growth that starts at a rollout points at the new version; growth that follows traffic points at load.
3. `log_patterns` for the workload: look for patterns that grow with memory (cache fills, retries, connection churn).
4. Steady growth across all pods and no plateau suggests a leak; a step up that then stays flat is a new baseline, not a leak.

Common causes: unbounded caches or maps, goroutine/thread or connection leaks, retries piling up behind a failing dependency, runtime heaps (JVM, Node) sized above the container limit.

Fix: roll back a change that introduced the growth; as a stopgap restart the pods (`rollout_restart`) and raise the limit with headroom; bound caches and pools in the application; size runtime heaps to about 75% of the limit.
Verify: memory flattens below the limit for longer than the projected time to the limit.
