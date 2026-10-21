# OpenShift-like platform

OpenShift adds rules on top of Kubernetes that catch many teams out when they
move workloads: containers run as a random UID, root and privileges are
refused, and apps are published with Routes. The `ocp-like` profile brings
those rules to a kind lab, so you can find and fix the problems on your
laptop.

```yaml
spec:
  profiles: [ocp-like]
```

| Module | OpenShift equivalent |
|---|---|
| `openshift-scc` | Security context constraints `restricted-v2` and `anyuid` |
| `tekton` | OpenShift Pipelines (Tekton Pipelines, Triggers and the Dashboard) |

Routing is covered by every lab: the gateway plays the OpenShift Router, with
Gateway API HTTPRoutes instead of Routes (see below).

## Security context constraints

### Turn them on for a namespace

```sh
kubectl create namespace shop
kubectl label namespace shop hangar.dev/scc=restricted-v2
```

From then on, pods in `shop` are admitted the way OpenShift's default SCC
admits them:

**Defaults that are filled in** (unless the pod sets them):

- a UID from the namespace's range: annotation
  `openshift.io/sa.scc.uid-range`, default `1000680000/10000`, so the first
  UID 1000680000;
- the same value as `fsGroup`, and group `0` (root group), as on OpenShift;
- the `RuntimeDefault` seccomp profile;
- `allowPrivilegeEscalation: false` and all capabilities dropped.

**What is rejected**, with OpenShift's own wording:

| Pod asks for | Message |
|---|---|
| A UID outside the range, root included | `spec.securityContext.runAsUser: Invalid value: 0: must be in the ranges: [1000680000, 1000689999]` |
| A privileged container | `Forbidden: privileged containers are not allowed` |
| Host network, PID or IPC | `Forbidden: host network, PID and IPC namespaces are not allowed` |
| A host port | `Forbidden: host ports are not allowed` |
| hostPath or other volume types | `Forbidden: volumes other than configMap, csi, downwardAPI, emptyDir, ephemeral, persistentVolumeClaim, projected, secret are not allowed` |
| Capabilities other than `NET_BIND_SERVICE` | `Forbidden: capabilities other than NET_BIND_SERVICE may not be added` |
| `allowPrivilegeEscalation: true` | `Forbidden: allowPrivilegeEscalation must be false` |
| The `Unconfined` seccomp profile | `Forbidden: seccomp profile Unconfined is not allowed` |

Each message starts with `unable to validate against any security context
constraint: provider "restricted-v2":`, like OpenShift's.

### What you will see

Images that assume root break here exactly as they do on OpenShift:

```sh
kubectl -n shop create deployment web --image=nginx
kubectl -n shop logs deploy/web
# mkdir() "/var/cache/nginx/client_temp" failed (13: Permission denied)
```

The fix is the same as on OpenShift: an image built for arbitrary UIDs, such
as `nginxinc/nginx-unprivileged`, which keeps its writable paths group-owned
by root. See [web-restricted.yaml](../examples/openshift/web-restricted.yaml):

```sh
kubectl apply -f docs/examples/openshift/project.yaml
kubectl -n shop-ocp apply -f docs/examples/openshift/web-restricted.yaml
kubectl -n shop-ocp exec deploy/web -- id
# uid=1000700000 gid=0(root) groups=0(root),1000700000
```

A Deployment whose pods are rejected stays at zero pods with no error in
sight; the reason is only in the ReplicaSet's events. `hangar problems`
reports it with the reason and the fix:

```text
critical  Deployment scc-demo/legacy cannot create pods
          Its pods are rejected when they are created: Error creating: pods "legacy-…" is forbidden:
          … provider "restricted-v2": spec.securityContext.runAsUser: Invalid value: 0 …
          The namespace emulates OpenShift security context constraints (label hangar.dev/scc): let the pod
          run as the UID the namespace assigns rather than root or a fixed UID, or grant anyuid to its
          service account with the namespace annotation hangar.dev/scc-anyuid.
```

### Grant anyuid

| OpenShift | hangar |
|---|---|
| `oc adm policy add-scc-to-user anyuid -z builder -n shop` | `kubectl annotate namespace shop hangar.dev/scc-anyuid=builder` (comma-separate several service accounts) |
| A project where everything runs as anyuid | `kubectl label namespace shop hangar.dev/scc=anyuid --overwrite` |
| A project's UID range | `kubectl annotate namespace shop openshift.io/sa.scc.uid-range=1000700000/10000` |

