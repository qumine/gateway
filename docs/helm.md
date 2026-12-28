# Helm installation

Gateway routes Minecraft connections to existing Kubernetes Services. It works without QuMine Operator and with any server image.

## Install

You need Kubernetes 1.35+, Helm 3.8+ and kubectl. Follow the [quickstart](quickstart.md) to check the upstream GatewayClass and Gateway CRDs and install Gateway with an internal Service. The chart installs the MinecraftRoute CRD, creates the GatewayClass and a Gateway named `minecraft`, and deploys the Pods and Service.

The default Service is a LoadBalancer, which can be public and billable. The chart also sets `gateway.allowedNamespaces.from=All` on every listener, where Gateway API itself defaults to `Same`. Use `ClusterIP` for internal access and a namespace selector on shared clusters.

## Public access

On a shared cluster, have the cluster administrator label the namespaces that may publish routes, and let only administrators change that label. The selector applies to Java, Bedrock and voice.

This example publishes the quickstart installation on a load balancer and admits routes from `games`. Download the [shared values file](../config/samples/shared-values.yaml) as `shared-values.yaml` first. For an existing release, merge the selector into your current values file so you keep your other settings. Check the namespace's existing labels before adding one.

```sh
kubectl label namespace games qumine.io/minecraft=true
helm upgrade --install edge \
  oci://ghcr.io/qumine/charts/qumine-gateway \
  -n qumine-system --create-namespace \
  -f shared-values.yaml \
  --set service.type=LoadBalancer
kubectl -n qumine-system get service edge-gateway
```

Point DNS at the **EXTERNAL-IP** address. For an internal installation, use `--set service.type=ClusterIP` and skip DNS.

To run another Gateway, choose another Helm release and Gateway name and set `gateway.createClass=false` to reuse the class.

## Rolling updates

Set `preStopSeconds` (default 5) to the time your load balancer needs to stop sending new connections to a terminating Pod. Measure it, then test new joins and held transfers during a rolling update with two Java replicas. Readiness is probed every five seconds and fails on the first miss. Liveness is independent.

Sessions drain for 30 seconds by default. To extend this, use `extraArgs: ["--shutdown-timeout=60s"]`. The chart accepts whole hours, minutes and seconds, including `1m30s`.

The Pod grace period is the preStop delay, plus the drain or the 10-second pending wake interval (whichever is longer), plus 10 seconds for Lease release and final activity writes. The minimum is 45 seconds. A 60-second drain with the default preStop delay gets 75 seconds.

