---
title: HTTP error rate or latency above normal
rules: anomaly-errors anomaly-latency anomaly-traffic-drop
---
Symptoms: a workload's share of 5xx responses, its p95 latency, or its request rate departs from its own history (the finding shows the baseline, the current value and a sparkline). A drop in traffic to near zero often means clients cannot reach it at all.

Diagnose:
1. `recent_changes`: most error spikes start at a rollout, a config change or a dependency's rollout; compare the start time in the evidence with the change times.
2. `log_patterns` for the workload: error templates marked NEW in the latest revision usually name the failing dependency or code path.
3. `topology`: which Services and routes lead to the workload, and which dependencies it mounts or calls; check those for problems too (`list_problems`).
4. `promql` with minutes=60 to split errors by path or status: `sum by (status) (rate(http_requests_total{namespace="NS", pod=~"NAME-.*"}[5m]))`.
5. For a traffic drop: check the route and Service (`describe` the HTTPRoute and Service; `events`), and whether endpoints are ready.

Common causes: a bad rollout, a dependency that is down or slow (database, cache, another service), exhausted connection pools, CPU throttling, a route or Service selector change that sends traffic elsewhere.

Fix: roll back the change that started it (`rollout_undo`); scale out if the cause is saturation; fix the route or selector for a traffic drop.
Verify: the error rate and latency return to their baseline and the finding resolves.
