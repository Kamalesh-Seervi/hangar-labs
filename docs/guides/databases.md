# Databases: PostgreSQL and Valkey

The `data` profile runs the databases most services need, managed the way
platform teams run them on Kubernetes:

| Module | What you get | Cloud equivalent |
|---|---|---|
| `cloudnative-pg` | The CloudNativePG operator | Cloud SQL's control plane |
| `postgres` | PostgreSQL 18 cluster `pg` in namespace `data`, database `app` owned by `app` | Cloud SQL for PostgreSQL |
| `valkey` | Valkey 9 (Redis compatible) in namespace `data`, password protected | Memorystore for Valkey/Redis |
| `pgweb` | Web console for the `app` database at `https://db.hangar.localhost:8443` | Cloud SQL Studio |

```yaml
spec:
  profiles: [data]
```

## Connect

| From | PostgreSQL | Valkey |
|---|---|---|
| Workloads in the `data` namespace | Secret `pg-app`: keys `uri`, `host`, `port`, `dbname`, `user`, `password`, `jdbc-uri` | Secret `valkey`, key `password`; host `valkey.data.svc:6379` |
| Workloads in other namespaces | Copy the Secret (or sync it with [External Secrets](security.md)); key `fqdn-uri` has the fully qualified host | Same, host `valkey.data.svc.cluster.local` |
| Your machine | `kubectl -n data port-forward svc/pg-rw 5432` | `kubectl -n data port-forward svc/valkey 6379` |
| Your browser | pgweb: `hangar creds pgweb` | |

CloudNativePG creates three Services per cluster: `pg-rw` (the primary, for
writes), `pg-ro` (replicas only) and `pg-r` (any instance). With the default
single instance, `pg-ro` has no endpoints, by design.

The superuser's credentials are in the Secret `pg-superuser`:

```sh
kubectl -n data port-forward svc/pg-rw 5432 &
PGPASSWORD=$(kubectl -n data get secret pg-superuser -o jsonpath='{.data.password}' | base64 -d) \
  psql -h localhost -U postgres app
```

## Examples

All in [examples/data](../examples/data):

| File | Shows |
|---|---|
| [psql-job.yaml](../examples/data/psql-job.yaml) | A Job that reads the connection URI from `pg-app` and runs SQL |
| [database.yaml](../examples/data/database.yaml) | A second database created declaratively with a CloudNativePG `Database` resource |
| [valkey-client.yaml](../examples/data/valkey-client.yaml) | `valkey-cli` authenticating from the Secret |
| [ha-cluster.yaml](../examples/data/ha-cluster.yaml) | A three-instance cluster with synchronous replication and PgBouncer |

```sh
kubectl -n data apply -f docs/examples/data/psql-job.yaml
kubectl -n data logs job/psql
```

```text
 orders |                                                         version
--------+--------------------------------------------------------------------------------------------------------------------------
      2 | PostgreSQL 18.6 (Debian 18.6-1.pgdg13+2) on aarch64-unknown-linux-gnu, compiled by gcc (Debian 14.2.0-19) 14.2.0, 64-bit
```

## Practice a failover

The HA example turns the lab into a place to rehearse what you would do
during a Cloud SQL or Crunchy/EDB incident:

```sh
kubectl create namespace pg-ha
kubectl -n pg-ha apply -f docs/examples/data/ha-cluster.yaml
kubectl -n pg-ha get cluster shop -w          # wait for "Cluster in healthy state" with 3 ready
kubectl -n pg-ha delete pod shop-1            # kill the primary
kubectl -n pg-ha get cluster shop             # a replica is promoted: PRIMARY shop-2
```

The [`kubectl cnpg` plugin](https://cloudnative-pg.io/documentation/current/kubectl-plugin/)
(`brew install kubectl-cnpg`) shows replication status, and promotes or
restarts instances: `kubectl cnpg -n pg-ha status shop`.

## Tune or disable

Leave out parts you don't need through the blueprint:

```yaml
spec:
  profiles: [data]
  modules:
    pgweb: {enabled: false}     # no web console
    valkey: {enabled: false}    # PostgreSQL only
```

The `pg` cluster itself is fixed at one instance to stay small. For other
shapes (more instances, more storage, PostgreSQL settings), apply your own
`Cluster` like the HA example; the operator manages any number of clusters.

## Coming later

Backups to S3-compatible storage (SeaweedFS) with point-in-time recovery,
`hangar snapshot` for whole-lab snapshots, and Kafka (Strimzi) are on the
[roadmap](../roadmap.md).
