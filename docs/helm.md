# Helm installation

Route Minecraft connections to existing Kubernetes Services. The operator and the QuMine server image are optional. Gateway reports activity when requested. QuMine Operator can manage routes and use wake requests to start a world.

## Install

Use Kubernetes 1.35+, Helm 3.8+ and kubectl. The default Service can create a public, billable LoadBalancer. The chart sets `gateway.allowedNamespaces.from=All` on every listener. Gateway API defaults to `Same` when that policy is omitted. Use `ClusterIP` for internal access and a namespace selector on shared clusters.

Follow the [quickstart](quickstart.md) to check the upstream GatewayClass and Gateway CRDs and install an internal Service. Helm installs the MinecraftRoute CRD, creates the GatewayClass and the Gateway named `minecraft`, and deploys the gateway Pods and Service. For a separate image pull, see [the latest stable release](#choosing-a-release).

To [explain a hostname](reference.md#explain-a-hostname), pass the release namespace and Gateway name to the [diagnostics CLI](releases.md#install-the-diagnostics-cli), for example `qumine-gateway explain localhost --gateway qumine-system/minecraft --bedrock-enabled=false` for the Java quickstart. Add `--replicas --lease-namespace qumine-system` for optional Lease evidence, substituting the Helm release namespace.

## Public access

By default all namespaces can attach routes. On a shared cluster, have the cluster administrator label the namespaces allowed to publish routes. Reserve permission to change that label for administrators. The selector applies to Java, Bedrock and voice.

This example publishes the internal quickstart on a load balancer and allows the `games` namespace. Download the [shared values file](../config/samples/shared-values.yaml) as `shared-values.yaml` before running the commands. For an internal installation, use the same file with `--set service.type=ClusterIP` and skip DNS. Check existing namespace labels before adding one. For an existing release, merge the selector into your current values file so you retain your other settings.

```sh
kubectl label namespace games qumine.io/minecraft=true
helm upgrade --install edge \
  oci://ghcr.io/qumine/charts/qumine-gateway \
  -n qumine-system --create-namespace \
  -f shared-values.yaml \
  --set service.type=LoadBalancer
kubectl -n qumine-system get service edge-gateway
```

Use the **EXTERNAL-IP** address for DNS. To serve another Gateway, choose another Helm release and Gateway name, then set `gateway.createClass=false` to reuse the class.

## Rolling updates

Readiness fails on the first unsuccessful five-second probe. Liveness is independent. Measure how quickly your load balancer stops sending new connections to a terminating Pod. Set `preStopSeconds` to cover that delay (default 5). Test new joins and held transfers during a rolling update with two Java replicas. For [route programming status](status.md#replica-readiness) across Java replicas, finish upgrading every Pod. Older Pods do not report open listener ports. Replicas in the same scope share [activity during partial status failures](status.md#counters) through existing Leases without extra chart settings.

Sessions drain for 30 seconds by default. To extend this, use `extraArgs: ["--shutdown-timeout=60s"]`. The chart accepts whole hours, minutes and seconds, including `1m30s`. It reserves the preStop delay, the longer of the drain or the 10-second pending wake interval, and another 10 seconds for Lease release and final activity writes. The minimum Pod grace period is 45 seconds. A 60-second drain with the default preStop delay gets 75 seconds.

## Connect a Service

Create each `MinecraftRoute` in the namespace of its backend Service. Follow the [local example](quickstart.md#2-route-your-first-connection) or [route two public hostnames](routing.md).

For operator-managed servers, use the class's gateway exposure instead of writing this route yourself. The gateway watches Services and EndpointSlices directly. If the operator goes offline, existing routes still work with ready backends. Waking a sleeping backend waits for the operator to resume.

## Java client versions

The chart needs no per-version settings. A ready backend receives the original Java handshake. Starting with [Java 26.4](https://www.minecraft.net/en-us/article/minecraft-java-edition-26-4), match the primary hostname before `?` in `spec.hostnames`. For an SRV redirect, this is the resolved target. The `_o` origin and `_id` properties do not select a route.

## Incoming PROXY v2

If a TCP load balancer sends PROXY v2, list its **immediate peer addresses as seen by the Pod**. Replace these example networks with the narrowest ranges dedicated to those proxies.

```yaml
extraArgs:
  - --java-proxy-v2-trusted-cidrs=192.0.2.7/32,2001:db8::7/128
```

This requires a TCP PROXY v2 header on **every Java connection**. Direct clients and plain port forwards will fail. Coordinate the change with the load balancer and use a separate deployment for direct players. Bedrock and voice are unchanged.

Anyone connecting from a trusted address can assert a player IP. Restrict access to the proxies and check for source NAT before enabling this setting. If direct clients appear under the same node address as the proxy, keep the feature disabled until you can distinguish them. Omit the flag to restore plain Java connections.

## Java admission limits

Each replica accepts up to 1,024 pending Java connections by default. To reserve hold capacity for other worlds, set a per-route limit below the replica total (1,000 by default). For example, add these [flags](flags.md#connections-and-shutdown) to your values.

```yaml
extraArgs:
  - --max-pending-connections=1024
  - --max-held-connections-per-route=250
```

The optional `--max-held-connections-per-ip` counts the PROXY source IP when enabled and otherwise the TCP peer across routes. Leave it at zero if a proxy or load balancer hides player addresses. Allow room for multiple players sharing an address when enabling it. Both narrower hold limits default to zero (disabled).

For manually managed MinecraftRoutes, upgrade the CRD before configuring [unavailable messages, Java icons and capacity, and Bedrock version hints](routes.md#unavailable-response). These settings require no Server image changes. For routes managed by QuMine Operator, configure sleeping, starting and stopped messages through the Operator’s class settings.

To [hold players during startup](hold.md#who-is-held) on a manually managed route, set `spec.unavailable.holdTimeout` and enable `accepts-transfers=true` on the backend. Set `spec.unavailable.wakeOnJoin=true` if a controller should start the server. An unrecognized protocol can request a wake and receive the reconnect message.

## Monitoring

Scrape each Pod on the named `metrics` port. Use [Prometheus or VictoriaMetrics discovery](monitoring.md#discovery) or supply `podAnnotations` for an existing annotation-based job. The game Service does not expose the metrics or probe ports. See the [Grafana dashboard and Prometheus alerts](monitoring.md#dashboard-and-alerts). On shared clusters, [restrict access to collectors](monitoring.md#shared-cluster-access).

## Shared voice

Set `voiceChat.enabled=true` to open the optional `voice` listener and Service port `voiceChat.port` (UDP 24454). Use an address that preserves the client's source tuple across replicas. Backends require the private agent bridge and an upgraded route CRD. Check attachment with [`qumine-gateway explain HOST --protocol voice --port PORT`](reference.md) using the configured listener port. See [installation, limits and rollback](voice.md).

## Separate Java and Bedrock releases

Keep Java on two or more replicas while Bedrock uses one. For a combined Gateway, leave `gateway.javaEnabled=true` (the default) and follow [Bedrock setup](#bedrock-and-upgrades). Simple Voice Chat belongs on the Java release.

Check that `helm show values oci://ghcr.io/qumine/charts/qumine-gateway` lists `gateway.javaEnabled` before installing. Older charts silently ignore the setting and expose Java.

The following example requests two LoadBalancers. Reserve a reachable address for Bedrock with your provider and replace `192.0.2.5` below. Advertising an address does not allocate it. Apply the [namespace restrictions](#public-access) to both releases on shared clusters.

```sh
chart=oci://ghcr.io/qumine/charts/qumine-gateway
helm install java "$chart" -n qumine-system --create-namespace \
  --set gateway.name=minecraft-java
helm install bedrock "$chart" -n qumine-system \
  --set gateway.name=minecraft-bedrock,gateway.createClass=false \
  --set gateway.javaEnabled=false,bedrock.enabled=true,replicaCount=1 \
  --set 'bedrock.advertiseAddresses[0]=192.0.2.5'
```

Use distinct release and Gateway names. Here Java owns the shared `qumine-minecraft` GatewayClass. Keep that release installed while Bedrock depends on it, or manage the class separately and set `gateway.createClass=false` on both from the start.

| DNS name | Service and public ports | Route parent in `qumine-system` | `sectionName` |
| --- | --- | --- | --- |
| `play.example.org` | `java-gateway` TCP 25565 | `minecraft-java` | `java` |
| `bedrock.example.org` | `bedrock-gateway` TCP and UDP 19132 | `minecraft-bedrock` | `bedrock` |

Point each hostname at its own Service address and use it in the corresponding MinecraftRoute. DNS address records cannot select an IP by port. For one hostname, use a shared frontend that forwards each port and protocol to the correct Service. Keep both Bedrock protocols on the same replica. Adapt the [route examples](bedrock.md) to these parents and keep backend ports aligned with the ready Service endpoints.

## Bedrock and upgrades

Bedrock is opt-in. Use `bedrock.enabled=true`, `replicaCount=1` and `bedrock.advertiseAddresses` with the numeric public IPs. The chart uses Recreate for this mode because TCP and UDP must reach the same replica. Use [a native Bedrock or cross-play route](bedrock.md) and choose a shared TCP and UDP listener with `bedrock.port` (default 19132). Choose 1024 through 65535, distinct from Java, voice, metrics and probes.

If an external router forwards UDP 30132 to the Service on UDP 19132, set `bedrock.advertisePort=30132` and keep TCP signaling on 19132. Configure forwarding separately for every advertised IP. This setting changes only the ICE candidates in SDP answers. The Service, Pod sockets and route backend ports stay unchanged. The default value of 0 advertises the listener port.

```yaml
replicaCount: 1
bedrock:
  enabled: true
  advertiseAddresses: ["192.0.2.10"]
  joinWaitTimeout: 0s
  wakePolicy: OnJoin
  tlsSecretName: minecraft-tls
```

Replace the example IP with the actual reachable UDP address. For HTTPS, mount a TLS Secret from the release namespace covering all the Bedrock hostnames. The listener reloads certificate changes. Omit the secret for HTTP. Leave Gateway API listener TLS fields unset. The TLS setting is shared by all Bedrock listeners in the process.

`OnJoin` wakes on a join attempt, `OnDiscovery` also wakes on a list refresh, and `Disabled` suppresses both. Wake still requires the route to set `unavailable.wakeOnJoin`. Routes can restrict these triggers with `spec.unavailable.bedrockWakePolicy`. To allow a [join POST to wait for startup](bedrock.md#wait-for-startup), set `bedrock.joinWaitTimeout` to a positive duration up to 30s and configure the route timeout. Zero disables waiting. Players may need to retry after startup.

Before an upgrade, [review and update the MinecraftRoute CRD](upgrades.md) separately. For routes shared by separate Java and Bedrock Gateways, upgrade both deployments before relying on [per-Gateway activity reports](status.md#counters). Helm retains the CRD on uninstall. Leave the shared Gateway API CRDs in place.

## Choosing a release

For the [latest stable release](https://github.com/qumine/gateway/releases/latest), use the OCI chart address without `--version`. Helm selects the highest stable semantic version. Only container images have a `latest` tag.

```sh
helm show chart oci://ghcr.io/qumine/charts/qumine-gateway
docker pull ghcr.io/qumine/gateway:latest
```

These commands inspect the chart and pull the image independently. Helm installs the versioned image matching the chart's `appVersion` by default. For repeatable deployments, keep that pairing and pin the reviewed chart version during [upgrades](upgrades.md).

To follow the newest stable image at container startup, add `--set image.tag=latest --set image.pullPolicy=Always` to the Helm command. A registry change does not restart running Pods. Check chart and CRD compatibility before restarting with a moving tag.

The separate `ghcr.io/qumine/gateway:main` image tracks development builds. Check `/gateway --version` for the source commit.

The image runs `/gateway` as `65532:65532` on Chainguard Static. The chart uses a read-only root filesystem and drops all Linux capabilities. Use absolute paths for custom mounts. The image has no shell or time zone database.

The chart uses the cluster CA mounted with the Pod's service account. If you supply a custom kubeconfig that relies on system trust, check that Chainguard's CA bundle trusts the API server or specify the cluster CA in the kubeconfig.

## Registry access

The quickstart uses the OCI chart and image from the same release. Public packages need no login. For private packages, [sign Helm in to ghcr.io](https://helm.sh/docs/topics/registries/) and ensure your cluster can pull the image separately. A Helm login applies to your workstation only.

To use an existing pull Secret in the release namespace, add `--set 'imagePullSecrets[0].name=ghcr-pull'` to the install command. For custom images, set `image.repository` and `image.tag`. See the [Helm values reference](https://gateway.qumine.io/docs/values/) or [download the defaults](https://gateway.qumine.io/downloads/values.yaml).
