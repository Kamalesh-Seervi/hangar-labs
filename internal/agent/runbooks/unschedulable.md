---
title: Pod cannot be scheduled (Pending, Unschedulable)
rules: unschedulable
---
Symptoms: the pod stays Pending; the PodScheduled condition is False with reason Unschedulable.

Diagnose: the condition message explains it, e.g. "0/3 nodes are available: 3 Insufficient memory" or "node(s) had untolerated taint". Use `list` on nodes and `promql` (`kube_node_status_allocatable`) to compare capacity with requests.

Common causes: requests larger than any node's free capacity, nodeSelector/affinity that matches no node, taints without tolerations, a PVC bound to a volume in another zone.
Fix: lower requests, add capacity, or fix selectors, affinity and tolerations.
Verify: the pod is scheduled and starts.
