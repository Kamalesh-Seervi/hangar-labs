# Concepts

hangar has a small vocabulary. Once you know these terms, every command and
file makes sense.

## Lab

A **lab** is one named environment: a Kubernetes cluster plus the modules
installed into it. hangar keeps a record of each lab (its blueprint, module
status, ports and kubeconfig) in a local SQLite database, and a per-lab
**seed** from which the lab's passwords are derived.

You can have several labs (`hangar ls`). Commands act on the lab named in the
`hangar.yaml` of the current directory, or on the one chosen with `--lab` or
`HANGAR_LAB`.

| Status | Meaning |
|---|---|
| `creating` | `hangar up` is creating the cluster |
| `ready` | every module is installed and healthy |
| `degraded` | some modules failed; the next `hangar up` repairs them |
| `failed` | the cluster could not be created; fix the cause and run `hangar up` again |
| `stopped` | `hangar down` stopped the cluster's containers; `hangar resume` starts them, data intact |
| `destroying` | `hangar destroy` is deleting the cluster and the record |

`hangar status` also checks the cluster itself and tells you when its
containers have disappeared, for example after a container engine reset.

## Blueprint

A **blueprint** (`hangar.yaml`) declares a lab: its provider, nodes, domain,
profiles and per-module overrides. hangar reconciles it like a Kubernetes
controller would:

- `hangar plan` compares the blueprint with the lab's record and prints the
  changes: install, upgrade, repair, remove.
- `hangar up` applies them and is safe to run any number of times.

See the [blueprint reference](blueprint.md).

## Provider

The **provider** creates the cluster. Today that is **kind**: Kubernetes
nodes run as containers in Docker or Podman, with one or three control planes
and any number of workers. An OpenShift Local (CRC) provider is on the
[roadmap](roadmap.md).

## Profiles and modules

A **module** is one component of the platform, for example Argo CD or
CloudNativePG. It is described in YAML:

- a pinned Helm chart and/or manifests pinned by SHA-256,
- values and manifests that are Go templates (they can use the lab's domain,
  derived passwords and which other modules are present),
- dependencies on other modules,
- a resource estimate used for capacity checks,
- **endpoints** published through the lab gateway, optionally with
  credentials,
- its OpenShift and GCP **equivalents**, so you know what it stands in for.

A **profile** is a named set of modules, such as `gitops` or `security`. The
`base` profile (gateway, cert-manager, metrics-server and the podinfo demo
app) is always installed. Dependencies are added automatically, and a
blueprint can enable or disable single modules.

The catalog is embedded in the binary. Browse it with `hangar profile list`,
`hangar module list` and `hangar module info NAME`, or read the [catalog
reference](reference/catalog.md).

## The engine

`hangar up` runs the **engine**:

1. **Capacity check.** It compares the modules' memory estimates with the
   container engine's memory and stops before a lab that cannot fit (`--force`
   skips the check; `spec.budget` sets your own limits).
2. **Cluster.** It creates the cluster, or reuses it and makes sure the API
   server answers.
3. **Registry caches.** It starts the shared image caches (below).
4. **Modules.** It renders each module and hashes the result. Modules are
   installed in dependency order, a level at a time, with independent modules
   in parallel. A module whose hash did not change is skipped. A failed module
   or a Helm release stuck in a pending state is repaired.
5. **Readiness.** It waits until every object reports ready: Deployments
   rolled out, CRDs established, custom resources with their `Ready`
   conditions (for example, an ExternalSecret only counts once its secret has
   synced).

Long operations run as **jobs**. Their events are stored, so you can follow
the same job from another terminal or the dashboard (`hangar jobs logs ID
-f`), or cancel it (`hangar jobs cancel ID`).

## Networking: gateway, domain and HTTPS

Every lab has one **gateway** (Envoy Gateway, implementing the Kubernetes
Gateway API), published on loopback ports of your machine: `443` and `80`
when the container engine can bind them, otherwise `8443` and `8080` or the
next free pair. The examples in these docs use `8443`.

Endpoints get host names under the lab **domain**, `hangar.localhost` by
default. `*.localhost` names resolve to your own machine without any DNS
setup, so `https://grafana.hangar.localhost:8443` just works. Each endpoint
becomes an `HTTPRoute` attached to the gateway, the job the OpenShift Router
does with Routes.

TLS comes from hangar's **certificate authority**. One CA serves all labs,
and cert-manager issues each lab a wildcard certificate from it. The CA is
name-constrained to development domains, so `hangar trust` is safe.

## Credentials

Endpoints with a login, such as Grafana, Argo CD and Gitea, get passwords
**derived** from the lab's seed with HMAC. They are the same every time you
run `up` and different in every lab, and they are never written to the
database or logs. `hangar creds NAME` prints them; the dashboard copies them
in one click.

## Registry caches and the local registry

Pulling images is the slowest part of building a lab. hangar runs
**pull-through caches** for Docker Hub, GHCR, Quay, registry.k8s.io and
gcr.io as containers next to your labs. Every lab's nodes pull through them,
so images are downloaded once and survive `destroy` and rebuilds.

A **local registry** at `localhost:5001` takes your own images:
`docker push localhost:5001/app:dev`, then use that name in manifests.

On corporate networks hangar decides whether the caches use your HTTP proxy
or go direct; see [Corporate networks](guides/corporate-networks.md).

## Files and directories

| What | Where |
|---|---|
| Global configuration | `~/.config/hangar/config.yaml` |
| State: database, CA, labs (kubeconfig, seed) | `~/.local/state/hangar` |
| Caches: charts, manifests | `~/.cache/hangar` |

The XDG variables (`XDG_CONFIG_HOME`, `XDG_STATE_HOME`, `XDG_CACHE_HOME`)
move them, and `HANGAR_HOME` puts all three under one directory, which is
handy for experiments. `hangar config paths` prints the paths in use.

## Problems, the agent and approvals

The **AIOps engine** scans a lab (or an attached cluster) and turns what it
finds into **problems**: deterministic rules on cluster state, statistical
anomalies on metrics, and log patterns that are new in a rollout. No AI is
needed for this.

The **AI agent** investigates a problem with read-only tools and writes a
root-cause report in which every claim cites the tool calls behind it. In a
lab it can propose a fix (a rollback, a patch, a restart or a scale change),
which waits as an **approval** until you accept it. Attached real clusters
are always read-only.

See [AIOps](guides/aiops.md).

## Dashboard and daemon

`hangar ui` serves a web **dashboard** on `127.0.0.1:4264`. The optional
**daemon** (`hangar daemon install`) keeps it running at login, and also
scans labs every minute and sends notifications. See [Dashboard and
background service](guides/dashboard.md).
