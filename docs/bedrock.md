# Routing Bedrock by hostname

QuMine Gateway uses [NetherNet](https://mojang.github.io/bedrock-protocol-docs/guides/nether-net-onboarding-guide/). Point the DNS names at the Gateway. Expose **TCP and UDP 19132** on the same address and [enable the listener](../charts/gateway/README.md#bedrock-and-upgrades). Legacy RakNet discovery has no hostname and cannot select a world this way.

The server list uses `GET /v1/join`. The player then joins with `POST /v1/join/{networkId}`. Both requests select a route by HTTP Host. With HTTPS enabled, TLS SNI must agree. The gateway substitutes its reachable UDP address in the SDP answer and binds the first matching STUN check to the selected backend. The backend handles authentication. The relay preserves the DTLS fingerprints and forwards encrypted gameplay.

## Native Bedrock

Give the backend Service separate names for TCP and UDP on 19132. Both ports must reach the same world. Set the two route ports equal to identify a Bedrock-only backend. An unscoped parent cannot send Java traffic to this route.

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

Use a Service for one Pod with Java on TCP 25565 and Geyser Standalone on TCP and UDP 19132. Geyser connects to Java on loopback. Keep Floodgate keys private to one world. A Vanilla backend uses Java account authentication.

```yaml
apiVersion: gateway.qumine.io/v1alpha1
kind: MinecraftRoute
metadata:
  name: maple
  namespace: games
spec:
  parentRefs:
    - {namespace: qumine-system, name: minecraft, sectionName: java}
    - {namespace: qumine-system, name: minecraft, sectionName: bedrock}
  hostnames: [maple.example.org]
  backendRef: {name: maple-server, port: 25565}
  bedrockPort: 19132
```

A Java-only route omits the Bedrock parent and `bedrockPort`. With QuMine Operator, configure the class and let the Operator own the route. A sleeping server retains its route. The default policy wakes it on a join POST if the route allows wake. The first attempt can return 503. Rejoin after startup. For clients that stop at discovery, operators may choose `OnDiscovery`, which also wakes worlds on list refreshes.

## Replicas

Each replica watches Kubernetes for route definitions, backend endpoints and drain changes. The activity controller reports wake requests and active sessions. This coordination does **not** transfer a live UDP socket or its peer mappings.

The chart uses one Bedrock replica and Recreate. A restart interrupts active Bedrock sessions. Java-only deployments retain their existing replica support. A separate Java Gateway can scale independently.

For future multi-replica Bedrock, give each replica a directly reachable UDP address. TCP can land on any healthy replica if the one handling the POST advertises only its own UDP address. Drain that address before termination. A shared UDP address would instead require a forwarding layer that maps the first ICE check to the signaling owner, then pins that flow locally. Neither topology is provisioned by this chart.

## Public acceptance

Use two signed-in clients behind the same NAT. Check two hostnames on the same external port, one native and one cross-play. Verify list entries, concurrent joins, movement in distinct worlds, reconnects, per-world access and a rejected unknown hostname. Check a third Java connection on the cross-play hostname. Repeat after sleep and during drain. Test certificate renewal and inspect the offered UDP address from outside the cluster. A successful list ping alone cannot verify gameplay.
