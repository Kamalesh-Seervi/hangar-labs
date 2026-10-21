---
title: Argo CD application degraded or out of sync
rules: argocd-degraded argocd-out-of-sync
---
Symptoms: the Application's health is Degraded or Missing, or its sync status stays OutOfSync.

Diagnose: `get` the Application for status.conditions, status.operationState.message and the resources' health; `recent_changes` lists recent syncs. Degraded health usually reflects a failing workload: investigate that workload's problem.
Common causes: a bad commit (image, config) that broke the workload; manual changes in the cluster (drift) that Argo CD shows as OutOfSync; invalid manifests that fail to sync.
Fix: revert or fix the commit in Git and let Argo CD sync; avoid manual cluster edits on GitOps-managed objects.
Verify: the Application is Healthy and Synced.
