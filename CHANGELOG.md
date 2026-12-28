# QuMine Gateway changelog

Changes are grouped by release, newest first. Upgrade notes call out steps for existing installations.

## Unreleased

### Changed

- The MinecraftRoute CRD explains `proxyProtocol`, `javaIcon`, `javaMaxPlayers` and the entries in `gatewayReports` more clearly, for example in `kubectl explain`. Only descriptions change.

## 0.6.0 — 2026-12-27

### Added

- Players on Minecraft 1.3 to 1.6 can join. Gateway routes them by the hostname they typed, wakes a sleeping server and counts their sessions. It used to close these connections.
- The server list of Minecraft 1.5 and earlier shows `Join to play` for every server. Its ping names no hostname, so the real status can't be shown. It used to show the server as unreachable.

### Fixed

- A long message no longer breaks the server list of Minecraft 1.6. Those clients reject an answer over 256 characters, so Gateway shortens the message.

### Upgrade notes

- No chart value, CRD or permission changes since 0.5.1. A rolling upgrade keeps existing connections, as usual.
- In `connections_total`, pings without a hostname now count as `legacy_answered` instead of `closed`.

## 0.5.1 — 2026-12-25

### Changed

- The gateway Role no longer grants `patch` on Leases, which no release has used.

### Fixed

- Shared voice keeps working on a stopping replica until its last Java session ends. It used to go silent at once for players whose voice traffic still reached that replica.
- A Bedrock join whose offer stalls or arrives incomplete now gets a `400` instead of an empty `200`.
- A replica started with a custom `--replica-name` or `--lease-namespace` keeps its Lease. Kubernetes used to delete it repeatedly, which stopped new connections each time.
- The debug line `no route` now names the hostname the Java player asked for, without its connection properties.
- The Service no longer sets `sessionAffinity: ClientIP`, which the AWS cloud provider refuses for a LoadBalancer. Connections from one client address can now reach different replicas. Held-connection limits per IP still apply per replica.

### Upgrade notes

- No chart value changes since 0.5.0. The MinecraftRoute CRD changes only a description.
- Replicas still on 0.5.0 go silent for shared voice as they stop, so the upgrade itself can interrupt voice once.

## 0.5.0 — 2026-12-23

### Added

- Set [`--bedrock-max-sessions-per-ip`](docs/flags.md) when a proxy or load balancer hides Bedrock players' addresses. The default stays 8.

### Upgrade notes

- No CRD or value changes since 0.4.0. The Bedrock session limit per client IP stays 8 unless you raise it.

## 0.4.0 — 2026-12-21

### Activity reporting

