---
title: Node not ready or under pressure
rules: node-not-ready node-pressure
---
Symptoms: a node is NotReady (pods on it become unavailable or are evicted) or reports Memory/Disk/PID pressure.

Diagnose: `describe` the node for conditions and allocatable resources; `topology` on the node lists its pods; `promql` node_exporter metrics show memory and disk use.
Common causes: the kubelet or container runtime stopped, the node ran out of memory or disk, network partition. In a kind lab, the container engine VM may be short of resources.
Fix: free resources (images, logs), add capacity, or restart the node; in a lab, `hangar down` and `hangar resume`.
Verify: the node is Ready without pressure conditions.
