# GitOps: Argo CD, Argo Rollouts, and Gitea or GitHub

The `gitops` profile gives you the delivery tooling of OpenShift GitOps: Argo
CD to sync Git into the cluster, Argo Rollouts for canary and blue-green
releases, and Gitea as a Git server inside the lab, so nothing leaves your
machine. Or point Argo CD at your repositories on GitHub (github.com or
GitHub Enterprise Server) instead of running Gitea; see
[GitHub instead of Gitea](#github-instead-of-gitea).

```yaml
spec:
  profiles: [gitops]
```

| Component | URL | Login |
|---|---|---|
| Argo CD | `https://argocd.hangar.localhost:8443` | `hangar creds argocd` (user `admin`) |
| Gitea | `https://gitea.hangar.localhost:8443` | `hangar creds gitea` (user `hangar`) |
| Argo Rollouts dashboard | `https://rollouts.hangar.localhost:8443` | none |

From inside the cluster, Argo CD reaches Gitea at
`http://gitea-http.gitea.svc:3000`.

## Deploy an app from Git

The files are in [examples/gitops](../examples/gitops): a Deployment, a
Service and an HTTPRoute in `app/`, and an Argo CD Application.

**1. Create a repository in Gitea.** Use the web UI, or the API:

```sh
GITEA_PASSWORD=$(hangar creds gitea -o json | jq -r .password)
curl -k -u "hangar:$GITEA_PASSWORD" -X POST https://gitea.hangar.localhost:8443/api/v1/user/repos \
  -H 'Content-Type: application/json' -d '{"name": "shop", "default_branch": "main"}'
```

**2. Push the app.** Git needs to trust the lab's CA. `hangar trust` covers
browsers and most tools; for git, point it at the CA file for this host only:

```sh
cp -r docs/examples/gitops/app shop && cd shop
git init -b main && git add . && git commit -m "shop app"
git config http."https://gitea.hangar.localhost:8443/".sslCAInfo ~/.local/state/hangar/ca/ca.crt
git push https://hangar@gitea.hangar.localhost:8443/hangar/shop.git main
```

**3. Let Argo CD deploy it.**

```sh
kubectl apply -f docs/examples/gitops/argocd-application.yaml
kubectl -n argocd get application shop     # SYNC STATUS Synced, HEALTH Healthy
curl -k https://shop.hangar.localhost:8443
```

From now on, a `git push` changes the cluster, and `selfHeal` reverts manual
edits: try `kubectl -n shop scale deploy shop --replicas=5` and watch Argo CD
put it back to 2 within seconds.

### Private repositories

Give Argo CD the credentials with a repository Secret:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: shop-repo
  namespace: argocd
  labels:
    argocd.argoproj.io/secret-type: repository
stringData:
  url: http://gitea-http.gitea.svc:3000/hangar/shop.git
  username: hangar
  password: <a Gitea access token>
```

Create the token in Gitea under *Settings → Applications*.

## GitHub instead of Gitea

Your real repositories are probably on GitHub. A lab can read them directly:

```yaml
spec:
  profiles: [gitops]
  git:
    provider: github                  # Gitea is not installed
    url: https://github.example.com   # GitHub Enterprise Server; omit for github.com
    repos:
      - platform/deploy               # owner/name, or an HTTPS URL on the host
```

Or create the lab that way: `hangar init --git-repo platform/deploy`, or pick
**GitHub** under *Git repositories* in the dashboard's New lab wizard.

| | Gitea in the lab (default) | GitHub |
|---|---|---|
| Works offline, without an account | yes | no |
| Repositories outlive `hangar destroy` | no | yes |
| Safe to break history (drills) | yes | use a scratch repository |
| Webhooks reach the lab | yes | no: Argo CD polls every 60 seconds |
| Memory | about 192 MiB | none |
| The agent opens pull requests | no | yes, after your approval |

**1. Give hangar a token.** Without one, Argo CD reads public repositories
only. Any of these works; hangar uses the first it finds:

```sh
hangar git login                                    # github.com: paste a token, kept in the OS keychain
hangar git login github.example.com --env GHE_TOKEN # or read it from an environment variable
gh auth login                                       # or nothing at all: hangar falls back to 'gh auth token'
hangar git test --repo platform/deploy              # sign in and check what the token may do
```

A [fine-grained token](https://github.com/settings/personal-access-tokens)
needs **Contents: read** on the repositories. For the agent to open pull
requests, add **Contents: write** and **Pull requests: write**. The
dashboard's **Git** page (under Integrations) does the same with forms.

**2. Apply.** `hangar up` registers each listed repository in Argo CD as a
repository Secret (`hangar-repo-*` in namespace `argocd`) with the token, and
re-applies them on every run, so a new token reaches Argo CD with the next
`hangar up`. `hangar plan` shows the changes:

```text
  + install         argocd                     profile gitops
  + register        github.example.com/platform/deploy Argo CD reads it from github.example.com
  · skip            gitea                      repositories are on github.example.com

Plan: 7 to install, 0 to upgrade, 0 to repair, 0 to remove; 0 unchanged; 1 repository to register.
```

**3. Deploy from GitHub.** Point an Application at the repository:

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: shop, namespace: argocd}
spec:
  project: default
  source:
    repoURL: https://github.com/platform/deploy.git
    path: apps/shop
    targetRevision: main
  destination: {server: https://kubernetes.default.svc, namespace: shop}
  syncPolicy:
    automated: {prune: true, selfHeal: true}
    syncOptions: [CreateNamespace=true]
```

Your laptop is not reachable from GitHub, so webhooks cannot reach Argo CD:
it polls instead (every 60 seconds in hangar labs). A GitHub Enterprise
Server with a private certificate authority also needs that CA in Argo CD's
`argocd-tls-certs-cm`.

### What the agent does with it

When an object belongs to an Argo CD Application, the agent's
`gitops_changes` tool follows it from a pod to its Application and, on
GitHub, to the commits, pull requests and file diffs between the last two
deploys: often the change that broke it. In labs, `propose_pull_request`
proposes a fix as a pull request (a new branch, one changed file, a
description of the evidence). Like every change tool it waits for your
approval in **Approvals** or `hangar approve`, and the pull request itself
waits for review: nothing changes until someone merges it. That is the GitOps
way to fix a GitOps-managed object, since Argo CD reverts direct patches.

Attached clusters get `gitops_changes` only; they never get change tools.

### Switching back

Remove the `git` section (or set `provider: gitea`) and run `hangar up`:
Gitea is installed and the GitHub repositories are unregistered.

## Progressive delivery with Argo Rollouts

[rollout-canary.yaml](../examples/gitops/rollout-canary.yaml) is a Rollout
that sends a new revision to a quarter of the pods, then waits for you:

```sh
kubectl -n shop apply -f docs/examples/gitops/rollout-canary.yaml
kubectl -n shop patch rollout checkout --type json \
  -p '[{"op": "replace", "path": "/spec/template/spec/containers/0/env/0/value", "value": "v2"}]'
kubectl -n shop get rollout checkout          # STATUS Paused, step 1
```

Watch it in the Rollouts dashboard, then continue or roll back with the
`kubectl argo rollouts` plugin (`brew install argoproj/tap/kubectl-argo-rollouts`):

```sh
kubectl argo rollouts -n shop promote checkout
kubectl argo rollouts -n shop abort checkout
```

hangar's AIOps knows about Rollouts: a degraded Rollout becomes a problem,
and during any Deployment rollout new error log patterns of the new revision
are reported before the rollout gives up. See [AIOps](aiops.md).

## OpenShift GitOps equivalents

| OpenShift GitOps | In the lab |
|---|---|
| The `openshift-gitops` Argo CD instance | Argo CD in namespace `argocd` |
| OpenShift Routes for Argo CD | HTTPRoute `argocd.hangar.localhost` |
| OpenShift login (Dex) | Local `admin` user; Dex is disabled |
| Argo Rollouts (Technology Preview in OpenShift GitOps) | Argo Rollouts with its dashboard |

## Notes

- Argo CD reconciles every 60 seconds (instead of 3 minutes), so lab changes
  show up quickly.
- The Argo CD chart's NetworkPolicies are turned off: on kind's network
  plugin they cut the controller off from the API server.
