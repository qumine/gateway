# MinecraftRoute and listeners

A `gateway.qumine.io/v1alpha1` MinecraftRoute (`mcroute`) sends hostnames to one backend Service. See [two complete routes](routing.md#add-one-route-per-world) or the [API schema](../charts/gateway/crds/gateway.qumine.io_minecraftroutes.yaml).

## Route fields

| Field under `spec` | Meaning |
| --- | --- |
| `parentRefs` | Required. 1–8 unique Gateway references with explicit namespace and name. Select listeners by `sectionName` only. Several references to the same Gateway must each name a section. |
| `hostnames` | Required. 1–16 unique DNS names with labels up to 63 characters. No IP addresses. Quote wildcards in YAML. |
| `backendRef` | Required. `name` and TCP `port` of a Service in the route's namespace. All route ports are integers from 1 to 65535. |
| `bedrockPort` | Service port for both TCP and UDP. Equal to `backendRef.port` for a native Bedrock route, which skips Java listeners. |
| `voiceChatPort` | Private TCP and UDP [bridge](voice.md) port on the same Service. |
| `proxyProtocol` | `None` (default) or `V2`. Enable V2 only if the Java backend expects the header, for example Paper with `proxies.proxy-protocol`. Restrict direct access to trusted proxies. |
| `drain` | Defaults to false. When true, new joins treat the backend as unavailable. Check the [acknowledgement](status.md#draining-a-route) before stopping a world. |
| `activityReportInterval` | Duration from 30s to 1h. Omit to disable [activity reports](status.md#counters). |
| `unavailable` | Response settings below. Without this block, Gateway closes Java connections and returns 503 for Bedrock requests while the backend is unavailable. |

### Unavailable response

Set these fields under `spec.unavailable` on a route you manage yourself. If [QuMine Operator](https://operator.qumine.io/docs/gateway/#customize-lifecycle-messages) manages the route, use its class settings instead. The Operator picks the messages for the current state and can overwrite direct edits.

- `motd` appears in the server list. Up to two lines and 512 characters. Java supports § formatting.
- `disconnectMessage` tells players when to retry. Up to 512 characters. Both text fields allow newlines and reject other control characters.
- `sleepingMOTD` and `startupMessage` replace `motd` and `disconnectMessage` when a join can request a wake. The same text limits apply. Bedrock players see the original messages if the wake policy is `Disabled`. The messages follow the route settings, so they don't confirm that a controller has started the world.
- `javaMaxPlayers` sets the capacity shown on Java 1.7+ server lists. A nonnegative integer, zero by default. Online players always show as zero.
- `javaIcon` is a 64×64 PNG as a single-line `data:image/png;base64,...` URI, up to 24,598 characters including the prefix. The CRD checks the header and length, and Gateway omits images it cannot decode. Legacy pings only get the message.
- `bedrockVersion` (dotted numbers, up to 32 characters) and `bedrockProtocol` (positive integer) must be set together. They are a fallback until a replica has seen a live status for that route UID. Without either, the version is empty and the protocol is zero.
- `wakeOnJoin` defaults to false. A controller must act on [wake requests](status.md#counters).
- `bedrockWakePolicy` restricts the Gateway's [wake policy](bedrock.md#wait-for-startup) to `Disabled`, `OnJoin` or `OnDiscovery`. The more restrictive setting wins. Omit it to inherit the Gateway policy.
- `bedrockJoinWaitTimeout` requests a [Bedrock join wait](bedrock.md#wait-for-startup) longer than zero and up to 30s. Omit it to fail joins at once while unavailable.
- `holdTimeout` enables [Java holds](hold.md) for a positive duration up to 10m. Omit it to disable holding.

This example goes under `spec` on a route with a wake controller. Choose a version pair that matches your Bedrock backend. Ready backends answer with their own status.

```yaml
unavailable:
  motd: "Survival is offline"
  disconnectMessage: "Please try again later."
  wakeOnJoin: true
  sleepingMOTD: "Survival is sleeping. Join to start."
  startupMessage: "Starting Survival. Please join again shortly."
  javaMaxPlayers: 24
  bedrockVersion: "26.60"
  bedrockProtocol: 944
```

## Listener attachment

Without a section name, a route attaches to every compatible listener. The listener must admit the MinecraftRoute kind and the route's namespace. Gateway API admits only the `Same` namespace by default, the Helm chart sets `All`, and `Selector` matches namespace labels. If no selected listener is compatible, the route reports `NotAllowedByListeners`.

| Protocol | Public sockets | Requirements |
| --- | --- | --- |
| `gateway.qumine.io/Minecraft` | TCP | Java on `backendRef.port` |
| `gateway.qumine.io/Bedrock` | HTTP or HTTPS and UDP on one port | `bedrockPort` and advertised IPs |
| `gateway.qumine.io/SimpleVoiceChat` | UDP | `voiceChatPort` paired with a ready Java endpoint |

Any other protocol gives `UnsupportedProtocol`. Listener TLS fields give `UnsupportedValue`, so configure [Bedrock HTTPS](helm.md#bedrock-and-upgrades) on the process. Gateway rejects `spec.addresses` and leaves `status.addresses` unset. Publish addresses through a Service. ListenerSets and ReferenceGrants are unsupported.

On a shared port, the first accepted listener in spec order sets the protocol. An incompatible listener or failed socket bind gets `PortUnavailable`. Duplicate listener hostnames get `HostnameConflict`. Across Gateways in one process the older Gateway keeps the port.

## Hostname precedence

1. Gateway reads the address in the Java handshake before the first `?` or NUL, the login of [Minecraft 1.3 to 1.6](connections.md#minecraft-13-to-16), or the Bedrock signaling Host. It removes the port and trailing dot and lowercases the name. For Java 26.4 clients that follow an SRV record, use the resolved target. Properties such as `_o` and `_id` never select routes.
2. The most specific listener on the port wins, even if it has no matching route. Listener and route hostnames must intersect. An exact match wins, then the longest wildcard suffix. `*.example.org` covers one or more extra labels but not `example.org` itself.
3. If routes claim the same hostname on a listener, the oldest wins, then the first by namespace and name. A parent without a section name reports a conflict lost on any of its listeners. See [status](status.md#route-conditions).

## Backend selection

Gateway matches Service port numbers and protocols, then uses port names to find the target ports on EndpointSlices, so give each port a unique name. A paired TCP/UDP port needs both targets in the same slice. Gateway uses the first address (IPv4 or IPv6) of each ready endpoint and counts unset readiness as ready. It skips slices left by an earlier Service of the same name.

An absent Service or port gives `BackendNotFound`. A wrong protocol, missing half of a pair or ExternalName Service gives `UnsupportedProtocol`. Gateway reports failures in order of `backendRef`, `voiceChatPort`, then `bedrockPort`. An accepted route can still have unresolved references.
