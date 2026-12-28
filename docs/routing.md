# Route multiple servers

Give two Java worlds different hostnames on the same public IP and TCP port. Gateway reads the hostname each player typed and forwards the connection to the matching Service.

| Address in Minecraft | Kubernetes Service in `games` |
| --- | --- |
| `survival.example.org` | `survival-server` on TCP 25565 |
| `build.example.org` | `build-server` on TCP 25565 |

## Check the prerequisites

Complete the [quickstart](quickstart.md) first. For a public server, also follow the [public access guide](helm.md#public-access). The example uses the Helm release `edge`, the Gateway `minecraft` and its listener `java`.

```sh
kubectl -n qumine-system get gateway minecraft
kubectl -n qumine-system get service edge-gateway
kubectl -n games get service survival-server build-server
```

Both backend Services need ready endpoints. If the Gateway uses a namespace selector, ask the cluster administrator to allow their namespace.

## Point both names at the gateway

Replace `example.org` with your domain. Create an A or AAAA record for each hostname using the load balancer's external IP. If your provider gives you a hostname, use CNAME records instead.

Players on the default port can omit `:25565`. Skip SRV records for a first test so there is less to debug.

## Add one route per world

Replace the hostnames before applying. Create each route in the namespace of its backend Service. The quickstart's `localhost` route keeps working alongside these. If [QuMine Operator](https://operator.qumine.io/docs/gateway/) manages a world, change its managed configuration instead of creating a second route for the same hostname.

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

On the `minecraft` parent, `Accepted`, `ResolvedRefs` and `Programmed` should be `True`. Then join both addresses through **Multiplayer → Direct Connection** with a compatible Java client and confirm they reach different worlds. Joining by IP fails because Gateway needs the hostname.

For an alias, add another name to the same route's `hostnames`. An exact hostname wins over a wildcard. See the [routing rules](routes.md#hostname-precedence) for overlapping names and [Troubleshooting](troubleshooting.md) if a join fails.
