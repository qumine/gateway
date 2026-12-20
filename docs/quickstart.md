# How to install QuMine Gateway

Join a Minecraft Java server through Gateway at **`localhost:25566`**. You can test the route without a public IP or DNS record.

You’ll need Kubernetes 1.35+, Helm 3.8+, kubectl and a running Java server with a Kubernetes Service.

## 1. Install the gateway

Check your backend Service. This example uses `survival-server` in the `games` namespace.

```sh
kubectl -n games get svc survival-server
```

Look for `25565/TCP` under **PORT(S)**. Your cluster also needs the Gateway API v1 definitions for `GatewayClass` and `Gateway`.

<details>
<summary>How to install the Gateway API definitions if missing</summary>

```sh
kubectl get crd gatewayclasses.gateway.networking.k8s.io gateways.gateway.networking.k8s.io
```

If either definition is missing, ask a cluster administrator to install it. For a new cluster, the following commands use the GitHub CLI to install both definitions from the latest stable Gateway API release.

```sh
api=$(gh release view -R kubernetes-sigs/gateway-api \
  --json tagName --jq .tagName)
base=https://raw.githubusercontent.com/kubernetes-sigs/gateway-api
crds="$base/$api/config/crd/standard"
kubectl apply --server-side \
  -f "$crds/gateway.networking.k8s.io_gatewayclasses.yaml" \
  -f "$crds/gateway.networking.k8s.io_gateways.yaml"
```

</details>

Install the latest stable chart and its matching image from [GitHub Container Registry](helm.md#registry-access). The `ClusterIP` setting keeps this test internal. The default is a public `LoadBalancer`.

```sh
helm install edge \
  oci://ghcr.io/qumine/charts/qumine-gateway \
  -n qumine-system --create-namespace \
  --set service.type=ClusterIP --wait
```

## 2. Route your first connection

The Helm release creates the `minecraft` Gateway in `qumine-system`. The route below connects its Java listener to your Service. Adjust the route’s namespace and `backendRef` to match your backend.

Minecraft sends the hostname you type when you join. Using `localhost` lets you test routing without changing DNS. Create the route in the same namespace as the backend Service.

```sh
kubectl apply -f - <<'YAML'
apiVersion: gateway.qumine.io/v1alpha1
kind: MinecraftRoute
metadata:
  name: survival
  namespace: games
spec:
  parentRefs:
    - name: minecraft
      namespace: qumine-system
      sectionName: java
  hostnames: [localhost]
  backendRef:
    name: survival-server
    port: 25565
YAML
kubectl -n games describe minecraftroute survival
```

Under **Status**, confirm that `Accepted`, `ResolvedRefs` and `Programmed` are all `True` on the `minecraft` parent. If a condition stays false, [check the route and backend](troubleshooting.md).

## 3. Join through a port forward

Forward local port 25566 to the gateway. This leaves 25565 free for a direct connection.

```sh
kubectl -n qumine-system port-forward \
  service/edge-gateway 25566:25565
```

When you see **Forwarding from**, leave that terminal open. In a matching Minecraft Java Edition client, choose **Multiplayer → Direct Connection** and enter **`localhost:25566`**. You should land in your existing world.

Use `localhost` exactly. Entering `127.0.0.1` will not match this route. Press Ctrl+C to stop the port forward when you’re done.

## Java Edition compatibility

- **Running server.** Gateway routes by hostname for any client that uses the Java 1.7+ handshake format, including unknown protocol numbers. The backend must understand the client version. Gateway forwards the original bytes without translating them.
- **Sleeping server.** With wake-on-join and holding enabled, [supported clients](hold.md#who-is-held) can wait through startup and reconnect automatically. Other compatible clients can still wake the server and get a message to rejoin. Checking the Java server list never wakes it.

## Next steps

- [Route two worlds by hostname](routing.md) on the same IP and port.
- [Share a public address](helm.md#public-access) across several servers and control which namespaces can publish routes.
- [Enable Bedrock](helm.md#bedrock-and-upgrades) for [native Bedrock or Java cross-play](bedrock.md) with one Gateway replica.
- [Keep Java players connected during startup](hold.md) with a controller such as QuMine Operator.
- [Monitor Gateway](monitoring.md) with Prometheus or VictoriaMetrics and inspect structured logs.
- [Verify release signatures](releases.md#verify-a-release) for the image, chart and Kubernetes manifests.
- [Check routing rules](reference.md#routing) for wildcard hostnames, conflicts and backend selection.

[Full reference](reference.md) · [Chart values](../charts/gateway/values.yaml) · [Changelog](../CHANGELOG.md) · [Security](../SECURITY.md)
