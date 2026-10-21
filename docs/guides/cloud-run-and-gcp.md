# Cloud Run and GCP emulators

The `gcp` profile is a local stand-in for the parts of Google Cloud that
application developers touch most:

- **Cloud Run** on Knative Serving, the open-source API that Cloud Run
  implements. Services scale to zero, get revisions and traffic splits, and
  answer at HTTPS URLs under the lab's certificate.
- **Emulators** for Pub/Sub, Firestore, Spanner, Cloud Storage
  ([fake-gcs-server](https://github.com/fsouza/fake-gcs-server)) and BigQuery
  ([bigquery-emulator](https://github.com/goccy/bigquery-emulator)). They
  share the project ID `hangar-lab` and keep data in memory, like a fresh
  project after every restart.

```yaml
spec:
  profiles: [gcp]
```

Nothing here talks to Google Cloud; no account or credentials are needed.

## Cloud Run services

### Deploy from flags

```sh
hangar cloudrun deploy hello --image gcr.io/knative-samples/helloworld-go --env TARGET=lab
curl -k "$(hangar cloudrun url hello)"          # Hello lab!
hangar cloudrun list
hangar cloudrun delete hello
```

`deploy` accepts the flags of `gcloud run deploy` that make sense locally:
`--env`, `--args`, `--port`, `--cpu`, `--memory`, `--concurrency`,
`--min-instances`, `--max-instances` and `--namespace` (default `cloudrun`).
It waits until the service is ready (`--timeout`, default 5m; `--no-wait` to
return at once). URLs look like `https://<service>-<namespace>.hangar.localhost:8443`.

### Deploy an existing Cloud Run service

Export a service from Google Cloud and deploy the same YAML:

```sh
gcloud run services describe orders --region us-central1 --format export > orders.yaml
hangar cloudrun deploy -f orders.yaml --image localhost:5001/orders:dev
```

The export deploys as is. Settings that only exist on Google Cloud are
removed, and each gets a note with what to use in the lab instead:

```text
note: spec.template.metadata.annotations[run.googleapis.com/cloudsql-instances]: Cloud SQL connections are not
      available; point the service at a lab database (the data profile's PostgreSQL)
note: spec.template.spec.serviceAccountName: the Google service account orders@my-project.iam.gserviceaccount.com
      does not exist in the lab; the service runs with the namespace's default service account
note: spec.template.spec.containers[0].env[API_KEY]: reads Secret Manager secret orders-api-key (version latest)
      in Cloud Run; in the lab, create a Kubernetes Secret orders-api-key with key latest in namespace cloudrun
```

[examples/cloudrun/service.yaml](../examples/cloudrun/service.yaml) is such an
export, with the commands to run it. If the service does not become ready,
`deploy` tells you why from the revision's pods, which Knative itself only
reports as "deploying":

```text
  pod orders-00001-deployment-65466f49cb-ft9mt: container user-container: CreateContainerConfigError:
  secret "orders-api-key" not found
Error: service cloudrun/orders was not ready within 5m0s: …
```

`--image` replaces the first container's image. Images in the lab registry
(`localhost:5001`) deploy without a digest lookup, so the build-push-deploy
loop is fast:

```sh
docker build -t localhost:5001/orders:dev . && docker push localhost:5001/orders:dev
hangar cloudrun deploy -f orders.yaml --image localhost:5001/orders:dev
```

### Revisions, traffic and scale to zero

A Cloud Run service is a Knative `Service` (`serving.knative.dev/v1`), so
`kubectl` works too:

```sh
kubectl -n cloudrun get ksvc,revisions
kubectl -n cloudrun get pods -w          # pods disappear about a minute after the last request
```

Split traffic between revisions with the `traffic` block, as in Cloud Run:

```yaml
spec:
  traffic:
    - revisionName: orders-00001
      percent: 90
    - latestRevision: true
      percent: 10
```

## Emulators

### From your machine

```sh
hangar gcp forward                    # keep it running; it forwards every emulator to localhost
eval "$(hangar gcp env --local)"      # in another terminal
```

```text
export GOOGLE_CLOUD_PROJECT=hangar-lab
export PUBSUB_EMULATOR_HOST=localhost:8085
export FIRESTORE_EMULATOR_HOST=localhost:8086
export SPANNER_EMULATOR_HOST=localhost:9010
export STORAGE_EMULATOR_HOST=http://localhost:4443
export BIGQUERY_EMULATOR_HOST=http://localhost:9050
```

Google's client libraries honor these variables, so your code runs against
the lab unchanged. `gcp env --local` prints the default ports. When one is
busy, `gcp forward` uses a free port instead and prints the variables with
the ports it actually bound; use those.

### From workloads in the lab

```sh
hangar gcp env
```

```text
export GOOGLE_CLOUD_PROJECT=hangar-lab
export PUBSUB_EMULATOR_HOST=pubsub.gcp-emulators.svc.cluster.local:8085
export FIRESTORE_EMULATOR_HOST=firestore.gcp-emulators.svc.cluster.local:8080
export SPANNER_EMULATOR_HOST=spanner.gcp-emulators.svc.cluster.local:9010
export STORAGE_EMULATOR_HOST=http://gcs.gcp-emulators.svc.cluster.local:4443
export BIGQUERY_EMULATOR_HOST=http://bigquery.gcp-emulators.svc.cluster.local:9050
```

Put them into a Cloud Run service with `--env`, or into a ConfigMap.

### Through the gateway, with curl

Cloud Storage, Pub/Sub and BigQuery also answer over HTTPS through the lab
gateway, handy for quick experiments with their REST APIs:

```sh
P=https://pubsub.hangar.localhost:8443/v1/projects/hangar-lab
curl -k -X PUT $P/topics/orders
curl -k -X PUT $P/subscriptions/orders-worker -H 'Content-Type: application/json' \
  -d '{"topic": "projects/hangar-lab/topics/orders"}'
curl -k -X POST $P/topics/orders:publish -H 'Content-Type: application/json' \
  -d "{\"messages\": [{\"data\": \"$(printf 'order 42' | base64)\"}]}"
curl -k -X POST $P/subscriptions/orders-worker:pull -H 'Content-Type: application/json' -d '{"maxMessages": 1}'

S=https://storage.hangar.localhost:8443
curl -k -X POST "$S/storage/v1/b?project=hangar-lab" -H 'Content-Type: application/json' -d '{"name": "invoices"}'
curl -k -X POST "$S/upload/storage/v1/b/invoices/o?uploadType=media&name=2026/10/inv-1.txt" \
  -H 'Content-Type: text/plain' --data-binary 'invoice 1'
curl -kL "$S/storage/v1/b/invoices/o/2026%2F10%2Finv-1.txt?alt=media"

Q=https://bigquery.hangar.localhost:8443/bigquery/v2/projects/hangar-lab
curl -k -X POST $Q/datasets -H 'Content-Type: application/json' \
  -d '{"datasetReference": {"projectId": "hangar-lab", "datasetId": "sales"}}'
curl -k -X POST $Q/queries -H 'Content-Type: application/json' \
  -d '{"query": "SELECT 40 + 2 AS answer", "useLegacySql": false}'
```

## Equivalents

| Google Cloud | In the lab |
|---|---|
| Cloud Run services, revisions, traffic splits | Knative Serving with Kourier |
| Cloud Run URLs with managed TLS | `https://<service>-<namespace>.<domain>` with the lab CA |
| Artifact Registry | The local registry `localhost:5001`, plus pull-through caches for gcr.io and others |
| Secret Manager | Kubernetes Secrets, or OpenBao with External Secrets ([security](security.md)) |
| Cloud SQL, Memorystore | CloudNativePG and Valkey ([databases](databases.md)) |
| Pub/Sub, Firestore, Spanner, Cloud Storage, BigQuery | The emulators |
| Config Connector | Crossplane ([infrastructure as code](infrastructure-as-code.md)) |

## Coming later

`hangar cloudrun promote` will deploy a lab service to real Cloud Run (with a
dry-run diff and confirmation), the way back from the lab to Google Cloud.
See the [roadmap](../roadmap.md).
