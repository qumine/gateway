# Simple Voice Chat on a shared UDP port

Share one public voice address across Java worlds. Each world needs the Simple Voice Chat plugin or mod, a compatible QuMine Server runtime with the JVM probe and a private bridge. Players install the matching client mod. Gateway forwards voice datagrams without reading audio. Voice traffic never wakes a world or counts toward game activity.

## Setup

Start with [public Java routing](routing.md). Confirm you can join `survival.example.org` and replace that placeholder throughout. Update the [MinecraftRoute CRD](upgrades.md) before enabling the listener. Merge the following into the existing Gateway Helm values and upgrade the release, keeping its namespace policy.

```yaml
voiceChat:
  enabled: true
  port: 24454
```

Allow UDP 24454 through the load balancer and firewall. Preserve the client's source IP and port across replicas. Keep one replica if Bedrock is also enabled. For a manual Gateway the listener protocol is `gateway.qumine.io/SimpleVoiceChat`.

In the world's Simple Voice Chat server configuration, set the following properties and restart the world after setup.

```properties
port=24454
bind_address=127.0.0.1
voice_host=survival.example.org:24454
```

### Operator-managed world

Follow the [Operator voice guide](https://operator.qumine.io/docs/voice/). Upgrade the MinecraftServer CRD and Operator together with compatible Server images. Enable Gateway integration, choose a gateway-backed class and set `spec.voiceChat: true` on the MinecraftServer. Install the plugin separately. The Operator reserves ports 24454 and 24455 and exposes the private bridge on the headless Service. Let it manage the route.

### Manually managed world

The [standalone Server chart](https://server.qumine.io/docs/helm/) has no built-in relay switch or bridge ports. Use a maintained overlay on the rendered manifests or your own workload. Keep the overlay in the upgrade path.

1. Keep `games/survival-server` internal (`ClusterIP`). Never add bridge ports to a public Service. Restrict **both TCP and UDP 24455** at the Pod to trusted Gateway Pods in `qumine-system` using enforced network policies. The registration stream lacks TLS. Use an isolated or encrypted network and restrict route and EndpointSlice writers.
2. Append `{name: QUMINE_VOICE_RELAY, value: "true"}` to the `server` container's `env` list on the Java StatefulSet. Preserve existing variables.
3. Append these two entries to the **same Service's** `spec.ports` alongside the existing named game port. Use separate list additions in your overlay so the two protocols survive rendering. Both targets must reach the ready Java Pod.

```yaml
- {name: voice-control, protocol: TCP, port: 24455, targetPort: 24455}
- {name: voice-media, protocol: UDP, port: 24455, targetPort: 24455}
```

Extend only `games/survival-public` from the routing guide. Add the voice parent and `voiceChatPort` to its source. Keep any other settings and leave the quickstart's `survival` route and the second world alone. Save the updated route as `survival-public.yaml`.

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

Each Gateway replica learns player registrations from ready bridges. A hostname selects which routes attach to a listener. Voice packets carry an ID instead of a hostname. Gateway drops unknown or conflicting IDs. A new registration can take a moment to arrive. Route drain, loss of readiness or a changed client address can interrupt audio. A stopping Gateway Pod keeps relaying voice while its Java sessions drain.

## Compatibility

Simple Voice Chat 2.6 uses player IDs. The **experimental 2.7 adapter** handles connection IDs for protocol 21 and checks compatibility with protocol 20. Plugin changes can disable registration. Verify the exact build with real clients before rollout. See [capacity limits](connections.md#voice) and the [Server reference](https://server.qumine.io/docs/reference/).

## Validation and rollback

Confirm both parents have current `Accepted`, `ResolvedRefs` and `Programmed` conditions set to True. Check `voice.probe` in the authenticated Server status API. Look for [subscriptions, registrations and traffic](monitoring.md#reading-the-signals) on each replica. Avoid summing registration counts across replicas.

With two signed-in players, test proximity audio in both directions, then reconnect and verify isolation between worlds. Check the public UDP path and the private TCP/UDP pair separately if audio fails.

To roll back, first move affected worlds to working dedicated voice endpoints or disable voice in those worlds. Update the plugin address and bind settings, restart and verify. Remove the voice parent and bridge port from each manual route, then remove its bridge configuration. For managed worlds disable the feature through the Operator. Disable the shared listener only after its last user has migrated.
