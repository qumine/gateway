# Simple Voice Chat on a shared UDP port

Share one public voice address across Java worlds. Each world needs the Simple Voice Chat plugin or mod, a compatible QuMine Server runtime with the JVM probe, and a private bridge. Players install the matching client mod. Gateway forwards voice packets without reading the audio. Voice traffic never wakes a world or counts as activity.

## Setup

Set up [public Java routing](routing.md) first and confirm you can join `survival.example.org`. Replace that name throughout. Update the [MinecraftRoute CRD](upgrades.md), then merge these values into your Gateway release and upgrade it, keeping its namespace policy.

```yaml
voiceChat:
  enabled: true
  port: 24454
```

Allow UDP 24454 through the load balancer and firewall. The load balancer must preserve the client's source IP and port across replicas. Keep one replica if Bedrock is also enabled. For a manual Gateway, the listener protocol is `gateway.qumine.io/SimpleVoiceChat`.

Set these properties in the world's Simple Voice Chat server configuration. Restart the world after setup.

```properties
port=24454
bind_address=127.0.0.1
voice_host=survival.example.org:24454
```

### Operator-managed world

Follow the [Operator voice guide](https://operator.qumine.io/docs/voice/). Upgrade the MinecraftServer CRD and Operator together with compatible Server images. Enable Gateway integration, choose a gateway-backed class and set `spec.voiceChat: true` on the MinecraftServer. Install the plugin separately. The Operator reserves ports 24454 and 24455, exposes the private bridge on the headless Service and manages the route.

### Manually managed world

The [standalone Server chart](https://server.qumine.io/docs/helm/) has no relay switch or bridge ports. Add them with an overlay on the rendered manifests, or use your own workload. Reapply the overlay on each upgrade.

1. Keep `games/survival-server` internal (`ClusterIP`). Never add bridge ports to a public Service. The registration stream has no TLS, so use an isolated or encrypted network. Enforce network policies that restrict **both TCP and UDP 24455** at the Pod to trusted Gateway Pods in `qumine-system`, and limit who can write routes and EndpointSlices.
2. Append `{name: QUMINE_VOICE_RELAY, value: "true"}` to the `server` container's `env` list on the Java StatefulSet.
3. Append these two entries to the **same Service's** `spec.ports`, next to the named game port. Add them as separate list items so both protocols survive rendering. Both must reach the ready Java Pod.

```yaml
- {name: voice-control, protocol: TCP, port: 24455, targetPort: 24455}
- {name: voice-media, protocol: UDP, port: 24455, targetPort: 24455}
```

Add the voice parent and `voiceChatPort` to `games/survival-public` from the routing guide. Keep its other settings, and leave the quickstart's `survival` route and the second world alone. Save the result as `survival-public.yaml`.

```yaml
apiVersion: gateway.qumine.io/v1alpha1
kind: MinecraftRoute
metadata:
  name: survival-public
  namespace: games
spec:
  parentRefs:
    - {name: minecraft, namespace: qumine-system, sectionName: java}
    - {name: minecraft, namespace: qumine-system, sectionName: voice}
  hostnames: [survival.example.org]
  backendRef: {name: survival-server, port: 25565}
  voiceChatPort: 24455
```

```sh
kubectl apply -f survival-public.yaml
kubectl -n games describe minecraftroute survival-public
kubectl -n games get endpointslices -l kubernetes.io/service-name=survival-server -o yaml
```

## How a session moves

Voice packets carry an ID instead of a hostname. Each Gateway replica learns the IDs of online players from the ready bridges and drops packets with unknown or conflicting IDs. The route's hostname only decides which listener it attaches to.

A new registration can take a moment to arrive. Draining the route, losing readiness or a changed client address can interrupt audio. A stopping Gateway Pod keeps relaying voice while its Java sessions drain.

## Compatibility

Simple Voice Chat 2.6 uses player IDs. Support for 2.7 is **experimental**: the adapter handles connection IDs for protocol 21 and checks compatibility with protocol 20. Plugin changes can break registration, so test the exact build with real clients before rollout. See the [capacity limits](connections.md#voice) and the [Server reference](https://server.qumine.io/docs/reference/).

## Validation and rollback

Both route parents should report current `Accepted`, `ResolvedRefs` and `Programmed` as True. Check `voice.probe` in the authenticated Server status API, and look for [subscriptions, registrations and traffic](monitoring.md#reading-the-signals) on each replica. Don't sum registrations across replicas. [`explain --protocol voice`](reference.md#explain-a-hostname) checks the listener and bridge endpoints.

With two signed-in players, test proximity audio in both directions, reconnect, and check that worlds can't hear each other. If audio fails, check the public UDP path and the private TCP/UDP pair separately.

To roll back:

1. Move affected worlds to working dedicated voice endpoints, or disable voice in them. Update the plugin address and bind settings, restart and verify.
2. Remove the voice parent and bridge port from each manual route, then remove its bridge configuration. For managed worlds, disable the feature through the Operator.
3. Disable the shared listener only after its last world has moved.
