# GitOps: Argo CD, Argo Rollouts and Gitea

The `gitops` profile gives you the delivery tooling of OpenShift GitOps: Argo
CD to sync Git into the cluster, Argo Rollouts for canary and blue-green
releases, and Gitea as a Git server inside the lab, so nothing leaves your
machine.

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
