---
title: Image cannot be pulled (ErrImagePull, ImagePullBackOff)
rules: image-pull
---
Symptoms: the pod stays in ErrImagePull / ImagePullBackOff and never starts.

Diagnose:
1. `describe` the pod or read `events`: the message says why the pull failed.
2. Compare the image with the previous revision using `recent_changes`.

Common causes:
- "not found" / "manifest unknown": a typo in the image name or tag, or the tag was never pushed.
- "unauthorized" / "denied": a private registry without (or with wrong) imagePullSecrets.
- "no such host" / timeouts: the registry is unreachable from the nodes (proxy, DNS, firewall).
- "toomanyrequests": registry rate limits; use a mirror or authenticate.

Fix: correct the image reference (or roll back), add imagePullSecrets, or fix registry access.
Verify: the pod pulls the image and starts.
