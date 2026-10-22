# Troubleshooting

Start with the command for the layer that misbehaves:

```sh
hangar doctor      # this machine: container engine, resources, ports, DNS, proxy, tools
hangar status      # a lab: nodes, clock, modules, endpoints
hangar problems    # workloads in the lab: what is broken and why
```

Errors come with a hint for the next step. Add `-v` to any command for debug
logs, or `-vv` for traces.

## Grafana shows no recent data (clock skew)

**Symptoms:** pods run and Prometheus has targets, but Grafana panels say
*No data* for the last hours; Loki and Tempo results look hours old;
`hangar status` prints a `Clock:` line; `up` and `resume` warn that the
cluster's clock is behind or ahead.

**Cause:** on macOS, labs run in a Linux VM (Podman machine, colima, Docker
Desktop). The VM clock stops while the Mac sleeps and should catch up through
NTP. Networks that block NTP (common on corporate networks and VPNs) leave it
behind for good. Prometheus stamps samples with the VM's clock, while Grafana
asks for "the last hour" by your browser's clock, so the two never meet. A
clock *ahead* of the Mac makes certificates issued in the lab "not yet
valid".

**Fix:** set the VM clock from the Mac:

| Engine | Command |
|---|---|
| Podman | `podman machine ssh "sudo date -u -s @$(date +%s)"` |
| colima | `colima ssh -- sudo date -u -s @$(date +%s)` |
| Docker Desktop, OrbStack, Rancher Desktop | Restart the app |

The double quotes matter: `$(date +%s)` must expand on the Mac, not in the
VM. Restarting the VM (`podman machine stop && podman machine start`) also
works, but stops your labs; run `hangar resume` afterwards. `hangar status`
no longer prints the `Clock:` line once the clocks agree.

hangar's own detection is not affected: it measures ages on the API server's
clock.

## The lab's cluster is missing

**Symptoms:** `hangar status` says `Cluster: missing`, and `kubectl` cannot
connect.

**Cause:** the node containers were removed: the container engine was reset,
its VM was recreated, or `podman system reset` / `docker system prune` ran.

**Fix:** `hangar up` recreates the cluster and reinstalls every module. Data
inside the old cluster (databases, Git repositories in Gitea, Prometheus
history) is gone; the image caches survive, so the rebuild is quick.

## Nodes flap NotReady, pods fail with "failed to create new OS thread"

**Cause:** Podman limits every container to 2,048 processes by default. A
kind node runs all of its pods inside one container and hits that limit. The
kubelet, the container runtime and the CNI plugin then fail randomly.

**Fix:** `hangar up` and `hangar resume` lift the limit on lab nodes. For a
lab created by an older hangar, run `hangar up` once. To check a node:

```sh
podman inspect hangar-dev-worker --format '{{.HostConfig.PidsLimit}}'   # -1: unlimited
```

## `hangar up` fails or times out

`hangar up` is idempotent and repairs what it finds, so the first step is
always to run it again. If it fails the same way:

- **A module did not become ready.** The error lists the objects that were
  not ready and why. Look at them with `hangar problems` or
  `kubectl -n <namespace> get pods,events`. Image pulls are the usual cause
  on the first run; on corporate networks see
  [Corporate networks](guides/corporate-networks.md).
- **"this lab needs about N GiB of memory".** The selected profiles do not
  fit the container engine's VM. Give the VM more memory (the error prints
  the command for your engine, for example
  `podman machine stop; podman machine set --memory 16384; podman machine start`),
  drop profiles or disable modules in `hangar.yaml`, or pass `--force` to
  try anyway.
- **"lab dev is busy (pid 7945: hangar up dev)".** Another `up`, `down`,
  `resume` or `destroy` is running for the same lab, in a terminal or in the
  dashboard. Wait for it, or cancel it: `hangar jobs list`, then
  `hangar jobs cancel <id>`.
- **A Helm release stuck in `pending-install` or `pending-upgrade`.** This
  happens after an interrupted install. hangar recovers such releases on the
  next `up`.

## Lab URLs

- **The page does not load.** Use the port from `hangar status`. When ports
  80 and 443 are taken, labs use 8080 and 8443 (or the next free pair).
- **404 from the gateway.** No route matches the host name: the module is
  not installed, or the name is mistyped. `hangar status` lists the
  endpoints, and `hangar open <module>` opens the right URL.
- **503 or "no healthy upstream".** The route exists, but its backend has no
  ready pods. Run `hangar problems`.
