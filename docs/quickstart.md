# How to install QuMine Gateway

Join a Minecraft Java server through Gateway at **`localhost:25566`**. This test needs no public IP or DNS record.

## What you need

- Kubernetes 1.35+, Helm 3.8+, kubectl and permission to install cluster-wide RBAC and custom resources. Check `kubectl config current-context` before changing the cluster.
- A running Java server with a ready Service endpoint, and a Java Edition client that matches it. If you need a server, follow the [QuMine Server quickstart](https://server.qumine.io/docs/) with release `survival` in `games`. Keep its Service internal.
- A fresh release name and an unused route name. The examples use Server release `games/survival`, Service `survival-server`, Gateway release `qumine-system/edge`, Service `edge-gateway` and Gateway `minecraft`. Substitute your own.

**Check exposure before you install.** By default the chart requests a `LoadBalancer`, which can be public and billable, and accepts routes from all namespaces. This test uses `ClusterIP` instead and keeps cross-namespace attachment so `games` can reach `qumine-system`. On a shared cluster, [restrict namespaces](helm.md#public-access) from the first install.

## How QuMine fits together

Gateway routes players to existing Services, whichever server image they run. [QuMine Server](https://server.qumine.io/docs/) runs one world and works without Gateway. The optional [Operator](https://operator.qumine.io/docs/) manages routes for you and can start sleeping worlds. This guide creates the route by hand.

## 1. Install the gateway

Check the backend Service and its endpoints.

```sh
kubectl -n games get svc survival-server
kubectl -n games get endpointslices -l kubernetes.io/service-name=survival-server -o yaml
```

Look for `25565/TCP` under **PORT(S)** and an address with `ready: true`. Your cluster also needs the upstream Gateway API CRDs serving v1 for `GatewayClass` and `Gateway`.

<details>
<summary>How to install the Gateway API definitions if missing</summary>

```sh
kubectl get crd gatewayclasses.gateway.networking.k8s.io gateways.gateway.networking.k8s.io
```

If either definition is missing, ask a cluster administrator to install it. On a new cluster, these commands use the GitHub CLI to install both from the latest stable Gateway API release.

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

Install the latest stable chart and its matching image from [GitHub Container Registry](helm.md#registry-access). The chart adds the MinecraftRoute CRD and creates the GatewayClass and Gateway. If an administrator already manages a compatible `qumine-minecraft` class, add `--set gateway.createClass=false`.

```sh
helm install edge \
  oci://ghcr.io/qumine/charts/qumine-gateway \
  -n qumine-system --create-namespace \
  --set service.type=ClusterIP --wait
```

## 2. Route your first connection

Minecraft sends the hostname you type when you join, and Gateway uses it to pick a route. This route sends `localhost` to your Service. Create it in the backend's namespace and adjust `backendRef` to match your backend.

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

Under **Status**, `Accepted`, `ResolvedRefs` and `Programmed` should all be `True` on the `minecraft` parent. If one stays false, [check the route and backend](troubleshooting.md).

## 3. Join through a port forward

Forward local port 25566 to the gateway. This leaves 25565 free for a direct connection.

```sh
kubectl -n qumine-system port-forward \
  service/edge-gateway 25566:25565
```

Wait for **Forwarding from** and leave the terminal open. In Minecraft, choose **Multiplayer → Direct Connection** and enter **`localhost:25566`**. You should land in your existing world.

Use `localhost` exactly. `127.0.0.1` does not match this route.

## Java Edition compatibility

Gateway routes clients from [Minecraft 1.3](connections.md#java) onwards. From 1.7 on, it also accepts protocol numbers it does not know. It forwards the original bytes without translating them, so the backend must support the client version. Waiting for a sleeping server needs a [newer client](hold.md#who-is-held).

## Clean up

Press Ctrl+C to stop the port forward. Keep the installation if you want to continue with the next guides.

**Deleting a route interrupts new joins. Uninstalling Gateway disconnects players and removes its Service, Gateway and any chart-owned GatewayClass.** Check for other users first.

Delete the local example route.

```sh
kubectl -n games delete minecraftroute survival
```

If you also created **both** [public examples](routing.md) and no longer need them, delete those too.

```sh
kubectl -n games delete minecraftroute survival-public build-public
```

Check for other routes and Gateways. Skip the uninstall if anyone else uses the release or its class. A separately managed class stays in place.

```sh
kubectl get minecraftroutes,gateways.gateway.networking.k8s.io -A
```

For an unshared test release only:

```sh
helm uninstall edge -n qumine-system
```

If you published the example, remove its DNS records and check with your provider that the load balancer and any billable addresses were released. Remove the optional namespace label with `kubectl label namespace games qumine.io/minecraft-` **only** if you added it and nobody else relies on it.

Keep both namespaces, the backend, world storage and shared CRDs. Helm retains the MinecraftRoute CRD because deleting it would erase routes cluster-wide. Manage the Server release separately.

## Next steps

- [Route two worlds by hostname](routing.md) on the same IP and port.
- [Publish the gateway](helm.md#public-access) and control which namespaces can add routes.
- [Add Bedrock players](bedrock.md), on a native server or through Geyser.
- [Keep Java players connected during startup](hold.md).
- [Monitor Gateway](monitoring.md) with Prometheus or VictoriaMetrics.
