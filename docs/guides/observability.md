# Observability: Prometheus, Grafana, Loki, Tempo and OpenTelemetry

The `observability` profile is the LGTM stack wired together, the open-source
counterpart of OpenShift Monitoring, Logging and distributed tracing (or
Google Cloud's Managed Prometheus, Cloud Logging and Cloud Trace):

| Component | What it does | URL | Login |
|---|---|---|---|
| Prometheus | Metrics: every pod, node and the Kubernetes API, plus your ServiceMonitors | `https://prometheus.hangar.localhost:8443` | none |
| Alertmanager | Routes alerts from Prometheus rules | `https://alertmanager.hangar.localhost:8443` | none |
| Grafana | Dashboards and Explore over all three signals | `https://grafana.hangar.localhost:8443` | `hangar creds grafana` |
| Loki | Logs: every container's output, plus OTLP logs | via Grafana | |
| Tempo | Traces sent with OTLP | via Grafana | |
| OpenTelemetry Collector | Receives OTLP on every node and tails container logs | in-cluster | |

```yaml
spec:
  profiles: [observability]
```

It is also where hangar's AIOps reads metrics for anomaly detection and
memory forecasts; see [AIOps](aiops.md).

## What is collected without any setup

- **Metrics** of nodes, pods, containers and Kubernetes objects
  (kube-state-metrics), scraped every 30 seconds and kept for 2 days (at most
  3 GB).
- **Logs** of every container on every node: the collector tails them and
  sends them to Loki with labels such as `k8s_namespace_name`,
  `k8s_pod_name`, `k8s_deployment_name` and `service_name`. Logs are kept 72
  hours.
- **Grafana** comes with the Prometheus, Loki and Tempo data sources and the
  standard Kubernetes dashboards. Traces link to the logs of the same time
  and service.

## Scrape your application

Prometheus picks up ServiceMonitors, PodMonitors, Probes and PrometheusRules
from **every namespace** with no special labels:

```sh
kubectl -n shop apply -f docs/examples/observability/servicemonitor.yaml
kubectl -n shop apply -f docs/examples/observability/prometheusrule.yaml
```

Check the target under *Status → Targets* in Prometheus, and the rules under
*Alerts*. [servicemonitor.yaml](../examples/observability/servicemonitor.yaml)
scrapes the GitOps guide's `shop` app;
[prometheusrule.yaml](../examples/observability/prometheusrule.yaml) alerts when
it is down or slow.

## Dashboards as code

Grafana loads dashboards from ConfigMaps labeled `grafana_dashboard: "1"` in
any namespace, so dashboards can live in Git with the app:

```sh
kubectl -n shop apply -f docs/examples/observability/grafana-dashboard.yaml
open https://grafana.hangar.localhost:8443/d/shop-overview
```

## Send traces, metrics and logs with OpenTelemetry

The collector runs on every node and listens for OTLP on the node's ports
4317 (gRPC) and 4318 (HTTP). Point an instrumented app at its own node:

```yaml
env:
  - name: HOST_IP
    valueFrom:
      fieldRef: {fieldPath: status.hostIP}
  - name: OTEL_EXPORTER_OTLP_ENDPOINT
    value: http://$(HOST_IP):4318
  - name: OTEL_SERVICE_NAME
    value: checkout
```

The collector adds Kubernetes metadata and forwards traces to Tempo, logs to
Loki and metrics to Prometheus (remote write).

To see data flowing without an instrumented app, run
[telemetrygen.yaml](../examples/observability/telemetrygen.yaml), which sends
two minutes of synthetic traces and logs:

```sh
kubectl create namespace otel-demo
kubectl -n otel-demo apply -f docs/examples/observability/telemetrygen.yaml
```

Then, in Grafana's Explore: Tempo, *Search*, `service.name = telemetrygen-demo`;
and Loki, `{service_name="telemetrygen-demo"}`.

## Useful queries

| Question | Query |
|---|---|
| Which pods restarted in the last hour? (PromQL) | `increase(kube_pod_container_status_restarts_total[1h]) > 0` |
| Memory use against the limit (PromQL) | `container_memory_working_set_bytes{container!=""} / on(namespace,pod,container) kube_pod_container_resource_limits{resource="memory"}` |
| CPU throttling (PromQL) | `rate(container_cpu_cfs_throttled_periods_total[5m]) / rate(container_cpu_cfs_periods_total[5m])` |
| Errors in a namespace (LogQL) | `{k8s_namespace_name="shop"} \|= "error"` |
| Error rate per pod (LogQL) | `sum by (k8s_pod_name) (rate({k8s_namespace_name="shop"} \|= "error" [5m]))` |

## OpenShift equivalents

| OpenShift | In the lab |
|---|---|
| Cluster monitoring and user workload monitoring | One Prometheus that scrapes both |
| `ServiceMonitor` in a project with user workload monitoring enabled | `ServiceMonitor` in any namespace |
| OpenShift Logging with LokiStack | Loki with the collector's log tailing |
| Distributed tracing (Tempo) and the Red Hat build of OpenTelemetry | Tempo and the OpenTelemetry Collector |
| The console's *Observe* section | Grafana |
