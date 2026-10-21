---
title: Out of memory (OOMKilled)
rules: oomkilled
---
Symptoms: the container is killed with exit code 137, reason OOMKilled; it may crash-loop.

Diagnose:
1. `describe` the pod: memory request and limit of the container.
2. `promql` with minutes=60: `container_memory_working_set_bytes{namespace="NS", pod=~"POD.*", container!=""}` shows whether usage rises steadily (leak) or spikes (load).
3. `recent_changes`: a new image or lowered limit right before the first OOM points at the change.

Common causes: the limit is too low for normal load, a memory leak, a sudden spike in traffic or payload size, JVM/Node heaps not sized to the container limit.

Fix: raise the memory limit (and request) to fit real usage plus headroom; size runtime heaps to about 75% of the limit; fix leaks in the application.
Verify: working-set memory stays below the limit under load and the restart count stops increasing.
