# Route multiple servers

Give two Java worlds different hostnames on the same public IP and TCP port. Players join by name. Gateway reads the hostname from the Minecraft handshake and forwards the connection to the matching Service.

| Address in Minecraft | Kubernetes Service in `games` |
| --- | --- |
| `survival.example.org` | `survival-server` on TCP 25565 |
| `build.example.org` | `build-server` on TCP 25565 |

## Check the prerequisites

Start with the [quickstart](quickstart.md). For a public server, follow the [public access guide](helm.md#public-access) first. The example uses the Helm release `edge`, the Gateway `minecraft` and its listener `java`.

```sh
kubectl -n qumine-system get gateway minecraft
kubectl -n qumine-system get service edge-gateway
kubectl -n games get service survival-server build-server
```

Both backend Services need ready endpoints. Create each route in its backend Service's namespace. If the Gateway uses a namespace selector, ask the cluster administrator to allow that namespace.

## Point both names at the gateway

Replace `example.org` with your domain. Create an A or AAAA record for each hostname using the load balancer's external IP. If your provider gives you a hostname, you can use CNAME records for the two subdomains instead.

Both names should lead to the same load balancer. Players using the default port can omit `:25565`. For a first test, use direct DNS records to keep SRV resolution out of the setup.

## Add one route per world

Replace the hostnames below before applying. These routes are separate from the quickstart's `localhost` route, so you can keep using it for local tests. If [QuMine Operator](https://operator.qumine.io/docs/gateway/) manages a world, change its managed configuration instead of creating a second route for the same hostname.

```sh
kubectl apply -f - <<'YAML'
apiVersion: gateway.qumine.io/v1alpha1
kind: MinecraftRoute
metadata:
  name: survival-public
  namespace: games
spec:
  parentRefs:
    - name: minecraft
      namespace: qumine-system
      sectionName: java
  hostnames: [survival.example.org]
  backendRef:
    name: survival-server
    port: 25565
---
apiVersion: gateway.qumine.io/v1alpha1
kind: MinecraftRoute
metadata:
  name: build-public
  namespace: games
spec:
  parentRefs:
    - name: minecraft
      namespace: qumine-system
      sectionName: java
  hostnames: [build.example.org]
  backendRef:
    name: build-server
    port: 25565
YAML
```

The port in `backendRef` is the Service port. Kubernetes can map it to a different port on the Pod.

## Verify both routes

```sh
kubectl -n games describe minecraftroute survival-public build-public
```

On the `minecraft` parent, look for `Accepted`, `ResolvedRefs` and `Programmed` with status `True`. Then join both addresses using **Multiplayer → Direct Connection** in a Java client compatible with the destination world. Confirm the two addresses reach different worlds. Entering just the IP loses the hostname Gateway needs.

For aliases, add another name to the same route's `hostnames`. An exact hostname wins over a wildcard. For overlapping claims, see the [routing rules](routes.md) and [connection checks](troubleshooting.md).
