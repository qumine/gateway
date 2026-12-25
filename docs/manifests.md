# Kubernetes release manifests

Install the upstream [Gateway API CRDs](quickstart.md#1-install-the-gateway) first for either deployment method. Pick one owner for each Gateway. Running Helm and the raw Deployment for the same Gateway can mix replica scopes and expose extra ports.

| Artifact | Resources |
| --- | --- |
| Helm chart | MinecraftRoute CRD, RBAC, workload, Service, Gateway and optionally GatewayClass. Java only by default. |
| `qumine-crds.yaml` | Only the MinecraftRoute CRD. Useful when updating the schema separately. |
| `qumine-install.yaml` | Includes that CRD, namespace, ServiceAccount, RBAC, Deployment, PodDisruptionBudget and Service. Supply the GatewayClass and Gateway separately. |

## Configure the workload

Download and [verify the latest stable release](releases.md#verify-a-release) before applying files. The release bundle pins the release image. The repository [Deployment](../config/gateway/deployment.yaml) uses a local development image. Both target `qumine-system/minecraft` and use `qumine-gateway-minecraft` for the workload and Service.

- The LoadBalancer exposes 25565/TCP and 19132/TCP and UDP even before you enable Bedrock. Review cost, firewall and address exposure first. The Service uses `externalTrafficPolicy: Local` for client addresses and `sessionAffinity: ClientIP`.
- Adapt the [GatewayClass](../config/samples/gatewayclass.yaml) and [Gateway](../config/samples/gateway.yaml) samples. Reuse an existing class if its controller is `gateway.qumine.io/minecraft`. The sample permits **all namespaces**. Restrict attachment before publishing on a shared cluster.
- Keep the Deployment's `--gateway`, the Pod label `gateway.networking.k8s.io/gateway-name`, Service selector and network policies aligned. Declare every new listener port in the workload and Service. The raw samples omit voice.
- Review [flag defaults](flags.md) and update the Pod grace period yourself if you change the drain or preStop delay.

## Bedrock

The Deployment starts with two replicas and rolling updates. Its empty advertised address list leaves the sample Bedrock listener at `Accepted=False` with `UnsupportedAddress`. TCP and UDP affinity cannot ensure both reach one replica. Use one replica, Recreate and your public numeric IP together.

The following example restarts Gateway and interrupts connections. Replace the test IP and preserve any other container arguments, as this patch replaces the args list. Keep these changes in your deployment overlay for subsequent upgrades.

```sh
kubectl -n qumine-system patch deploy qumine-gateway-minecraft --type=json \
  -p '[
    {"op":"add","path":"/spec/replicas","value":1},
    {"op":"add","path":"/spec/strategy","value":{"type":"Recreate"}},
    {"op":"add","path":"/spec/template/spec/containers/0/args","value":["--bedrock-advertise-addresses=203.0.113.7"]}
  ]'
```
