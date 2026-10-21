---
title: PersistentVolumeClaim stays Pending
rules: pvc-pending
---
Symptoms: the claim is not bound and pods that mount it stay Pending.

Diagnose: `events` for the claim (ProvisioningFailed); `get` the claim for its storage class and size; `list` storageclasses.
Common causes: no default storage class, a storage class name typo, the provisioner is not running, requested size or access mode not supported.
Fix: set a valid storageClassName or install a provisioner; recreate the claim if its immutable fields are wrong.
Verify: the claim is Bound.
