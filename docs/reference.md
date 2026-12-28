# QuMine Gateway reference

| Page | Covers |
| --- | --- |
| [Helm values](https://gateway.qumine.io/docs/values/) | Chart settings and defaults, or [download values.yaml](https://gateway.qumine.io/downloads/values.yaml) |
| [Routes and listeners](routes.md) | Route fields, listener attachment, hostname precedence and backend selection |
| [Status and drain](status.md) | Conditions, draining, replica readiness and counters |
| [Connections and limits](connections.md) | Protocol behavior, timeouts and capacity |
| [Command-line flags](flags.md) | Settings for the Gateway process |
| [Kubernetes manifests](manifests.md) | Deploying without Helm |
| [Implementation notes](maintainers/architecture.md) | Internals for contributors |

## Explain a hostname

`explain` predicts how Gateway routes a hostname. It never contacts a game server, requests a wake or writes to Kubernetes. Use the [standalone CLI or kubectl plugin](releases.md#install-the-diagnostics-cli) with the same Gateway scope as the deployment.

```sh
qumine-gateway explain localhost --gateway qumine-system/minecraft
qumine-gateway explain localhost --gateway qumine-system/minecraft --output json --replicas --lease-namespace qumine-system
qumine-gateway explain play.example.org --gateway qumine-system/minecraft --port 25570
qumine-gateway explain bedrock.example.org --gateway qumine-system/minecraft --protocol bedrock
qumine-gateway explain survival.example.org --gateway qumine-system/minecraft --protocol voice
```

For the plugin, replace `qumine-gateway` with `kubectl qumine-gateway`. From source, use `go run ./cmd/qumine-gateway`. The Gateway image includes the same command as `gateway explain HOST`.

### Match the deployment

- Use a concrete hostname without a port.
- Pass the Gateway listener port with `--port`, even if players use another public port. The defaults are 25565 for Java, 19132 for Bedrock and 24454 for voice. The [quickstart](quickstart.md) uses 25565, although its port forward uses 25566.
- Without `--gateway`, the command models one process serving all managed Gateways, which can change port ownership.
- Pass `--bedrock-enabled=false` if the deployment has no Bedrock advertise addresses, also when checking Java port conflicts. The command assumes they are configured.
- Match the deployment's `--bedrock-wake-policy` (default `OnJoin`) and `--bedrock-join-wait-timeout` (default `0s`).

The command uses your usual kubeconfig or `--kubeconfig PATH`. You need cluster-wide list access to GatewayClasses, Gateways, MinecraftRoutes and Namespaces, plus permission to get the referenced Services and list EndpointSlices in their namespaces.

### Read the report

The report shows which Gateway owns the port, which listener decides and which route hostname wins. A more specific listener can leave a host unmatched. A drained route stays unavailable even with ready endpoints. Wake and hold describe what a real client could trigger.

Compare the route generation with the parent's stored `Programmed` condition. A current `False` acknowledges the generation but can mean one replica failed to bind the listener while others still serve that parent. A stale, missing or Unknown condition cannot confirm a drain.

The prediction cannot check listener sockets, replica health or network reachability. It uses separate API reads, so an update in between can skew it.

The default output is text. With `--output json`, read `result`: `noServingListener`, `protocolMismatch`, `noMatchingListener`, `noMatchingRoute`, `unavailable` or `eligible`. A matching route includes backend readiness and parent conditions. A missing condition gives `acknowledged: null`. The report omits endpoint addresses and raw Lease annotations.

The report applies the route's wake restriction. For a new Bedrock POST, `backend.joinWait` shows the requested timeout, administrator cap, whether waiting is enabled and the effective timeout. A full gateway can still refuse the wait, and a client may disconnect sooner.

For [Simple Voice Chat](voice.md), the hostname only checks listener attachment. `backend.voice` counts ready TCP/UDP bridge pairs and ready Java endpoints, and `backend.readyEndpoints` counts the pairs that share a ready Java address. A matching pair does not prove a live subscription, a registration or audio delivery. Java can work while the bridge is unavailable.

A completed explanation exits 0, even for a mismatch. Configuration or API errors exit 1 and invalid arguments exit 2.

### Check replica Leases

Add `--replicas` to either output format to list the replica Leases for the same process scope. This needs permission to list Leases in `--lease-namespace` (default `qumine-system`). Use the deployment's Lease namespace, which is the Helm release namespace, even if the Gateway lives elsewhere. An empty list says nothing about serving replicas.

- `belowCurrentVersion` suggests the replica may lag. A status-only update can also cause it, by advancing the route's resource version. `coversCurrentVersion` describes one watermark only. Missing or invalid versions give `unknown`.
- `open` or `missing` describes the queried port when the Lease was last renewed. An empty port report means no open ports. An older Lease without a report, or a malformed one, gives `unknown`. Check bind metrics before diagnosing a failure.

**Never use this list to decide that a drain is complete.** It cannot reproduce the writer's own observation times or account for deleted Leases still within their safety window.