- MinecraftRoutes with multiple distinct Gateway parents now track [heartbeats per Gateway](docs/status.md#counters) in `status.activity.gatewayReports`. [Upgrade the CRD](docs/upgrades.md) and all reporting deployments before relying on this field. Single-Gateway routes keep their existing counters.

### Added

- Set `gateway.javaEnabled=false` for a [Bedrock-only Helm release](docs/helm.md#separate-java-and-bedrock-releases) while keeping Java on a separate, independently scaled Gateway.
- [Monitoring](docs/monitoring.md) now shows the number and oldest age of pending route acknowledgements. Example alerts cover stalled acknowledgements and listener bind failures.
- Check Simple Voice Chat listener attachment and bridge readiness with [`explain HOST --protocol voice`](docs/reference.md). [Example alerts](docs/monitoring.md) flag sustained subscription failures and registration misses.
- [Gateway explain](docs/reference.md#explain-a-hostname) supports `--output json` and optional `--replicas` evidence for route watermarks and listener ports.
- Bedrock routes can restrict wake triggers and [wait briefly for startup](docs/bedrock.md#wait-for-startup) on a join POST. Waiting defaults to off. [Upgrade the MinecraftRoute CRD](docs/upgrades.md) before using the new fields. Relay drops now have a counter by reason.
- Run `qumine-gateway explain HOST` on Linux, macOS or Windows, including as a [kubectl plugin](docs/releases.md#install-the-diagnostics-cli). Release archives include SHA-256 checksums and signed build provenance.
- Release drafts now include an attested `digests.txt` for both Gateway image tags so maintainers can [resume publication](docs/maintainers/publishing.md#resume-an-interrupted-publication) with the original artifacts.

### Performance

- Gateway reuses validation results for unchanged Java server icons, reducing CPU and memory allocations when routes or endpoints change.

### Upgrade notes

- [Apply the MinecraftRoute CRD before upgrading Gateway](docs/upgrades.md). Helm skips existing CRDs on upgrade. Existing routes need no edits.
- Java stays enabled and Bedrock join waiting stays off by default. Waiting needs both a positive Helm `bedrock.joinWaitTimeout` and a route timeout. It has not been tested with real Bedrock clients yet.
- Bedrock still requires one replica. To scale Java, use [separate releases](docs/helm.md#separate-java-and-bedrock-releases).

## 0.3.1 — 2026-12-21

### Fixed

- [Route status](docs/status.md) now reflects listener bind failures and recovery on live peer replicas in the same Gateway scope. A route can recover without a spec change. Unaffected listeners continue serving players.

### Upgrade notes

- Upgrade every Gateway replica before relying on cross-replica listener status. Older replicas still acknowledge route generations but do not report their open ports. Gateway listener conditions continue to describe the elected writer’s sockets.
- The MinecraftRoute CRD is unchanged from 0.3.0. If upgrading from 0.2.0 or earlier, follow the [CRD upgrade instructions](docs/upgrades.md) first.

## 0.3.0 — 2026-12-21

### Added

- Customize [unavailable responses](docs/routes.md#unavailable-response) with a Java server icon and capacity, sleeping and startup text for wake-enabled joins, and a Bedrock version and protocol before the first live status.
- [Monitor backend TCP dials, Java handshake results by intent and route acknowledgement time](docs/monitoring.md) with an importable Grafana dashboard and example Prometheus alerts.
- [Accept PROXY v2 from trusted TCP proxies](docs/helm.md#incoming-proxy-v2) on Java listeners. This opt-in setting preserves player addresses for hold limits and backend PROXY v2 headers.
- [Configure the Bedrock listener port and advertise a separate public UDP port](docs/helm.md#bedrock-and-upgrades) for external port forwarding. By default, Helm uses 19132 for both.

### Fixed

- Each replica now [reports activity](docs/status.md#counters) as soon as its first session counts, so a busy world no longer appears idle until the next reporting interval.
- When one replica can renew its Lease but cannot write route counters, peers in the same Gateway scope now [report its counted sessions](docs/status.md#counters). This requires a working Lease watch and a peer that can write status.

### Upgrade notes

- [Apply the MinecraftRoute CRD before upgrading Gateway](docs/upgrades.md). Helm skips existing CRDs on upgrade. Existing routes need no edits. Use the new display fields on manually managed routes. Configure Operator-managed world messages through the Operator.
- Incoming PROXY v2 is disabled by default. Enabling it requires a header from a trusted peer on every Java connection, including health checks that use the game protocol. Use a separate Gateway deployment for direct Java clients and plain port forwards.
- Bedrock still requires one replica. If you override the advertised UDP port, configure external forwarding to the listener separately.

## 0.2.0 — 2026-12-21

### Added

- [Explain a Java or Bedrock hostname](docs/reference.md#explain-a-hostname) with `gateway explain HOST`. Check routing, endpoint readiness and drain acknowledgement without joining or waking a world.
- MinecraftRoute parents report [backend availability](docs/status.md#backend-availability) independently for Java, Bedrock and voice. Continue to wait for `Programmed` at the current generation when draining.
- [Configure optional Java hold limits](docs/helm.md) per route or peer IP and [monitor refusals](docs/monitoring.md). Both limits are disabled by default.

### Performance and fixes

- Java players waiting for the same route and endpoints now share readiness checks on each replica, reducing connection attempts during startup.
- Pending Bedrock joins can no longer start media sessions after a route drains, changes ownership or loses its ready endpoint pair. Java and Bedrock sockets ignore routes for a different listener protocol when a port is reused.

### Upgrade notes

- [Apply the MinecraftRoute CRD before upgrading Gateway](docs/upgrades.md) to get the Java, Bedrock and Voice columns in `kubectl get mcroute`. Helm skips existing CRDs on upgrade. The route schema is unchanged.
- Each replica now allows 1,024 pending Java handshakes and backend dials by default, including shared readiness probes. At capacity, new connections close before routing. Size `--max-pending-connections` for peak concurrent joins. Established sessions and admitted holds release their pending slots.
- Linux images now use Chainguard Static and its CA bundle. They still run as `65532:65532`. Custom deployments should use absolute paths for mounted files because the working directory is now `/`. If your kubeconfig relies on system trust, check that the new bundle trusts your API server or specify the cluster CA explicitly.

### Documentation and distribution

- Browse guides, operations, reference and project pages separately. [Helm values](https://gateway.qumine.io/docs/values/) now include types, examples and limits. The [voice guide](docs/voice.md) preserves the local quickstart route.
- Stable releases include grouped notes and a short Discord announcement.

## 0.1.0 — 2026-12-20

### Shared voice

- Serve Simple Voice Chat on an optional shared UDP listener. Replicas learn registrations from ready agents, with bounded flows and separate diagnostics. See [voice setup](docs/voice.md).

### Added

- Scrape bounded Bedrock join results, voice subscription failures, wake triggers, serving state, listener bind failures and Java hold durations. See [monitoring and log settings](docs/monitoring.md).
- Route Java connections by handshake hostname and route Bedrock by signaling hostname to a native server or Geyser Standalone. Support optional HTTPS and opaque join IDs. The default wake policy now wakes only on join. Set `bedrock.wakePolicy=OnDiscovery` to retain wake on list refresh.
- Hold Java Edition players through startup on protocols 766–779 (1.20.5 through 26.4.1). Starting with 26.4, Gateway preserves connection properties such as `_id` across transfers.
- Forward compatible Java handshakes regardless of protocol number. Clients without a hold profile can still request a wake and receive the reconnect message.
- Install the gateway separately with Helm. The chart installs the MinecraftRoute CRD and defaults to Java on port 25565.

### Fixed

- Use Go 1.27.5 for release builds and update `golang.org/x/net` to v0.65.0 to address published advisories.
- Bedrock joins using `Expect: 100-continue` now receive the backend’s final answer or rejection. Canceling a signaling request closes the backend connection without requesting a wake.
- Listener conflicts report the occupied port without incorrectly labeling voice traffic as TCP.

### Operational notes

- [Shared-cluster installs](docs/helm.md#public-access) can restrict route attachment and [monitoring access](docs/monitoring.md#shared-cluster-access). Status permissions now use patch only. Update RBAC with the deployment.
- Readiness now fails after one unsuccessful check. Helm budgets termination grace for `preStopSeconds` and the session drain. Set `--shutdown-timeout` overrides in whole hours, minutes or seconds.
- Metrics are served during cache synchronization. Known counters start at zero. Legacy pings that received no reply and failed voice reply writes no longer count as successful responses.
- The binary uses the standard Go and process collectors. Check dashboards that depended on extended runtime metrics. The chart rejects TCP game ports that overlap metrics or probes.
- The Helm chart now requires Kubernetes 1.35 or later. Upgrade older clusters before installing or upgrading the chart.
- For Java 26.4 and 26.4.1 SRV records, route the resolved hostname. Gateway forwards the original address to a ready backend and keeps connection properties out of hostname logs.
- Install the upstream Gateway API CRDs for GatewayClass and Gateway first. The chart creates the resources by default. Bedrock currently requires a single gateway replica and an advertised IP. [Installation guide](docs/helm.md)

### Distribution

- Helm selects the matching versioned image by default. Explicit overrides and pull Secrets are supported. The `latest` image tracks the newest stable release and `main` tracks development builds.
- [Verify the release assets and OCI digests](docs/releases.md#verify-a-release) with GitHub CLI. Published releases are immutable.
