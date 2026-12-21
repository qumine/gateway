# Helm installation

Route Minecraft connections to existing Kubernetes Services. The operator and the QuMine server image are optional. Pair with QuMine Operator for automatic route creation, activity reporting and wake-on-join.

## Install

This chart requires Kubernetes 1.35 or later. We test it on 1.35, 1.36 and 1.37.

The [quickstart](quickstart.md) installs the upstream Gateway API definitions and runs an internal listener. The chart adds MinecraftRoute, a GatewayClass, a Gateway named `minecraft`, the gateway Pods and a Service. The chart uses its `appVersion` as the `ghcr.io/qumine/gateway` image tag.

## Public access

By default all namespaces can attach routes. On a shared cluster, have the cluster administrator label the namespaces allowed to publish routes. Reserve permission to change that label for administrators. The selector applies to Java, Bedrock and voice.

This example publishes the internal quickstart on a load balancer and allows the `games` namespace. Download the [shared values file](../config/samples/shared-values.yaml) as `shared-values.yaml` before running the commands. For an existing release, merge the selector into your current values file so you retain your other settings.

```sh
kubectl label namespace games qumine.io/minecraft=true --overwrite
helm upgrade --install edge \
  oci://ghcr.io/qumine/charts/qumine-gateway \
  -n qumine-system --create-namespace \
  -f shared-values.yaml \
  --set service.type=LoadBalancer
kubectl -n qumine-system get service edge-gateway
```

Use the **EXTERNAL-IP** address for DNS. To serve another Gateway, choose another Helm release and Gateway name, then set `gateway.createClass=false` to reuse the class.

## Rolling updates

Readiness fails on the first unsuccessful five-second probe. Liveness is independent. Measure how quickly your load balancer stops sending new connections to a terminating Pod. Set `preStopSeconds` to cover that delay (default 5). Test new joins and held transfers during a rolling update with two Java replicas.

Sessions drain for 30 seconds by default. To extend this, use `extraArgs: ["--shutdown-timeout=60s"]`. The chart accepts whole hours, minutes and seconds, including `1m30s`. It reserves the preStop delay, the longer of the drain or the 10-second pending wake interval, and another 10 seconds for Lease release and final activity writes. The minimum Pod grace period is 45 seconds. A 60-second drain with the default preStop delay gets 75 seconds.

## Connect a Service

Create each `MinecraftRoute` in the namespace of its backend Service. Follow the [local example](quickstart.md#2-route-your-first-connection) or [route two public hostnames](routing.md).

For operator-managed servers, use the class's gateway exposure instead of writing this route yourself. The gateway watches Services and EndpointSlices directly. If the operator goes offline, existing routes still work with ready backends. Waking a sleeping backend waits for the operator to resume.

## Java client versions

The chart needs no per-version settings. A ready backend receives the original Java handshake. Starting with [Java 26.4](https://www.minecraft.net/en-us/article/minecraft-java-edition-26-4), match the primary hostname before `?` in `spec.hostnames`. For an SRV redirect, this is the resolved target. The `_o` origin and `_id` properties do not select a route.

To [hold players during startup](hold.md#who-is-held), set `spec.unavailable.holdTimeout` on the route and enable `accepts-transfers=true` on the backend. Set `spec.unavailable.wakeOnJoin=true` if a controller should start the server. An unrecognized protocol can request a wake and receive the reconnect message.

## Monitoring

Scrape each Pod on the named `metrics` port. Use [Prometheus or VictoriaMetrics discovery](monitoring.md#discovery) or supply `podAnnotations` for an existing annotation-based job. The game Service does not expose the metrics or probe ports. On shared clusters, [restrict access to collectors](monitoring.md#shared-cluster-access).

## Shared voice

Set `voiceChat.enabled=true` to open the optional `voice` listener and Service port `voiceChat.port` (UDP 24454). Use an address that preserves the client's source tuple across replicas. Backends require the private agent bridge and an upgraded route CRD. See [installation, limits and rollback](voice.md).

## Bedrock and upgrades

Bedrock is opt-in. Use `bedrock.enabled=true`, `replicaCount=1` and `bedrock.advertiseAddresses` with the numeric public IPs. The chart uses Recreate for this mode because TCP and UDP must reach the same replica. Use [a native Bedrock or cross-play route](bedrock.md) and expose TCP and UDP 19132 together.

```yaml
replicaCount: 1
bedrock:
  enabled: true
  advertiseAddresses: ["192.0.2.10"]
  wakePolicy: OnJoin
  tlsSecretName: minecraft-tls
```

Replace the example IP with the actual reachable UDP address. For HTTPS, mount a TLS Secret from the release namespace covering all the Bedrock hostnames. The listener reloads certificate changes. Omit the secret for HTTP. Leave Gateway API listener TLS fields unset. The TLS setting is shared by all Bedrock listeners in the process.

`OnJoin` wakes on a join attempt, `OnDiscovery` also wakes on a list refresh, and `Disabled` suppresses both. Wake still requires the route to set `unavailable.wakeOnJoin`. A sleeping player may need to join again after startup.

Before an upgrade, update the CRD using the command below. Helm retains the CRD on uninstall. Leave the shared Gateway API CRDs in place.

```sh
helm show crds oci://ghcr.io/qumine/charts/qumine-gateway |
  kubectl apply --server-side -f -
```

## Choosing a release

Helm selects the newest stable chart when you omit `--version`. The chart names the image built for that release, so a Pod restart keeps the same version. To repeat an installation, add `--version "$CHART_VERSION"` with the exact chart version. Review the changelog before upgrading an existing installation.

Every push to `main` builds the development image `ghcr.io/qumine/gateway:main` for Linux amd64 and arm64. To try it, set `--set image.tag=main --set image.pullPolicy=Always`. Check `/gateway --version` for the source commit.

For a disposable test of the newest stable release, you can set `--set image.tag=latest --set image.pullPolicy=Always`. Kubernetes checks this tag at container startup. A change in the registry alone does not restart existing Pods.

The image runs `/gateway` as `65532:65532` on Chainguard Static. The chart uses a read-only root filesystem and drops all Linux capabilities. Use absolute paths for custom mounts. The image has no shell or time zone database.

The chart uses the cluster CA mounted with the Pod's service account. If you supply a custom kubeconfig that relies on system trust, check that Chainguard's CA bundle trusts the API server or specify the cluster CA in the kubeconfig.

## Registry access

The quickstart uses the OCI chart and image from the same release. Public packages need no login. For private packages, [sign Helm in to ghcr.io](https://helm.sh/docs/topics/registries/) and ensure your cluster can pull the image separately. A Helm login applies to your workstation only.

To use an existing pull Secret in the release namespace, add `--set 'imagePullSecrets[0].name=ghcr-pull'` to the install command. For custom images, set `image.repository` and `image.tag`. See [all values](../charts/gateway/values.yaml).
