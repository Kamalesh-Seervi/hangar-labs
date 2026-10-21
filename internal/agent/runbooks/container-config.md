---
title: Container cannot start (CreateContainerConfigError)
rules: container-config
---
Symptoms: the pod is created but a container never starts; the reason is CreateContainerConfigError or CreateContainerError.

Diagnose: `describe` the pod; the message names the missing object, e.g. `secret "db-credentials" not found` or `couldn't find key password in ConfigMap app/settings`. Check that the referenced ConfigMap or Secret exists in the same namespace with `get` (Secrets: metadata only).

Common causes: the ConfigMap or Secret was not created yet, lives in another namespace, or the key name differs (case matters).
Fix: create the missing object or key, or fix the reference in the manifest; the kubelet retries automatically.
Verify: the container starts.
