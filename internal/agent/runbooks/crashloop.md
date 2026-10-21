---
title: Container crash loop (CrashLoopBackOff)
rules: crashloop
---
Symptoms: a container exits repeatedly and the kubelet backs off between restarts (10s, 20s, ... up to 5m).

Diagnose:
1. `describe` the pod: exit code and reason of the last termination, restart count, probes.
2. `logs` with previous=true: the crashed instance's output usually names the cause.
3. `recent_changes`: a crash loop that starts right after a rollout is almost always caused by it (image, env vars, config, command).

Common causes, by exit code:
- 1 or 2: the application failed: missing configuration (env var, ConfigMap key, Secret), bad arguments, failed dependency at startup.
- 127 / 126: the command or entrypoint does not exist or is not executable (wrong image or command).
- 137: SIGKILL: memory limit exceeded (see the oomkilled runbook) or the kubelet killed it after failed liveness probes.
- 143: SIGTERM: usually liveness probe failures; check the probe path, port and initialDelaySeconds.

Fix: correct the configuration in Git (GitOps) or roll back the last rollout (`rollout_undo`) to restore service first, then fix forward.
Verify: the restart count stops increasing and the pod becomes Ready.
