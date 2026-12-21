# QuMine Gateway reference

Look up [Helm values](https://gateway.qumine.io/docs/values/), [chart defaults](https://gateway.qumine.io/downloads/values.yaml) or [command-line flags](flags.md). For a first installation, follow the [quickstart](quickstart.md).

The [latest stable release](https://github.com/qumine/gateway/releases/latest) is available as `ghcr.io/qumine/gateway:latest`. Install the matching chart from `oci://ghcr.io/qumine/charts/qumine-gateway`. See [how Helm selects an image](helm.md#choosing-a-release).

The chart enables Java by default. Set `gateway.javaEnabled=false` with `bedrock.enabled=true` for [separate Java and Bedrock releases](helm.md#separate-java-and-bedrock-releases). Simple Voice Chat requires Java. Every release serving Bedrock requires one replica and numeric advertise addresses.

## Explain a hostname

Use the [standalone CLI or kubectl plugin](releases.md#install-the-diagnostics-cli) with the same Gateway scope as the deployment. For plugin use, replace `qumine-gateway` with `kubectl qumine-gateway`. From source, use `go run ./cmd/qumine-gateway`. The image still supports `gateway explain HOST`. For the [quickstart](quickstart.md), use the listener port 25565 even when the local port forward uses 25566.

```sh
qumine-gateway explain localhost --gateway qumine-system/minecraft
qumine-gateway explain localhost --gateway qumine-system/minecraft --output json --replicas --lease-namespace qumine-system
qumine-gateway explain play.example.org --gateway qumine-system/minecraft --port 25570
qumine-gateway explain bedrock.example.org --gateway qumine-system/minecraft --protocol bedrock
qumine-gateway explain survival.example.org --gateway qumine-system/minecraft --protocol voice
```

For [Simple Voice Chat](voice.md), use the public UDP listener port (default 24454). The hostname checks listener attachment. The report counts ready TCP/UDP bridge pairs and how many share a ready Java address. Voice packets use registrations, so even a matching pair cannot confirm a live subscription, a registration or audio delivery. In JSON, `backend.voice` gives bridge and Java counts. `backend.readyEndpoints` counts pairs sharing a ready Java address. Voice never triggers wake or hold. Java can still work when the bridge is unavailable.

Use a concrete hostname without a port. Java defaults to 25565 and Bedrock to 19132. Omitting `--gateway` models one process serving all managed Gateways, which can change port ownership. The command assumes Bedrock advertise addresses are configured. Pass `--bedrock-enabled=false` if the deployment has none, including when checking Java port conflicts. Match the deployment’s `--bedrock-wake-policy` (default `OnJoin`, also `OnDiscovery` or `Disabled`) and `--bedrock-join-wait-timeout` (default `0s`). The report applies the route’s wake restriction. For a new Bedrock POST, `backend.joinWait` shows the requested timeout, administrator cap, whether waiting is enabled and the effective timeout. A full gateway can refuse the wait, and a client may disconnect sooner.

The report shows which Gateway owns the port, which listener decides and which effective route hostname wins. A more specific listener can leave a host unmatched. A drained route stays unavailable even with ready endpoints. Wake and hold describe what a real client could trigger. The command never contacts a game server, requests a wake or writes to Kubernetes.

Compare the route generation with the stored parent `Programmed` condition. A current `False` acknowledges the generation but can indicate a listener bind failure on just one replica. Other replicas may still serve that parent. A stale, missing or Unknown condition cannot confirm a drain. Separate API reads can span updates, and the prediction cannot verify listener sockets, replica health or network reachability.

Text is the default. With `--output json`, read `result` for `noServingListener`, `protocolMismatch`, `noMatchingListener`, `noMatchingRoute`, `unavailable` or `eligible`. A matching route includes backend readiness and parent conditions. A missing condition gives `acknowledged: null`. Endpoint addresses and raw Lease annotations are omitted.

Add `--replicas` to either format to list replica Leases for the exact process scope. This requires permission to list Leases in `--lease-namespace` (default `qumine-system`). Use the deployment’s Lease namespace even when the Gateway lives elsewhere. An empty list gives no evidence of serving replicas.

- `belowCurrentVersion` suggests possible lag. A status-only update can also advance the route resource version beyond the writer’s first observation of the generation. `coversCurrentVersion` describes one watermark only. Missing or invalid versions give `unknown`.
- `open` or `missing` describes the queried port at renewal. An empty port report means no open ports. A legacy Lease without a report or a malformed report gives `unknown`. Check bind metrics before diagnosing a failure.
- A single list cannot reproduce the writer’s local observation times or account for deleted Leases still within their safety window. Never use this evidence to decide a drain is complete.

Use the usual kubeconfig or `--kubeconfig PATH`. The caller needs cluster-wide list access to GatewayClasses, Gateways, MinecraftRoutes and Namespaces, plus permission to get referenced Services and list EndpointSlices in their namespaces. A completed explanation exits 0 even for a mismatch. Configuration or API errors exit 1 and invalid arguments exit 2.

## Architecture

The platform team supplies a GatewayClass with controller `gateway.qumine.io/minecraft` and a Gateway with named listeners. A MinecraftRoute connects listeners to a Service in the route's namespace. Every replica watches routes and EndpointSlices. One elected replica reports conditions.

## Routing

[Look up MinecraftRoute fields and listener rules](routes.md), including namespace policy, exact and wildcard matches, conflicts and backend port selection.

## Data plane

[Java connections](connections.md#java) carry the original handshake to a ready endpoint. An unavailable route can [customize status and join messages](routes.md#unavailable-response), answer pings, request a wake or [hold the player](hold.md).

Incoming [PROXY v2](helm.md#incoming-proxy-v2) is disabled by default. With trusted CIDRs configured, Gateway checks the TCP peer before reading a header. Only a v2 PROXY command with TCP over IPv4 or IPv6 is accepted. Gateway skips framed TLVs and closes untrusted, plain or malformed connections before routing or waking a server. The header and Minecraft handshake share one deadline. Routing still uses the Java hostname and listener port. The source IP determines hold limits. A route with `spec.proxyProtocol: V2` gets a new header with the original source and destination addresses and ports.

Each replica shares [Java limits](flags.md#connections-and-shutdown) across listeners. A pending slot covers handshake reading, backend dialing and handshake replay, or the local reply and close. Forwarded sessions and admitted holds release the slot. Players waiting on the same route and endpoints share one slot per readiness probe. If no slot is available, the probe retries on the next tick. At capacity, Gateway closes new sockets before reading a hostname or requesting a wake. Existing sessions continue.

A supported join over a hold limit gets the normal retry message and can still request a wake. Status pings never request a wake. See [Helm configuration](helm.md), [refusal metrics](monitoring.md) and the [Grafana dashboard and Prometheus alerts](monitoring.md#dashboard-and-alerts).

## Simple Voice Chat data plane

[Voice limits](connections.md#voice) apply per listener and replica. Use the [bridge guide](voice.md) to add a shared UDP port.

## Bedrock data plane

Under `spec.unavailable`, `bedrockWakePolicy` can restrict the administrator’s wake policy. `bedrockJoinWaitTimeout` requests a [bounded POST wait](bedrock.md#wait-for-startup) after wake. The gateway caps this at `--bedrock-join-wait-timeout` (default 0s, maximum 30s). Java holds are independent.

[Bedrock signaling and media](connections.md#bedrock) must reach the same replica. For [external UDP forwarding](helm.md#bedrock-and-upgrades), set `--bedrock-advertise-port` to the public UDP port. Use the Gateway listener port for `gateway explain --port`. The selected route and endpoint pair must remain available through the first UDP binding. See [native and cross-play routes](bedrock.md).

## Status and the Programmed acknowledgement

The Java, Bedrock and Voice columns summarize per-protocol backend availability. [Read route status](status.md) before draining a backend. Match each condition to the current generation and check endpoint readiness separately.

## Running it

Compare [release manifests and Helm](manifests.md), then review [upgrade and rollback steps](upgrades.md).

## Guarantees and limits

When a route spans multiple Gateways, check [activity reports](status.md#counters) for each Gateway before treating a world as idle.

[Connection limits](connections.md) cover session lifetime, reloads and shutdown. [Replica leases](status.md#replica-readiness) govern new joins and route acknowledgements. They also let peers [report activity during a partial status outage](status.md#counters).

## Design notes

See the [architecture and protocol notes](maintainers/architecture.md) for implementation details.

## Develop

Use the [contributor guide](../CONTRIBUTING.md) to run local checks.
