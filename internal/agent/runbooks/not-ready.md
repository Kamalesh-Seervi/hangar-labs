---
title: Pod running but not ready (readiness probe failing)
rules: not-ready
---
Symptoms: the pod is Running but not Ready, so it receives no traffic; Services may have no endpoints.

Diagnose: `describe` the pod for the readiness probe (path, port, timing) and `events` for "Readiness probe failed" messages; check `logs` for the application's view.
Common causes: the probe checks the wrong path or port, the app depends on something unavailable (database, downstream API), or startup takes longer than the probe allows.
Fix: correct the probe or add a startupProbe; fix the dependency. Do not remove readiness probes to hide the problem.
Verify: the pod becomes Ready and the Service lists endpoints.