- **Certificate warnings.** Run `hangar trust` once. For tools with their own
  trust store (git, Node.js, Python, Java), see
  [Trusting the lab's certificates](guides/corporate-networks.md#trusting-the-labs-certificates).

### Lab URLs do not work from inside the cluster

`*.localhost` always means "this machine". Inside a pod it resolves to
`127.0.0.1`, the pod itself, so `https://gitea.hangar.localhost:8443` fails
from Argo CD, a Tekton task or a test job. Inside the cluster, use the
Service's DNS name instead, for example `http://gitea-http.gitea.svc:3000`
(`kubectl get svc -A` lists them).

## Pods time out talking to each other

kind's network plugin enforces NetworkPolicies. Charts written for other
plugins sometimes ship policies that block DNS or API-server traffic on
kind, so their pods time out without an obvious error. hangar's catalog
turns such policies off, but your own charts may still bring them:

```sh
kubectl get networkpolicy -A
```

Delete the policy, or turn it off in the chart's values (look for a
`networkPolicy` key).

## Pods are rejected in the `ocp-like` profile

`hangar problems` reports *cannot create pods*, and `kubectl describe` on the
ReplicaSet shows a denial from `ValidatingAdmissionPolicy 'hangar-scc'`. The
`openshift-scc` module enforces OpenShift's `restricted-v2` rules: no root
user, no privilege escalation, no fixed UIDs. Use an unprivileged image (for
example `nginxinc/nginx-unprivileged`), or grant `anyuid` to the service
account as you would on OpenShift; see
[OpenShift-like platform](guides/openshift.md#grant-anyuid).

## Dashboard

- **"a hangar server is already running".** Only one server runs at a time.
  `hangar ui` opens the running one.
- **The sign-in link does not work.** Links work once, within 2 minutes.
  Run `hangar ui` for a new one. A browser stays signed in for a week, or
  until the server restarts.
- **Old behavior after upgrading hangar.** A server started before the
  upgrade still runs the old code (and keeps scanning with it). Stop it with
  Ctrl-C (`hangar ui`) or `hangar daemon stop`, then start it again.

## AI

- **`hangar ai test` fails.** The error says why: no key (`hangar ai login
  NAME`), a model the account cannot use (`hangar ai models NAME`), the
  Copilot CLI missing or signed out, or Ollama not running
  (`brew services start ollama`). See [AI providers](guides/ai-providers.md).
- **"this target's data policy is local-only".** Attached clusters only
  share data with local providers until you change their `dataPolicy`; see
  [Data policies](guides/attached-clusters.md#data-policies).
- **An investigation stops before a conclusion.** It ran out of steps.
  Investigate again with `--max-steps 25`, or ask a follow-up with
  `hangar ask`.

## GitHub

- **Argo CD cannot read a repository ("authentication required").** Check
  the token with `hangar git test --lab NAME`: it needs Contents: read on
  every repository in `spec.git.repos`. After `hangar git login`, run
  `hangar up` so Argo CD gets the new token.
- **"API rate limit reached".** Anonymous requests get 60 an hour. Store a
  token (`hangar git login`) or sign in with `gh auth login`.
- **The agent cannot open a pull request.** It needs a token with Contents
  and Pull requests: write on the repository; `hangar git test --repo
  OWNER/NAME` shows read only or read and write.
- **A change in GitHub takes a minute to show up.** GitHub cannot reach
  your laptop, so there are no webhooks: Argo CD polls every 60 seconds.
  Click **Refresh** in Argo CD to sync sooner.

## Infrastructure as code

- **`hangar iac plan` waits for a state lock.** Another plan or apply holds
  it. Wait with `--lock-timeout 2m`. Run `tofu force-unlock <ID>` only when
  no other run is active. When hangar is interrupted, it lets OpenTofu or
  Terraform release the lock before exiting.

## Cloud Run

- **`hangar cloudrun deploy` waits a long time.** It reports trouble with
  the revision's pods as it waits (image pull errors, missing Secrets,
  crashes). A pushed image must be referenced as `localhost:5001/...`; see
  [Cloud Run and GCP emulators](guides/cloud-run-and-gcp.md).

## Corporate networks

Proxies, VPNs that break colima, and broken Docker credential helpers have
their own page: [Corporate networks](guides/corporate-networks.md).

## Reporting a bug

Include the output of these commands (they contain no secrets, but review
them before you share):

```sh
hangar version
hangar doctor
hangar status -o yaml
hangar jobs logs <id>    # for a failed up, from 'hangar jobs list'
```

Open an issue at
<https://github.com/Kamalesh-Seervi/hangar-labs/issues>. Report security problems
privately instead; see [SECURITY.md](../SECURITY.md).