`anyuid` still forbids privileged containers, host namespaces, host ports and
hostPath volumes. The `scc-demo` namespace comes ready to experiment in.

### How it works

Two native admission policies, evaluated by the API server with CEL: a
`MutatingAdmissionPolicy` sets the defaults, and a
`ValidatingAdmissionPolicy` enforces the rules (both are stable in
Kubernetes 1.36 and later). There is no webhook or controller to run or to
break. Namespaces without the label are not affected.

## Routes and HTTPRoutes

Every lab routes with the Gateway API, which recent OpenShift releases also
support, through a Gateway named `hangar` in `hangar-system`. A Route
translates field by field:

| Route | HTTPRoute |
|---|---|
| `spec.host: shop.apps.example.com` | `hostnames: [shop.hangar.localhost]` with `parentRefs: [{name: hangar, namespace: hangar-system}]` |
| `spec.path: /api` | `rules[].matches: [{path: {type: PathPrefix, value: /api}}]` |
| `spec.to` and `spec.alternateBackends` with weights | `rules[].backendRefs` with `weight` |
| `spec.port.targetPort` | `backendRefs[].port`: the Service port |
| `tls.termination: edge` | Nothing to do: the gateway terminates TLS with the lab's wildcard certificate |
| `tls.insecureEdgeTerminationPolicy: Redirect` | An HTTPRoute on the `http` listener with a `RequestRedirect` filter |
| `tls.termination: passthrough` or `reencrypt` | A TLSRoute, or a BackendTLSPolicy for re-encryption |
| `haproxy.router.openshift.io/timeout: 30s` | `rules[].timeouts.request: 30s` |
| `haproxy.router.openshift.io/rewrite-target: /` | A `URLRewrite` filter with `ReplacePrefixMatch` |

[route-equivalents.yaml](../examples/openshift/route-equivalents.yaml) shows
each one next to the Route it replaces:

```sh
kubectl -n shop-ocp apply -f docs/examples/openshift/route-equivalents.yaml
curl -k https://api-ocp.hangar.localhost:8443/api/      # rewritten to /, split 90/10
curl -I http://api-ocp.hangar.localhost:8080/api/x      # 301 to https://…:8443/api/x
```

## Tekton (OpenShift Pipelines)

Tekton Pipelines and Triggers run in `tekton-pipelines`, with the Dashboard
at `https://tekton.hangar.localhost:8443`. The Dashboard has no login and can
start and delete runs; the lab gateway only listens on your machine.

The `pipelines-demo` namespace is restricted like an OpenShift project and
has a `hello` Pipeline:

```sh
kubectl create -f - <<'YAML'
apiVersion: tekton.dev/v1
kind: PipelineRun
metadata: {generateName: hello-, namespace: pipelines-demo}
spec: {pipelineRef: {name: hello}}
YAML
```

```text
Hello from a hangar lab
Running as: uid=1000690000 gid=0(root) groups=0(root),1000690000
Like on OpenShift, this UID cannot write the image's root-owned files; use /tmp or a workspace.
```

[tekton-pipeline.yaml](../examples/openshift/tekton-pipeline.yaml) is a
realistic two-task pipeline under restricted-v2: clone the GitOps guide's
repository from Gitea into a workspace, then check every manifest parses. It
passes parameters, shares a workspace between tasks and returns the commit as
a result:

```sh
kubectl -n shop-ocp apply -f docs/examples/openshift/tekton-pipeline.yaml
kubectl -n shop-ocp create -f docs/examples/openshift/tekton-pipelinerun.yaml
kubectl -n shop-ocp get pipelineruns
```

The `tkn` CLI (`brew install tektoncd-cli`) works against the lab as against
OpenShift.

## What is not emulated

| OpenShift feature | Status |
|---|---|
| The `route.openshift.io` API | Not available: use HTTPRoutes (table above) |
| `oc` | Works for everything Kubernetes has; OpenShift-only resources do not exist |
| Projects, `oc new-project` | Use namespaces with the SCC label |
| DeploymentConfigs, BuildConfigs, ImageStreams | Not available (DeploymentConfigs are deprecated in OpenShift) |
| OLM and OperatorHub | Operators come from the catalog as Helm charts or manifests |
| OAuth and the console | Not available |

For the real thing, an OpenShift Local (CRC) provider is on the
[roadmap](../roadmap.md): the same blueprint, running on OpenShift.
