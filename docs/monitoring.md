# Gateway logs and metrics

Scrape each Gateway Pod on its named `metrics` port (HTTP `/metrics`, TCP 8080 by default). Don't scrape through a load balancer: it can switch replicas between scrapes, which makes counters appear to reset. The endpoint has no authentication or TLS, so restrict it to your monitoring network. The game Service does not expose it.

For a local check, forward one Pod's metrics port.

```sh
kubectl -n qumine-system port-forward deployment/edge-gateway 8080:metrics
# In another terminal
curl -fsS http://localhost:8080/metrics | grep '^qumine_gateway_'
```

## Shared cluster access

If your network plugin enforces Kubernetes NetworkPolicy, download the [optional ingress policy](../config/samples/monitoring-policy.yaml) as `monitoring-policy.yaml` and adapt it. It selects all Gateway Pods in `qumine-system`, whether you installed with Helm or manifests. It allows traffic to the Java, Bedrock and voice ports, and lets Pods labeled `qumine.io/scrape=true` in the `monitoring` namespace read metrics. Set that label on your collector's Pod template or replace it with labels the collector already has.

```sh
kubectl apply -f monitoring-policy.yaml
```

The example assumes probes come from the Pod's own node. If your platform probes from elsewhere, allow that source on the named `probes` port. Policies that select the same Pods combine, so review the others too. Check readiness, game traffic and a collector scrape, then confirm an unrelated Pod cannot scrape the same address. Without a collector, disable the endpoint with `--metrics-bind-address=0`.

## Discovery

Use **one** discovery mechanism per collector. This job works with Prometheus and VictoriaMetrics vmagent. Set the namespace and give the collector read access to Pods. The job finds all Gateway releases in that namespace and labels each target with its release. Keep the default `instance` label. The job includes unready Pods so you can see a lost lease or a slow startup.

```yaml
scrape_configs:
  - job_name: qumine-gateway
    kubernetes_sd_configs:
      - role: pod
        namespaces:
          names: [qumine-system]
    relabel_configs:
      - source_labels: [__meta_kubernetes_pod_label_app_kubernetes_io_name, __meta_kubernetes_pod_container_port_name, __meta_kubernetes_pod_phase]
        regex: 'qumine-gateway;metrics;Running'
        action: keep
      - source_labels: [__meta_kubernetes_namespace]
        target_label: namespace
      - source_labels: [__meta_kubernetes_pod_name]
        target_label: pod
      - source_labels: [__meta_kubernetes_pod_label_app_kubernetes_io_instance]
        target_label: release
```

