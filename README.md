<p align="center">
  <img src="docs/assets/logo.png" width="112" height="112" alt=""><br>
  <img src="docs/assets/wordmark.svg" width="288" alt="QuMine Gateway">
</p>

<p align="center"><strong>Give Minecraft servers their own hostnames on one shared IP and port.</strong></p>

<p align="center">
  <a href="https://gateway.qumine.io/">Website</a> ·
  <a href="https://gateway.qumine.io/docs/">Documentation</a> ·
  <a href="charts/gateway/README.md#install">Install</a> ·
  <a href="docs/reference.md">Reference</a> ·
  <a href="CONTRIBUTING.md">Contribute</a>
</p>

<p align="center">
  <a href="https://github.com/qumine/gateway/actions/workflows/ci.yml"><img src="https://github.com/qumine/gateway/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI on main"></a>
  <a href="go.mod"><img src="https://img.shields.io/badge/Go-1.27.4%2B-007d9c" alt="Go 1.27.4 or later"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-22863a" alt="Apache 2.0 license"></a>
</p>

## Quickstart

Route Java Edition players to a server you already run. This example uses the `survival-server` Service from [QuMine Server](https://github.com/qumine/server#quickstart). You can use your own Service by changing the name, namespace and port below.

You'll need Helm 3.8+, kubectl and a Kubernetes 1.35+ cluster.

Helm selects the latest stable chart and its matching image from [GitHub Container Registry](charts/gateway/README.md#registry-access). Until the first release is available, [build locally](CONTRIBUTING.md#local-images).

### 1. Install the gateway

Skip this block if your cluster already has the Gateway API v1 `GatewayClass` and `Gateway` definitions. Otherwise, use the GitHub CLI and kubectl with cluster admin access to install just those two definitions from the latest stable release.

```sh
api=$(gh release view -R kubernetes-sigs/gateway-api \
  --json tagName --jq .tagName)
base=https://raw.githubusercontent.com/kubernetes-sigs/gateway-api
crds="$base/$api/config/crd/standard"
kubectl apply --server-side \
  -f "$crds/gateway.networking.k8s.io_gatewayclasses.yaml" \
  -f "$crds/gateway.networking.k8s.io_gateways.yaml"
```

For a local test, use `ClusterIP` to keep the gateway inside the cluster. The chart defaults to `LoadBalancer` for public access.

```sh
helm install edge \
  oci://ghcr.io/qumine/charts/qumine-gateway \
  -n qumine-system --create-namespace \
  --set service.type=ClusterIP --wait
```

### 2. Route your first connection

The release creates a Gateway named `minecraft`. Run `kubectl -n games get service survival-server` and check for port `25565/TCP`.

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

Look for `Accepted` and `ResolvedRefs` under **Status**, both with status `True`. Then open a local port. Using 25566 leaves 25565 free for a direct connection.

```sh
kubectl -n qumine-system port-forward \
  service/edge-gateway 25566:25565
```

Leave the terminal open. In a **Minecraft Java Edition** client that matches your server version, join **`localhost:25566`**. Enter the name exactly as shown. An IP address such as `127.0.0.1` won't match this route.

## Java Edition compatibility

- **Running server.** Gateway routes by hostname for any client that uses the Java 1.7+ handshake format, including unknown protocol numbers. The backend must understand the client version. Gateway forwards the original bytes without translating them.
- **Sleeping server.** With wake-on-join and [holding](docs/hold.md#who-is-held) enabled, clients from **1.20.5 through 26.4.1** can wait through startup and reconnect automatically. Other compatible clients can still wake the server and get a message to rejoin. Checking the Java server list never wakes it.

## Next steps

- [Share a public address](charts/gateway/README.md#public-access) across several servers and control which namespaces can publish routes.
- [Enable Bedrock](charts/gateway/README.md#bedrock-and-upgrades) for [native Bedrock or Java cross-play](docs/bedrock.md) with one Gateway replica.
- [Pair with QuMine Operator](https://github.com/qumine/operator/blob/main/charts/operator/README.md#pair-with-qumine-gateway) to create routes automatically and [hold Java players during startup](docs/hold.md).
- [Monitor Gateway](docs/monitoring.md) with Prometheus or VictoriaMetrics and inspect structured logs.
- [Verify release signatures](docs/releases.md#verify-a-release) for the image, chart and Kubernetes manifests.
- [Check routing rules](docs/reference.md#routing) for wildcard hostnames, conflicts and backend selection.

[Full reference](docs/reference.md) · [Chart values](charts/gateway/values.yaml) · [Changelog](CHANGELOG.md) · [Security](SECURITY.md)
