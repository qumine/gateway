# Routing Bedrock by hostname

You need a Bedrock client on 26.60 or later, a compatible backend and a load balancer that delivers both TCP and UDP to **one replica**. Older clients use RakNet discovery, which carries no hostname, so Gateway cannot route them.

[Enable the Bedrock listener](helm.md#bedrock-and-upgrades), point your DNS names at the Gateway and open **TCP and UDP 19132** (the default port) on the same address. Then apply the one route below that matches your backend, with your own hostnames and Service names.

Bedrock clients join over [NetherNet](https://mojang.github.io/bedrock-protocol-docs/guides/nether-net-onboarding-guide/). The server list sends `GET /v1/join` and a join sends `POST /v1/join/{networkId}`. Gateway routes both by HTTP Host, which must match the TLS SNI when HTTPS is enabled. It puts its own UDP address in the answer and relays the encrypted game traffic to the selected backend. The backend authenticates the player.

## Native Bedrock

Follow [Server's native Bedrock guide](https://server.qumine.io/docs/bedrock/). Give the backend Service separately named TCP and UDP ports on 19132 that reach the same world. Setting both route ports to the same number marks the backend as Bedrock-only, so a parent without a section name cannot send it Java traffic.

```yaml
apiVersion: gateway.qumine.io/v1alpha1
kind: MinecraftRoute
metadata:
  name: birch
  namespace: games
spec:
  parentRefs:
    - {namespace: qumine-system, name: minecraft, sectionName: bedrock}
  hostnames: [birch.example.org]
  backendRef: {name: birch-server, port: 19132}
  bedrockPort: 19132
```

## Java cross-play

Follow [Bedrock players on Java](https://server.qumine.io/docs/helm/#bedrock-players-on-java). Use a Service for one Pod with Java on TCP 25565 and Geyser Standalone on TCP and UDP 19132. Geyser connects to Java on loopback. Keep Floodgate keys private to one world. A Vanilla backend uses Java account authentication.

If you already have the [public Java route](routing.md), merge the Bedrock parent and port into it and keep any voice or wake settings.

```yaml
apiVersion: gateway.qumine.io/v1alpha1
kind: MinecraftRoute
metadata:
  name: survival-public
  namespace: games
spec:
  parentRefs:
    - {namespace: qumine-system, name: minecraft, sectionName: java}
    - {namespace: qumine-system, name: minecraft, sectionName: bedrock}
  hostnames: [survival.example.org]
  backendRef: {name: survival-server, port: 25565}
  bedrockPort: 19132
```

With [QuMine Operator](https://operator.qumine.io/docs/bedrock/#connecting-through-gateway), configure the class and let the Operator own the route.

## Wait for startup

A sleeping server keeps its route. If the route sets `wakeOnJoin`, Gateway requests a wake when a player joins, and a controller must start the world. By default the player gets a 503 at once and joins again after startup. The wake policy decides which requests count.

| Policy | Requests a wake on |
| --- | --- |
| `OnJoin` (default) | A join POST |
| `OnDiscovery` | A join POST or a server list refresh, for clients that stop at discovery |
| `Disabled` | Nothing |

Set the policy for the whole Gateway with Helm `bedrock.wakePolicy`. A route can restrict it with `bedrockWakePolicy`. It inherits the Gateway policy when omitted, and the more restrictive of the two applies.

To keep the player on the same join attempt during a short startup, [upgrade the CRD](upgrades.md), set Helm `bedrock.joinWaitTimeout: 10s` and add these settings to a route with a wake controller.

```yaml
spec:
  unavailable:
    wakeOnJoin: true
    bedrockWakePolicy: OnJoin
    bedrockJoinWaitTimeout: 8s
```

The shorter timeout wins, and each can be at most 30s. Leaving out the route timeout or setting the Helm value to zero disables waiting. The timeout covers readiness only. Dialing and signaling have their own deadlines, and clients or proxies may give up sooner. If the client disconnects or gets a 503, join again after startup.

Only a valid join POST can wait. Gateway requests one wake, waits for a ready TCP and UDP pair on the same route and forwards the offer once. A replica holds up to 128 waiting offers across listeners and eight per client IP, separate from the media session limits. Joins over the limit can still request a wake and get 503.

The wait ends if the client cancels, the route is removed, replaced or loses its timeout, the policy becomes `Disabled` or the replica stops serving. Clearing `wakeOnJoin` blocks new waits. An existing wait continues while the route is undrained, so a controller can clear drain and wake together before endpoints appear. A drained route with wake off ends the wait.

## Replicas

A live UDP session cannot move to another replica, and signaling must reach the replica that carries the media. The chart therefore runs one Bedrock replica with the Recreate strategy, and a restart interrupts active Bedrock sessions. To scale Java independently, use a [separate Gateway](helm.md#separate-java-and-bedrock-releases).

## Public acceptance

Save the chosen route as `bedrock.yaml` and apply it.

```sh
kubectl apply -f bedrock.yaml
kubectl -n games describe -f bedrock.yaml
kubectl -n qumine-system describe gateway minecraft
```

Check the Bedrock listener and route conditions. Then, from outside the cluster, find the world in the server list, join, move around and reconnect. For cross-play, join the same world from Java too. If the list works but the join or movement fails, [check the UDP path](troubleshooting.md#bedrock-lists-the-world-but-cannot-join).
