# Kubernetes release manifests

Deploy each Gateway with either Helm or the raw manifests. Using both for the same Gateway can mix replica scopes and expose extra ports. Both methods need the upstream [Gateway API CRDs](quickstart.md#1-install-the-gateway) first.

| Artifact | Resources |
| --- | --- |
| Helm chart | MinecraftRoute CRD, RBAC, workload, Service, Gateway and optionally GatewayClass. Java only by default. |
| `qumine-crds.yaml` | Only the MinecraftRoute CRD, for updating the schema separately. |
| `qumine-install.yaml` | MinecraftRoute CRD, namespace, ServiceAccount, RBAC, Deployment, PodDisruptionBudget and Service. You supply the GatewayClass and Gateway. |

## Configure the workload

Download and [verify the latest stable release](releases.md#verify-a-release) before applying files. The release bundle pins the release image, while the repository's [Deployment](../config/gateway/deployment.yaml) uses a local development image. Both serve the Gateway `qumine-system/minecraft` and name the workload and Service `qumine-gateway-minecraft`.

- The LoadBalancer exposes 25565/TCP and 19132/TCP and UDP even before you enable Bedrock. Review cost, firewall and address exposure first. The Service sets `externalTrafficPolicy: Local` to keep client addresses.
- Adapt the [GatewayClass](../config/samples/gatewayclass.yaml) and [Gateway](../config/samples/gateway.yaml) samples. Reuse an existing class if its controller is `gateway.qumine.io/minecraft`. The sample Gateway admits routes from **all namespaces**. Restrict that before publishing on a shared cluster.
- Keep the Deployment's `--gateway`, the Pod label `gateway.networking.k8s.io/gateway-name`, Service selector and network policies aligned. Declare every new listener port in the workload and Service. The raw samples omit voice.
- If you change the drain or preStop delay, update the [Pod grace period](helm.md#rolling-updates) yourself.

## Bedrock

The Deployment starts with two replicas, rolling updates and no advertised address, so the sample Bedrock listener stays at `Accepted=False` with `UnsupportedAddress`. To enable Bedrock, switch to one replica, the Recreate strategy and your public numeric IP. TCP and UDP must reach the same replica, which Service affinity cannot ensure.

This patch restarts Gateway and interrupts connections. Replace the test IP. The patch replaces the args list, so add any other container arguments you use. Keep these changes in your deployment overlay for later upgrades.

```sh
kubectl -n qumine-system patch deploy qumine-gateway-minecraft --type=json \
  -p '[
    {"op":"add","path":"/spec/replicas","value":1},
    {"op":"add","path":"/spec/strategy","value":{"type":"Recreate"}},
    {"op":"add","path":"/spec/template/spec/containers/0/args","value":["--bedrock-advertise-addresses=203.0.113.7"]}
  ]'
```