Upgrade every Pod before relying on [route programming status](status.md#replica-readiness) across replicas.

## Connect a Service

Create each `MinecraftRoute` in the namespace of its backend Service. Start from the [local example](quickstart.md#2-route-your-first-connection) or [route two public hostnames](routing.md). To see where a hostname leads, use [`explain`](reference.md#explain-a-hostname).

For servers managed by [QuMine Operator](https://operator.qumine.io/docs/gateway/), configure the class's gateway exposure instead of writing a route. If the Operator goes offline, existing routes keep working for ready backends, but sleeping worlds stay asleep until it returns.

## Incoming PROXY v2

If a TCP load balancer sends PROXY v2, list its **immediate peer addresses as seen by the Pod**. Replace these example networks with the narrowest ranges dedicated to those proxies.

```yaml
extraArgs:
  - --java-proxy-v2-trusted-cidrs=192.0.2.7/32,2001:db8::7/128
```

**Every Java connection** then needs a TCP PROXY v2 header. Direct clients and plain port forwards will fail, so coordinate the change with the load balancer and use a separate deployment for direct players. Bedrock and voice are unchanged. Omit the flag to restore plain Java connections.

Anyone connecting from a trusted address can assert a player IP. Restrict access to the proxies and check for source NAT before enabling this setting. If direct clients appear under the same node address as the proxy, keep it disabled until you can tell them apart.

## Java admission limits

Each replica accepts up to 1,024 pending Java connections and holds up to 1,000 waiting players by default. To stop one world from using all the hold capacity, set a lower limit per route with these [flags](flags.md#connections-and-shutdown).

```yaml
extraArgs:
  - --max-pending-connections=1024
  - --max-held-connections-per-route=250
```

`--max-held-connections-per-ip` counts holds across routes by the PROXY source IP when enabled and otherwise by TCP peer. Allow for several players sharing an address. Leave it at zero if a proxy or load balancer hides player addresses. The per-route and per-IP limits both default to zero (disabled).

## Monitoring

Scrape each Pod on the named `metrics` port. The game Service does not expose metrics or probes. See [Logs and metrics](monitoring.md) for discovery, access control, the Grafana dashboard and alerts.

## Shared voice

Set `voiceChat.enabled=true` to open the `voice` listener and Service port `voiceChat.port` (UDP 24454). Backends also need the private agent bridge and an upgraded route CRD. Follow the [voice guide](voice.md) for setup and rollback.

## Separate Java and Bedrock releases

Separate releases let Java run on two or more replicas while Bedrock uses one. For a combined Gateway, leave `gateway.javaEnabled=true` (the default) and follow [Bedrock setup](#bedrock-and-upgrades). Simple Voice Chat belongs on the Java release.

Check that `helm show values oci://ghcr.io/qumine/charts/qumine-gateway` lists `gateway.javaEnabled` before installing. Older charts silently ignore the setting and expose Java.

This example requests two LoadBalancers. Reserve a reachable address for Bedrock with your provider and replace `192.0.2.5`. Advertising an address does not allocate it. On shared clusters, apply the [namespace restrictions](#public-access) to both releases.

```sh
chart=oci://ghcr.io/qumine/charts/qumine-gateway
helm install java "$chart" -n qumine-system --create-namespace \
  --set gateway.name=minecraft-java
helm install bedrock "$chart" -n qumine-system \
  --set gateway.name=minecraft-bedrock,gateway.createClass=false \
  --set gateway.javaEnabled=false,bedrock.enabled=true,replicaCount=1 \
  --set 'bedrock.advertiseAddresses[0]=192.0.2.5'
```

Use distinct release and Gateway names. Here the Java release owns the shared `qumine-minecraft` GatewayClass, so keep it installed while Bedrock depends on it. Alternatively, manage the class yourself and set `gateway.createClass=false` on both from the start.

| DNS name | Service and public ports | Route parent in `qumine-system` | `sectionName` |
| --- | --- | --- | --- |
| `play.example.org` | `java-gateway` TCP 25565 | `minecraft-java` | `java` |
| `bedrock.example.org` | `bedrock-gateway` TCP and UDP 19132 | `minecraft-bedrock` | `bedrock` |

Point each hostname at its own Service address and use it in the corresponding MinecraftRoute. DNS address records cannot select an IP by port, so sharing one hostname takes a frontend that forwards each port and protocol to the correct Service, with both Bedrock protocols on the same replica. Adapt the [route examples](bedrock.md) to these parents and keep backend ports aligned with the ready Service endpoints.

## Bedrock and upgrades

Bedrock is off by default. Enable it with one replica and the numeric public IPs players reach over UDP. Replace the example IP.

```yaml
replicaCount: 1
bedrock:
  enabled: true
  advertiseAddresses: ["192.0.2.10"]
  joinWaitTimeout: 0s
  wakePolicy: OnJoin
  tlsSecretName: minecraft-tls
```

TCP and UDP must reach the same replica, so the chart uses the Recreate strategy in this mode. Then add [a native Bedrock or cross-play route](bedrock.md).

- **Port.** `bedrock.port` (default 19132) sets the shared TCP and UDP listener. Choose 1024 through 65535, distinct from Java, voice, metrics and probes.
- **Port forwarding.** If an external router forwards UDP 30132 to the Service on UDP 19132, set `bedrock.advertisePort=30132` and keep TCP signaling on 19132. Configure forwarding for every advertised IP. This setting changes only the ICE candidates in SDP answers. The default of 0 advertises the listener port.
- **HTTPS.** Set `bedrock.tlsSecretName` to a TLS Secret in the release namespace that covers all Bedrock hostnames. Gateway reloads certificate changes and uses the Secret for all Bedrock listeners in the process. Omit it for HTTP. Leave the Gateway API listener's TLS fields unset.
- **Wake and wait.** `wakePolicy` and `joinWaitTimeout` cap what routes can request. See [Wait for startup](bedrock.md#wait-for-startup).

Before an upgrade, [review and update the MinecraftRoute CRD](upgrades.md) separately. If separate Java and Bedrock Gateways share routes, upgrade both before relying on [per-Gateway activity reports](status.md#counters). Helm retains the CRD on uninstall. Leave the shared Gateway API CRDs in place.

## Choosing a release

For the [latest stable release](https://github.com/qumine/gateway/releases/latest), use the OCI chart address without `--version`. Helm picks the highest stable version. Only container images have a `latest` tag.

```sh
helm show chart oci://ghcr.io/qumine/charts/qumine-gateway
```

The chart installs the image matching its `appVersion`. For repeatable deployments, keep that pairing and pin the chart version you reviewed during [upgrades](upgrades.md).

To pick up the newest stable image whenever a container starts, add `--set image.tag=latest --set image.pullPolicy=Always`. Running Pods stay on their current image until they restart. Check chart and CRD compatibility before restarting with a moving tag.

`ghcr.io/qumine/gateway:main` tracks development builds. Check `/gateway --version` for the source commit.

The image runs `/gateway` as `65532:65532` on Chainguard Static. The chart uses a read-only root filesystem and drops all Linux capabilities. The image has no shell or time zone database. Use absolute paths for custom mounts.

The chart uses the cluster CA mounted with the Pod's service account. If you supply a kubeconfig that relies on system trust, check that Chainguard's CA bundle trusts the API server or name the cluster CA in the kubeconfig.

## Registry access

Public packages need no login. For private packages, [sign Helm in to ghcr.io](https://helm.sh/docs/topics/registries/) and make sure your cluster can pull the image. A Helm login applies to your workstation only.

To use an existing pull Secret in the release namespace, add `--set 'imagePullSecrets[0].name=ghcr-pull'` to the install command. For custom images, set `image.repository` and `image.tag`. See the [Helm values reference](https://gateway.qumine.io/docs/values/) or [download the defaults](https://gateway.qumine.io/downloads/values.yaml).
