---
title: Service has no ready endpoints
rules: no-endpoints
---
Symptoms: requests to the Service fail (connection refused, 503 from the gateway) because no ready pod backs it.

Diagnose: the finding says whether any pod matches the selector. `get` the Service and compare its selector with the pods' labels (`list` pods with label_selector). If pods match but are not ready, follow the crashloop, not-ready or image-pull runbook for those pods.
Common causes: a label typo or a selector change in one manifest but not the other; all backing pods are failing.
Fix: align the Service selector with the pod template labels, or fix the pods.
Verify: `list` endpointslices for the Service shows ready endpoints.
