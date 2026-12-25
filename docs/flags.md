# Gateway command-line flags

The image starts `/gateway`. Helm sets the Gateway scope and supplies additional flags through `extraArgs`. A later occurrence overrides an earlier one. Use `--help` for usage and `--version` to print the build version and exit.

Use [`gateway explain HOST`](reference.md#explain-a-hostname) for a read-only routing prediction. Run `gateway explain --help` for its separate flags.

## Scope and replica leases

| Flag | Default | Meaning |
|---|---|---|
| `--gateway` | (all) | Serve only `<namespace>/<name>`. The normal setup is one Deployment per Gateway. Without it, the process serves every Gateway of its classes. Do not mix both setups for the same Gateway |
| `--bind-address` | all addresses | IP that listener sockets bind to. Must be an IP address |
| `--lease-namespace` | `$POD_NAMESPACE`, else `qumine-system` | Namespace of the replica and election Leases |
| `--replica-name` | `$POD_NAME`, else hostname | Replica identity. `$POD_UID` makes the Pod own its Lease unless this or `--lease-namespace` differs from the Pod's own name or namespace. A Lease without an owner stays behind if the replica crashes |
| `--replica-lease-duration` / `--replica-lease-renew-interval` | 20s / 5s | Replica liveness (the interval must be positive, the duration at least 3s and 3 renew intervals) |
| `--leader-elect` | true | Elect a status writer. Disable only for a single replica. |
| `--leader-elect-lease-duration` | 15s | Must exceed the renew deadline. |
| `--leader-elect-renew-deadline` | 10s | Must exceed 1.2 times the retry period. |
| `--leader-elect-retry-period` | 2s | Positive delay between election attempts. |

## Connections and shutdown

| Flag | Default | Meaning |
| --- | --- | --- |
| `--java-proxy-v2-trusted-cidrs` | unset | Require incoming PROXY v2 on all Java listeners. Comma-separated IPv4 or IPv6 network CIDRs of trusted TCP peers. The last occurrence replaces the entire list. Empty entries, host bits, mapped IPv6 prefixes and /0 are rejected |
| `--handshake-timeout` | 10s | Time to send the handshake, and for unavailable routes to finish the status exchange. Must be positive |
| `--backend-dial-timeout` | 5s | Per endpoint. Must be positive |
| `--shutdown-timeout` | 30s | Positive session drain time. Budget the preStop delay (5s by default), the longer of the drain or a 10s pending wake, and 10s for Lease release and final activity writes. Keep at least 45s of Pod grace. [Helm derives this budget](helm.md#rolling-updates). In raw manifests, adjust `terminationGracePeriodSeconds` when changing either delay. |
| `--max-pending-connections` | 1024 | Concurrent Java handshakes and dials per replica, including hold probes. Must be positive |
| `--max-held-connections-per-ip` | 0 | Concurrent holds per client IP (PROXY source when enabled) across all routes on a replica. Zero disables this limit |
| `--max-held-connections-per-route` | 0 | Concurrent holds per MinecraftRoute UID across all its hostnames on a replica. Zero disables this limit |
| `--max-held-connections` | 1000 | Joining players one replica holds at once (routes with `unavailable.holdTimeout`). Must be positive |

## Bedrock

| Flag | Default | Meaning |
| --- | --- | --- |
| `--bedrock-advertise-addresses` | (none) | Comma-separated public IPs for Bedrock. Supply up to 16 unique unicast addresses without zones. An empty list leaves the listener at `UnsupportedAddress`. Each occurrence replaces the list. |
| `--bedrock-advertise-port` | 0 | Public UDP port in SDP answers for all Bedrock listeners and addresses. Set 1 through 65535 to override each listener’s port. Zero uses the listener port. |
| `--bedrock-join-wait-timeout` | 0s | Cap on route-requested waits for Bedrock readiness after wake. Zero disables waiting. Maximum 30s. |
| `--bedrock-wake-policy` | OnJoin | `OnJoin` wakes on POST. `OnDiscovery` also wakes on GET. `Disabled` suppresses all Bedrock wakes. |
| `--bedrock-tls-dir` | (none) | Directory with `tls.crt` and `tls.key` for HTTPS signaling, such as a mounted TLS Secret. |
| `--bedrock-max-sessions` | 10000 | Bedrock media sessions one replica relays at once, joins waiting for their first datagram included. Further joins get `503`. Must be positive |
| `--bedrock-max-sessions-per-ip` | 8 | Bedrock media sessions of one client IP on a replica, counted like `--bedrock-max-sessions`. The IP is the source of the join request. Raise it when a proxy or load balancer in front hides the players' addresses, since they then share one budget. Must be positive |

## Diagnostics and API access

| Flag | Default | Meaning |
| --- | --- | --- |
| `--metrics-bind-address`, `--health-probe-bind-address` | `:8080`, `:8081` | `/metrics`, `/healthz`, `/readyz` |
| `--kubeconfig` | automatic | Path to a Kubernetes client configuration. In the cluster, use the mounted ServiceAccount credentials. |
| `--zap-devel` | false | Use console output, debug logging and stack traces from warning. |
| `--zap-encoder` | json | `json` or `console` |
| `--zap-log-level` | info | `debug`, `info`, `error`, `panic` or a positive Kubernetes verbosity level |
| `--zap-stacktrace-level` | error | `info`, `error` or `panic` |
| `--zap-time-encoding` | RFC 3339 | `epoch`, `millis`, `nanos`, `iso8601`, `rfc3339` or `rfc3339nano` |

Invalid flag values exit with code 2. Keep probes and metrics on different ports, separate from public TCP listeners. Set `--metrics-bind-address=0` to disable metrics. See [logging and collection](monitoring.md).
