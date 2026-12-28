# How to install QuMine Gateway

Join a Minecraft Java server through Gateway at **`localhost:25566`**. You can test the route without a public IP or DNS record.

## What you need

- Kubernetes 1.35+, Helm 3.8+, kubectl, a matching Java Edition client and permission to install cluster-wide RBAC and custom resources. Check `kubectl config current-context` before changing the cluster.
- A running Java backend with a ready Service endpoint. If you need one, follow the [QuMine Server quickstart](https://server.qumine.io/docs/) with release `survival` in `games`. Keep that Service internal.
- These examples use Server release `games/survival`, Service `survival-server`, Gateway release `qumine-system/edge`, Service `edge-gateway` and Gateway `minecraft`. Substitute your names. Use a fresh release and an unused route name.

**Exposure defaults matter.** The chart requests a potentially public, billable `LoadBalancer` and sets allowed namespaces to `All`. Gateway API itself defaults to `Same`. This test overrides the Service to `ClusterIP` and keeps cross-namespace attachment so `games` can reach `qumine-system`. On a shared cluster, [restrict namespaces](helm.md#public-access) from the first install.

## How QuMine fits together

[QuMine Server](https://server.qumine.io/docs/) runs a world independently. Its optional [mirror](https://server.qumine.io/docs/mirror/) caches game downloads across worlds. Gateway routes players to existing Services, including servers from other images. The optional [Operator](https://operator.qumine.io/docs/) manages routes and can start sleeping worlds in response to wake requests. Manual routes work without it. [Shared voice](voice.md) needs a compatible Server bridge.

## 1. Install the gateway

Check the backend Service and look for a ready address in its EndpointSlices.

```sh
kubectl -n games get svc survival-server
kubectl -n games get endpointslices -l kubernetes.io/service-name=survival-server -o yaml
```

Look for `25565/TCP` under **PORT(S)**. Your cluster needs the upstream Gateway API CRDs serving v1 for `GatewayClass` and `Gateway`. Helm installs the MinecraftRoute CRD and creates the actual GatewayClass and Gateway by default. If an administrator already manages a compatible `qumine-minecraft` class, add `--set gateway.createClass=false`.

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

Install the latest stable chart and its matching image from [GitHub Container Registry](helm.md#registry-access).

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

- **Running server.** Gateway routes by hostname for any client that uses the Java 1.7+ handshake format, including unknown protocol numbers, and for [Minecraft 1.3 to 1.6](connections.md#minecraft-13-to-16). The backend must understand the client version. Gateway forwards the original bytes without translating them.
- **Sleeping server.** With wake-on-join and holding enabled, [supported clients](hold.md#who-is-held) can wait through startup and reconnect automatically. Other compatible clients can still wake the server and get a message to rejoin. Checking the Java server list never wakes it.

## Clean up

Keep the installation for the next guides or press Ctrl+C to stop the port forward. **Deleting a route interrupts new joins. Uninstalling Gateway disconnects players and removes its Service, Gateway and any chart-owned GatewayClass.** Check for other users before proceeding.

Remove only the routes you created. To delete the local example, run this command.

```sh
kubectl -n games delete minecraftroute survival
```

Only if you created **both** [public examples](routing.md) and no longer need them, remove those too.

```sh
kubectl -n games delete minecraftroute survival-public build-public
```

Inspect other routes and Gateways. Skip uninstallation if the release or its class is shared. A separately managed class stays in place.

```sh
kubectl get minecraftroutes,gateways.gateway.networking.k8s.io -A
```

For an unshared test release only, run the following command.

```sh
helm uninstall edge -n qumine-system
```

If you published the example, remove its DNS records and check with your provider that the load balancer and any billable addresses were released. Remove the optional namespace label with `kubectl label namespace games qumine.io/minecraft-` **only** if you added it and nobody else relies on it.

Keep both namespaces, the backend, world storage and shared CRDs. Helm retains the MinecraftRoute CRD. Deleting it would erase routes cluster-wide. Manage the Server release separately.

## Next steps

- [Route two worlds by hostname](routing.md) on the same IP and port.
- [Share a public address](helm.md#public-access) across several servers and control which namespaces can publish routes.
- [Enable Bedrock](helm.md#bedrock-and-upgrades) for [native Bedrock or Java cross-play](bedrock.md) with one Gateway replica.
- [Keep Java players connected during startup](hold.md) with a controller such as [QuMine Operator](https://operator.qumine.io/docs/gateway/).
- [Monitor Gateway](monitoring.md) with Prometheus or VictoriaMetrics and inspect structured logs.
- [Verify release signatures](releases.md#verify-a-release) for the image, chart and Kubernetes manifests.
- [Check routing rules](routes.md) for wildcard hostnames, conflicts and backend selection.

[Full reference](reference.md) · [Helm values](https://gateway.qumine.io/docs/values/) · [Changelog](../CHANGELOG.md) · [Security](../SECURITY.md)