For operator-managed discovery, select Pods labeled `app.kubernetes.io/name: qumine-gateway` and use `podMetricsEndpoints: [{port: metrics, path: /metrics}]` in a [PodMonitor](https://prometheus-operator.dev/docs/api-reference/api/#monitoring.coreos.com/v1.PodMonitor) or [VMPodScrape](https://docs.victoriametrics.com/operator/resources/vmpodscrape/). Make sure the collector selects that monitor. Gateway itself needs no monitoring CRDs.

If you already have a discovery job based on Pod annotations, set these chart values instead.

```yaml
podAnnotations:
  prometheus.io/scrape: "true"
  prometheus.io/port: "8080"
  prometheus.io/path: /metrics
```

To change ports, set `--metrics-bind-address=:PORT` and `--health-probe-bind-address=:PORT` in `extraArgs` with distinct numeric TCP ports. The chart updates the named ports. Update any port annotation yourself. `--metrics-bind-address=0` disables metrics and removes the named port, so omit scrape annotations too. For raw manifests, keep declared ports and flags in sync.

## Reading the signals

`up` only tells you the scrape worked. For each replica, `qumine_gateway_serving` is 1 while its lease permits new connections, and `qumine_gateway_listener_bind_failures` counts ports whose last bind failed. For individual listeners and backends, check the Gateway and MinecraftRoute conditions.

Gateway labels use fixed values. To find a specific route, use the logs or its Kubernetes status. Never add player, hostname, route, connection or voice IDs as time-series labels.

| Metric with prefix `qumine_gateway_` | Interpretation |
| --- | --- |
| `connections_total{result}` | Java connections, including status probes. Results are `proxied`, `unavailable`, `closed`, `no_route`, `malformed`, `refused` and `legacy_answered`. A TCP probe that sends nothing counts as `malformed` once admitted to handshake processing. `legacy_answered` covers legacy pings that Gateway answers itself, including those without a hostname. |
| `java_handshakes_total{intent,result}` | One routing result per admitted Java connection. Intents are `status`, `login`, `transfer`, `legacy` (a server list ping before 1.7) and `unknown` (unreadable or invalid handshake). Joins from 1.3 to 1.6 count as `login`. Results match `connections_total` except for pre-handshake refusals. With [incoming PROXY v2](helm.md#incoming-proxy-v2), untrusted peers and missing or invalid headers count as intent `unknown` and result `malformed`. `proxied` means Gateway rechecked readiness and selected a backend. Replay and authentication can still fail. |
| `backend_dial_duration_seconds{protocol}` | Classic histogram of TCP attempts to a ready Java endpoint (`java`) or Bedrock signaling endpoint (`bedrock`), including retries, failures and Java hold readiness probes. An empty endpoint list records no sample. Excludes UDP, voice, handshake replay and session time. |
| `backend_dial_failures_total{protocol,reason}` | Failed attempts by `timeout`, `canceled` or `error` (other errors including refused connections). A successful retry can follow a failure. Use the dial histogram’s `_count` for all attempts. |
| `route_ack_pending` | Route generations the elected writer has observed that not all replicas have acknowledged yet. Counts only routes in its current snapshot with a numeric version. Other replicas report zero. |
| `route_ack_oldest_pending_seconds` | Time since the writer first observed the oldest pending generation, or zero when none are pending. A newer generation replaces the previous one. A leadership change restarts the clock. |
| `route_ack_duration_seconds` | Classic histogram of the time from the writer first observing a generation until it confirms all live replicas applied it. Includes the initial Lease safety window and excludes the status write. Each writer records a generation once, including existing routes when it takes over. Generations that are still pending or were superseded record no sample. |
| `proxied_connections`, `counted_connections` | Current Java connections and Bedrock sessions, and those counted as activity. Neither is an authenticated player count. |
| `wake_requests_total{trigger}` | Wake requests before Gateway groups them per route, not completed starts. Triggers are `java_login` (including transfers), `bedrock_join` and `bedrock_discovery`. |
| `java_admission_refusals_total{limit}` | `pending` counts sockets refused early (also in `connections_total`). `held`, `held_route` and `held_ip` count refused holds, checked in that order (also in `holds_total`). |
| `held_connections`, `holds_total{outcome}` | Current Java holds and how they ended: `transferred`, `timed_out`, `released`, `shutdown`, `client_left`, `refused` and `malformed`. |
| `hold_duration_seconds` | Classic histogram of Java hold time including login. Excludes refused attempts and malformed transfer targets. |
| `bedrock_joins_total{result}` | Join POSTs that matched a route. Immediate outcomes include `malformed`, `unavailable`, `limited`, `rejected` and `error`. After successful signaling, the UDP outcome is `bound`, `expired`, `stopped` or `unavailable`. `unavailable` here means the route or endpoint pair failed the binding check. `stopped` also covers a relay refusing new joins during drain. Attempts canceled before admission are excluded. |
| `bedrock_udp_drops_total{reason}` | Packets the relay dropped because of client input (`invalid`, `malformed`, `unknown` ICE username), registration state (`stopped`, `unavailable`), the backend path (`dial`, `upstream_write`, `oversized_reply`) or the return path (`client_write`). Excludes loss outside Gateway. |
| `bedrock_pending_joins`, `bedrock_sessions` | Joins waiting for their first UDP binding, and active sessions. Rising `expired` joins can mean a wrong advertised IP or blocked UDP. |
| `voice_packets_total{result}` | Inbound results are `forwarded`, `error`, `malformed`, `unknown`, `ambiguous`, `limited` and `unavailable`. Reply results are `reply`, `reply_error`, `reply_dropped` and `reply_limited`. Success means the socket accepted the write. |
| `voice_subscription_failures_total{stage}` | Interrupted voice subscriptions by stage. Check `connect`, `media`, `read`, `protocol` and `limit` against [bridge setup](voice.md). |
| `voice_subscriptions`, `voice_registrations`, `voice_flows` | Live bridge connections, advertised IDs and recent UDP flows. Each replica learns the same IDs, so don't sum registrations. |
| `status_write_failures_total{kind}` | Failed activity writes (`counters`), status writes by the elected replica (`status`) or informer setup (`watch`). Retries count even when their log messages are suppressed. |

Gateway also exposes the standard Go and process metrics and the status writer’s `workqueue_*` metrics with `name="status"`.

## Dashboard and alerts

Helm does not install the dashboard or the alerts. Both assume the discovery job above, so adapt the job name, grouping labels and thresholds. If several clusters share a data source, add a cluster label to the aggregations.

Download the [Grafana dashboard JSON](../config/monitoring/grafana.json). In Grafana, choose **Dashboards → New → Import**, upload the JSON and select your Prometheus data source. Panels use five-minute rates and show latency percentiles only when events occur.

Save the [example alert rules](../config/monitoring/alerts.yaml) on the Prometheus server. Run `promtool check rules alerts.yaml`, include the file under `rule_files` and reload Prometheus. The rules flag:

- unavailable replicas and repeated dial failures
- completed route acknowledgements that took over one minute, and pending ones older than 60 seconds for one minute
- a replica with failed listener binds for two minutes
- voice problems that last ten minutes: at least five subscription failures per stage in five minutes, or at least 30 packets in five minutes with an `unknown` or `ambiguous` registration, per release and namespace

Raise the acknowledgement thresholds if you use long Leases. To find lagging replicas or missing ports, check [route status](status.md) and [replica evidence](reference.md#explain-a-hostname). The pending age does not cover a status write that stalls after replicas confirm. A target removed from discovery also disappears from `up`.

An idle world can have zero registrations. Unsolicited packets or stale clients can also cause misses, so check live subscriptions on each replica before blaming the bridge.

## Query examples

These expressions work in Prometheus and VictoriaMetrics with the job above. Apply `rate` to each counter before summing across replicas.

```promql
# Reachable replicas currently unable to accept new players
qumine_gateway_serving{job="qumine-gateway"} == 0

# Bedrock clients losing the connection between signaling and UDP
sum by (namespace, release) (rate(qumine_gateway_bedrock_joins_total{job="qumine-gateway",result="expired"}[5m]))

# 95th percentile time spent in an admitted Java hold
histogram_quantile(0.95, sum by (le, namespace, release) (rate(qumine_gateway_hold_duration_seconds_bucket{job="qumine-gateway"}[10m])))

# Backend voice registrations, kept separate per replica
qumine_gateway_voice_registrations{job="qumine-gateway"}
```

## Logs

Gateway writes structured JSON to stderr. Filter by `gateway`, `replica`, `logger` and `level`. A lease lapse or forced shutdown logs a warning. Per-connection details use debug and omit raw ICE fragments and client connection properties.

For temporary troubleshooting, set `extraArgs: ["--zap-log-level=debug"]` with Helm. This keeps JSON and enables Kubernetes verbosity 1. A numeric level selects that Kubernetes verbosity and also enables Gateway debug logging. High verbosity can expose request details, so use it briefly. See the [`--zap-*` flags](flags.md#diagnostics-and-api-access) for console output and stack traces.
