---
title: HTTPRoute not accepted or backend unresolved
rules: route-not-accepted route-backend-unresolved
---
Symptoms: requests to a lab hostname return 404 or 500 from the gateway.

Diagnose: `get` the HTTPRoute; status.parents conditions explain the problem: Accepted=False (wrong parentRef, listener or hostname not allowed) or ResolvedRefs=False (backend Service or port does not exist).
Fix: point backendRefs at an existing Service and port; check the parentRef names the gateway and namespace.
Verify: both conditions are True and the hostname answers.
