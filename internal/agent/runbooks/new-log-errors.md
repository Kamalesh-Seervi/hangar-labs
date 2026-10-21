---
title: New error log patterns after a rollout
rules: new-log-errors
---
Symptoms: pods of a workload's newest revision log error patterns that pods of the previous revision, still running, do not. Found by mining both revisions' logs into templates (Drain) and comparing them.

Diagnose:
1. `log_patterns` for the workload: patterns marked NEW belong to the new revision only; the sample line shows a concrete instance.
2. `recent_changes`: what changed in the new revision (image, environment, config, probes).
3. `describe` a new pod: restarts, last termination reason and probe failures; `logs` with previous=true shows a crashed instance's last output.
4. If the new errors name a dependency (connection refused, no such host, authentication failed), check that dependency and the configuration the new version uses to reach it.

Common causes: a bug in the new version, a changed or missing configuration value or Secret, a new dependency that is not deployed, a schema migration not run.

Fix: roll back (`rollout_undo`) to stop the rollout and restore service, then fix the change; with a stuck rollout the old revision still serves, so rolling back is safe and fast.
Verify: the new revision's pods log no new error patterns and the rollout completes.
