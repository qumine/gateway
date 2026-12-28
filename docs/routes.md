# MinecraftRoute and listeners

A `gateway.qumine.io/v1alpha1` MinecraftRoute (`mcroute`) selects one backend Service. See [two complete routes](routing.md#add-one-route-per-world) and the [API schema](../charts/gateway/crds/gateway.qumine.io_minecraftroutes.yaml).

## Route fields

| Field under `spec` | Meaning |
| --- | --- |
| `parentRefs` | Required. Supply 1–8 unique Gateway references with explicit namespace and name. Select listeners by `sectionName` only. Multiple references to the same Gateway must each specify a section. |
| `hostnames` | Required. Supply 1–16 unique DNS names with labels up to 63 characters. IP addresses are invalid. Quote wildcards in YAML. |
| `backendRef` | Required. Set `name` and TCP Service `port` in the route's namespace. All route ports are integers from 1 to 65535. |
| `bedrockPort` | Service port for both TCP and UDP. Equal to `backendRef.port` for a native Bedrock route, which skips Java listeners. |
| `voiceChatPort` | Private TCP and UDP [bridge](voice.md) port on the same Service. |
| `proxyProtocol` | `None` (default) or `V2`. Enable V2 only if the Java backend expects the header, for example Paper with `proxies.proxy-protocol`. Restrict direct access to trusted proxies. |
| `drain` | Defaults to false. Treat the backend as unavailable for new joins. Check the [acknowledgement](status.md#draining-a-route) before stopping a world. |
| `activityReportInterval` | Optional duration from 30s to 1h. Omit to disable activity reports. |
| `unavailable` | Optional response settings below. Without this block Gateway closes unavailable Java connections and returns 503 for unavailable Bedrock requests. |

### Unavailable response

For a MinecraftRoute you manage yourself, configure `spec.unavailable` as shown below. Gateway serves these responses without any change to the Server image.

If [QuMine Operator](https://operator.qumine.io/docs/gateway/#customize-lifecycle-messages) manages the route, use its class settings for sleeping, starting and stopped messages. Operator selects the messages for the current state and can overwrite direct edits to the route.

- `motd` appears in the server list. Use up to two lines and 512 characters. Java supports § formatting.
- `disconnectMessage` tells players when to retry. Use up to 512 characters. Both text fields allow newlines and reject other control characters.
- `sleepingMOTD` and `startupMessage` override `motd` and `disconnectMessage` respectively when a join can request a wake. The same text limits apply. With Bedrock wake policy `Disabled`, players see the original messages. Gateway uses the route settings, so the text cannot confirm whether a controller has started the world.
- `javaMaxPlayers` sets the capacity on Java 1.7+ server lists. Use a nonnegative integer. Online players stay at zero and capacity defaults to zero.
- `javaIcon` supplies a 64×64 PNG as a single-line `data:image/png;base64,...` URI (up to 24,598 characters including the prefix). The CRD checks the header and length. Gateway omits images it cannot decode. Legacy pings only use the message.
- Set `bedrockVersion` (dotted numbers, up to 32 characters) and `bedrockProtocol` (positive integer) together. Each replica prefers the last version pair it remembers for that route UID. Without either source, the version is empty and the protocol is zero.
- `wakeOnJoin` defaults to false. A controller must act on [wake requests](status.md#counters).
- `bedrockWakePolicy` inherits the Gateway policy when omitted. Choose `Disabled`, `OnJoin` or `OnDiscovery`. The more restrictive setting wins.
- `bedrockJoinWaitTimeout` requests a [Bedrock join wait](bedrock.md#wait-for-startup) of up to 30s. Omit it for immediate failure when unavailable.
- `holdTimeout` enables [Java holds](hold.md) for a positive duration up to 10m.

For example, use these settings under `spec` on a manually managed route with a wake controller. Choose a version pair that matches your Bedrock backend. Ready backends answer with their own status.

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

Without a section name, the route selects every compatible listener. The listener must admit the MinecraftRoute kind and namespace. Gateway API defaults to `Same`, the Helm chart sets `All`, and `Selector` matches namespace labels. An incompatible listener alone yields `NotAllowedByListeners`.

| Protocol | Public sockets | Requirements |
| --- | --- | --- |
| `gateway.qumine.io/Minecraft` | TCP | Java on `backendRef.port` |
| `gateway.qumine.io/Bedrock` | HTTP or HTTPS and UDP on one port | `bedrockPort` and advertised IPs |
| `gateway.qumine.io/SimpleVoiceChat` | UDP | `voiceChatPort` paired with a ready Java endpoint |

An unsupported protocol gives `UnsupportedProtocol`. Listener TLS fields give `UnsupportedValue`. Configure [Bedrock HTTPS](helm.md#bedrock-and-upgrades) on the process. Gateway rejects `spec.addresses` and leaves `status.addresses` unset. Publish addresses through a Service. ListenerSets and ReferenceGrants are unsupported.

On a shared port, the first accepted listener in spec order sets the protocol. An incompatible listener or failed socket bind gets `PortUnavailable`. Duplicate listener hostnames get `HostnameConflict`. Across Gateways in one process the older Gateway keeps the port.

## Hostname precedence

1. Gateway reads the address in the Java handshake before the first `?` or NUL, the login of [Minecraft 1.3 to 1.6](connections.md#minecraft-13-to-16), or the Bedrock signaling Host. It removes the port and trailing dot and lowercases the name. For Java 26.4 SRV redirects use the resolved target. Properties such as `_o` and `_id` never select routes.
2. The most specific listener on the port wins even if it has no matching route. Listener and route hostnames must intersect. Exact matches win, followed by the longest wildcard suffix. `*.example.org` covers one or more extra labels and excludes the bare domain.
3. For identical claims on a listener, the oldest creation timestamp wins, then namespace and name in ascending order. A whole-Gateway parent reports a conflict lost on any selected listener. See [status](status.md).

## Backend selection

Gateway matches Service port numbers and protocols, then uses port names to find target ports on EndpointSlices. Give each port a unique name. Each paired TCP/UDP port needs both targets in the same slice. Gateway skips slices owned by a previous Service of the same name. It uses the first address of each ready endpoint (IPv4 or IPv6). Unset readiness counts as ready.

An absent Service or port gives `BackendNotFound`. A wrong protocol, missing half of a pair or ExternalName Service gives `UnsupportedProtocol`. Gateway reports failures in order of `backendRef`, `voiceChatPort`, then `bedrockPort`. An accepted route can still have unresolved references.
