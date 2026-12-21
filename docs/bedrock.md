# Routing Bedrock by hostname

Start with a NetherNet-capable Bedrock client (26.60+), a compatible backend and a load balancer that delivers both protocols to **one replica**. Replace the example domains and Service names with yours. Apply only the route for your backend.

QuMine Gateway uses [NetherNet](https://mojang.github.io/bedrock-protocol-docs/guides/nether-net-onboarding-guide/). Point the DNS names at the Gateway. By default, expose **TCP and UDP 19132** on the same address. [Enable the listener and configure any public UDP port mapping](helm.md#bedrock-and-upgrades). Legacy RakNet discovery has no hostname and cannot select a world this way.

The server list uses `GET /v1/join`. The player then joins with `POST /v1/join/{networkId}`. Both requests select a route by HTTP Host. With HTTPS enabled, TLS SNI must agree. The gateway substitutes its reachable UDP address in the SDP answer and binds the first matching STUN check to the selected backend. The backend handles authentication. The relay preserves the DTLS fingerprints and forwards encrypted gameplay.

## Native Bedrock

Follow [Server’s native Bedrock guide](https://server.qumine.io/docs/bedrock/). Give the backend Service separate names for TCP and UDP on 19132. Both ports must reach the same world. Set the two route ports equal to identify a Bedrock-only backend. An unscoped parent cannot send Java traffic to this route.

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

Follow [Bedrock players on Java](https://server.qumine.io/docs/helm/#bedrock-players-on-java). Use a Service for one Pod with Java on TCP 25565 and Geyser Standalone on TCP and UDP 19132. Geyser connects to Java on loopback. If you already use the [public Java route](routing.md), merge the Bedrock parent and port into it, preserving any voice or wake settings. Keep Floodgate keys private to one world. A Vanilla backend uses Java account authentication.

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

A Java-only route omits the Bedrock parent and `bedrockPort`. With QuMine Operator, configure the class and let the Operator own the route. A sleeping server retains its route. The default policy wakes it on a join POST if the route allows wake. The first attempt can return 503. Rejoin after startup. For clients that stop at discovery, operators may choose `OnDiscovery`, which also wakes worlds on list refreshes.

## Wait for startup

By default a wake request returns immediately. To let a player stay on the same join attempt during a short startup, set Helm `bedrock.joinWaitTimeout: 10s` and add these settings to a route with a wake controller. [Upgrade the CRD](upgrades.md) first.

```yaml
spec:
  unavailable:
    wakeOnJoin: true
    bedrockWakePolicy: OnJoin
    bedrockJoinWaitTimeout: 8s
```

The route inherits the administrator’s wake policy when omitted. The more restrictive policy applies. `Disabled` blocks both triggers, `OnJoin` allows only POST and `OnDiscovery` also allows GET. List refreshes never wait.

Only a valid join POST can wait. Gateway requests one wake and checks the same route UID for a ready TCP and UDP pair before forwarding the offer once. The shorter timeout wins (each at most 30s). Omitting the route timeout or setting the administrator cap to zero disables waiting. The wait budget covers readiness only. Dialing and signaling retain their own deadlines. Clients or proxies may time out sooner. Retry after startup if the client disconnects or receives 503.

A replica allows 128 concurrent waiting offers across listeners and eight per client IP, separate from media session limits. Excess attempts can still request a wake and get 503. Client cancellation, route removal or replacement, timeout removal, disabled policy or loss of serving stops the wait. Clearing `wakeOnJoin` blocks new waits. An existing wait continues while the route is undrained and its timeout remains set, so the controller can clear drain and wake together before endpoints appear. A drained route with wake off ends the wait.

## Replicas

Each replica watches Kubernetes for route definitions, backend endpoints and drain changes. The activity controller reports wake requests and active sessions. This coordination does **not** transfer a live UDP socket or its peer mappings.

The chart uses one Bedrock replica and Recreate. A restart interrupts active Bedrock sessions. Java-only deployments retain their existing replica support. A separate Java Gateway can scale independently.

## Public acceptance

Save the chosen route as `bedrock.yaml` and apply it after configuring the listener.

```sh
kubectl apply -f bedrock.yaml
kubectl -n games describe -f bedrock.yaml
kubectl -n qumine-system describe gateway minecraft
```

Check the Bedrock listener and route conditions, then use the hostname from outside the cluster. Verify the list entry, join, move around and reconnect. For cross-play, join the same world from Java too. If the list works but movement fails, [check the UDP path](troubleshooting.md#bedrock-lists-the-world-but-cannot-join).

### Real-client startup test plan

Use one replica and two test hostnames, one sleeping and one ready. Record the Bedrock client platform, build, backend type and version, TLS setting, effective policy and timeout. Repeat with native Bedrock and Geyser. Keep SDP, client addresses and ICE credentials out of reports.

1. Refresh the list under `OnJoin`. Check that wake requests stay flat. Join the ready world and keep a second player moving there throughout the test.
2. Join the sleeping hostname with the example settings. Record whether the client sends a POST, how long it stays connected and when the endpoint pair becomes ready. Clear drain and wake before publishing the pair within 8s. Check for one wake, a successful answer, UDP binding and movement without a second tap.
3. Delay readiness beyond 8s. Record the client timeout or 503 and verify a fresh join works once ready. Repeat while canceling in the client, then while replacing the route. Neither abandoned offer should reach the backend.
4. Refresh with `OnDiscovery` on both sides, then restrict one side to `OnJoin`. Only the first refresh should wake. Repeat with `Disabled` and confirm even a join leaves wake requests unchanged. Compare [join outcomes and relay drops](monitoring.md) across runs and allow for wake coalescing.
