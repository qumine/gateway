# QuMine Gateway reference

[Back to the quickstart](quickstart.md) · [Helm guide](helm.md) · [Release guide](releases.md)

A Kubernetes gateway for Minecraft. It routes Java Edition TCP connections by the hostname in the client's handshake, and Bedrock Edition joins (NetherNet) by the hostname of their HTTP signaling request, relaying their UDP media. An optional Simple Voice Chat listener routes UDP by server-confirmed IDs.

- The platform team owns a `GatewayClass` (`controllerName: gateway.qumine.io/minecraft`) and `Gateway`s with [protocol-specific listeners](#routing).
- `MinecraftRoute`s (`gateway.qumine.io/v1alpha1`, defined in `api`) attach to those Gateways through `parentRefs`.

The operator writes routes for `MinecraftServer`s. Self-hosters can write them by hand, because the gateway does not depend on the `qumine.io` group. See the [MinecraftRoute contract](../api/gateway/v1alpha1/minecraftroute_types.go).

- [Architecture](#architecture)
- [Routing](#routing)
- [Data plane](#data-plane)
- [Simple Voice Chat data plane](#simple-voice-chat-data-plane)
- [Bedrock data plane](#bedrock-data-plane)
- [Status and the Programmed acknowledgement](#status-and-the-programmed-acknowledgement)
- [Running it](#running-it)
- [Guarantees and limits](#guarantees-and-limits)
- [Develop](#develop)

## Design notes

[Holding Java clients](hold.md) · [Bedrock setup](bedrock.md) · [Shared voice relay](voice.md)

## Architecture

```
 informer cache ──► watcher ─────► routing.Snapshot ──► data plane (every replica)
 (Gateways, routes,   (pure Build)    │                    sockets per listener port,
  Services, slices,                   │                    Java handler per connection,
  Namespaces)                         │                    Bedrock signaling + UDP relay
                                      │                         │
                                      ├──► replica Lease ◄──────┤ watermark, liveness
                                      ├──► counters ◄───────────┘ wake requests, counted connections
                                      └──► status writer (elected replica only)
```

| Package | Role |
|---|---|
| `minecraft` | Wire protocol before encryption: VarInt framing, handshake, legacy `0xFE` ping, status and login-disconnect packets, following client login frames up to the Encryption Response, and the packets of a hold (offline Login Success, configuration keep-alive, Transfer and Disconnect) with their per-version IDs (`hack/hold-packets.sh`) |
| `proxyproto` | PROXY protocol v2 headers |
| `nethernet` | The pure parts of the Bedrock edge: SDP offer and answer rewrites, the STUN Binding Request USERNAME, the `/v1/join` status JSON |
| `routing` | `Build`: Gateways, routes, Services and EndpointSlices → an immutable `Snapshot` (port tables, bindings, desired status), with Gateway API hostname matching. Pure and unit tested. `Watcher`: rebuilds the snapshot when the informer cache changes and applies it |
| `dataplane` | Java TCP proxy, Bedrock signaling and media relay, Simple Voice Chat UDP relay and socket lifecycle |
| `replica` | Replica Lease, watermark and serving gate |
| `status` | Status writer for routes, Gateways and GatewayClasses with the Programmed acknowledgement, and its leader election loop |
| `activity` | Wake requests and activity counters |
| root (`gateway.go`, `rbac.go`) | `New` and `Run`: the wiring and the ordered start and stop, shared by the binary and the envtest suite; RBAC markers |
| `cmd/gateway` | The binary: flags |

**Every replica** watches the cluster, builds snapshots and serves connections from its own cache. A new snapshot takes effect atomically for new connections. Sockets open and close at runtime as listeners change. Existing Java connections and Bedrock media sessions survive configuration changes. Voice checks the active snapshot on every packet.

**One elected replica** writes the status of routes, Gateways and GatewayClasses. It runs its own election loop (client-go `leaderelection` on the Lease `qumine-gateway-<scope hash>`), not a controller-runtime manager's, because losing that election exits the process and would drop every player.

**Any replica** writes the counters (`status.wakeRequests`, `status.activity`), with optimistic concurrency and retries on conflict.

## Routing

- **Attachment.** A route attaches through each `parentRef` to the named listener (`sectionName`), or, without one, to every listener of the Gateway that allows it. `gateway.qumine.io/Bedrock` listeners only list routes with `bedrockPort`: a route without it is not attached to them (nor counted in their `attachedRoutes`), and a `parentRef` that names only such a listener gets `Accepted=False` (`NotAllowedByListeners`). A listener allows a route when its `allowedRoutes.kinds` include `gateway.qumine.io/MinecraftRoute` (the default for this protocol) and `allowedRoutes.namespaces` admits the route's namespace (`Same` (the default), `All`, `Selector` on namespace labels, `None`). The route's hostnames are intersected with the listener's hostname, if the listener has one.
- **Hostnames.** Java routes use the primary hostname before the first `?` or NUL in the handshake. Bedrock routes use the signaling request's `Host` header. Gateway removes the port and trailing dot and lowercases the result. Java connection properties, including `_id` and the SRV origin `_o`, never form part of the hostname in logs or route lookups. An exact hostname beats a wildcard. `*.example.com` matches any hostname with that suffix and at least one more label, as the contract and Gateway API specify. Among wildcards the longest suffix wins. Among listeners sharing a port, the one with the most specific hostname decides, also when it has no route for the hostname. A parent counts as served (`Programmed=True`) only for hostnames that reach its listeners that way, and only while the status writer's replica has the socket of such a listener open (while that replica does not serve, as it last saw the socket, so a socket it never saw open does not count).
- **Conflicts.** Per listener, the oldest route (by `creationTimestamp`, then namespace, then name) keeps a contested hostname. A route that loses a hostname on a listener lists it in `conflictedHostnames` of the parent entries that attach it to that listener. It reports `PartiallyInvalid=True` (reason `HostnameConflict`), or `Accepted=False` with that reason when it has no hostname left. Messages never name the other route, which may belong to someone else. For a whole-Gateway parent, a hostname lost on any one of its listeners is listed.
- **Backends.** The route's Service port (its number over TCP; another port may share the number over UDP) is mapped to the target port of the matching EndpointSlice port (by port name). A slice whose owner is another Service of that name (the predecessor of a recreated Service) is skipped. Only ready endpoints are used (an unset `ready` counts as ready). The first address of each endpoint is used; IPv4 and IPv6 slices are supported. A missing Service or port gives `ResolvedRefs=False` (`BackendNotFound`; `UnsupportedProtocol` for a number that only exists over another protocol, and for ExternalName Services). The route stays accepted and answers with its unavailable response.
- **Bedrock backends.** A route with `bedrockPort` also resolves that Service port, over TCP (signaling) and over UDP (media) with the same number, each mapped by its port name to the slices' target ports. An endpoint is used only when its slice has both target ports. A missing port gives `ResolvedRefs=False` with a message starting `bedrockPort:`: `BackendNotFound` when the number exists over neither protocol, `UnsupportedProtocol` when TCP or UDP is missing. A failure of `backendRef`'s port is reported first. Java listeners use only `backendRef`'s port, Bedrock listeners only `bedrockPort`.
- **Listeners.** Only the following protocols are supported. Unknown protocols get `Accepted=False` with reason `UnsupportedProtocol`.

| Protocol | Public sockets | Route requirements |
| --- | --- | --- |
| `gateway.qumine.io/Minecraft` | TCP | Java backend on `backendRef.port` |
| `gateway.qumine.io/Bedrock` | HTTP or HTTPS over TCP and UDP media on the same port | `bedrockPort` and configured `--bedrock-advertise-addresses` |
| `gateway.qumine.io/SimpleVoiceChat` | UDP | `voiceChatPort` and a [voice bridge](voice.md) paired with a ready Java endpoint |

Gateway rejects listener `tls` fields (`UnsupportedValue`). To enable HTTPS for Bedrock, mount the certificate and key using `--bedrock-tls-dir`. Missing advertised addresses leave Bedrock listeners unaccepted (`UnsupportedAddress`). Expose the gateway with a Service. A Gateway that sets `spec.addresses` is rejected.

Listeners sharing a port must use the same protocol. The first accepted listener in spec order sets the protocol. An incompatible listener gets `PortUnavailable` and a duplicate hostname gets `HostnameConflict`. An older Gateway keeps the port across Gateways in the same process. A bind failure on any required socket also reports `PortUnavailable`.

## Data plane

For each connection:

1. **Handshake.** Any protocol number is accepted for the Java 1.7+ handshake layout with status, login or transfer intent. Gateway reads it within `--handshake-timeout` and allows 4096 bytes for the address, including Java 26.4 properties or a mod-loader suffix. A ready backend gets the original handshake byte for byte and must support that client version. A first byte of `0xFE` is a legacy ping, unless the next two bytes continue a modern handshake frame (frames of 126 + 128·n bytes start with `0xFE` too). The 1.6 form carries a hostname and is forwarded to an available backend, or answered with the unavailable MOTD in the legacy kick format. Older forms carry no hostname and are closed gracefully. Malformed input, an unknown hostname, or a replica that is not serving closes the connection.
2. **Backend.** It dials a ready endpoint (random start, up to two tries, `--backend-dial-timeout` each) and forwards to it only if, once the dial succeeded, it is still a ready endpoint of the same route, with the route's settings at that point. With `proxyProtocol: V2` it first writes a PROXY v2 header with the client's address and the address the client connected to. It replays the bytes already read and copies both ways. A clean end of one direction half-closes the other side, which then has 30 seconds to finish. An error tears down both sides.
3. **Unavailable response.** This applies when the route has `spec.drain`, no ready endpoint, an unresolved backend, or the dial fails, and when, while the dial ran, the route was drained, deleted or recreated, or the dialed endpoint stopped being ready. The response follows the route as it is after the dial, or as it was before, when it was deleted. A replica that stopped serving or began shutting down while the dial ran forwards nothing and requests no wake: it transfers a join it can hold to another replica right after the login, even if it serves again by then, and closes other connections.
   - Status intent: the Status Request is answered with `version.protocol` set to the client's protocol, `players` 0/0 and `description` set to `unavailable.motd` (§ codes pass through), and the Ping with a Pong.
   - Login or transfer intent: with `unavailable.holdTimeout`, the gateway holds the player until the backend is available (below). Otherwise, or for clients it cannot hold, it sends a login Disconnect with `unavailable.disconnectMessage` as a JSON text component.
   - Without `spec.unavailable`, the connection is closed.
   - **Hold** applies only to the [verified protocol profiles](hold.md#who-is-held). An unrecognized client still requests a wake if configured and receives a login disconnect.
     - The gateway answers Login Start with an offline Login Success (no authentication, no encryption) and keeps the client in the configuration phase, which the client shows as a loading screen, with a keep-alive every 10 seconds.
     - Every 500 ms it checks for a ready endpoint on the undrained route. After a successful test dial, it sends a Transfer to the primary handshake hostname and port. Starting with 26.4, the packet includes the connection properties. The new connection has transfer intent and the backend handles authentication.
     - After `holdTimeout`, or when the route stops asking for holds, disappears or is recreated, the client gets a configuration Disconnect with the current `disconnectMessage` (the last one, if the route disappeared).
     - On shutdown, or when the replica stops serving, held clients are transferred right away, so they reconnect through another replica.
     - At most `--max-held-connections` clients per replica; further joins get the login Disconnect.
   - The gateway half-closes and drains the client before closing, so the client reads the response instead of a reset.
4. **Wake requests.** A join (login or transfer) that gets the unavailable response of a route with `wakeOnJoin` increments `status.wakeRequests`. Each replica increments at most once per route per 10 seconds. Joins inside that window are folded into one increment at its end, so every join is followed by an increment. Status pings never count.
5. **Counted connections.** For logins, the gateway parses client frames (plain and uncompressed at this point) until the Encryption Response (login packet `0x01`) and then copies the stream unparsed. It gives up after 16 frames or on a frame over 32 KiB. A connection is counted once it stays open 60 seconds after its Encryption Response, and stops counting when it closes.
6. **Activity**, only while `spec.activityReportInterval` is set. Each replica that serves the route ticks every interval:
   - It increments `reportSequence` unless another replica already moved it since its previous tick (seen as a value above what it last saw or wrote).
   - It increments `activeSequence` while it holds counted connections.
   - It increments `activeSequence` once more, at once, when its last counted connection closes.
   - A replica that no longer serves the route (its listener was removed or moved) keeps incrementing `activeSequence` for the counted connections it still holds, also those that became counted after the move, while the route asks for activity and at its current interval, but no longer `reportSequence`.
7. **Shutdown.** While open connections drain (`--shutdown-timeout`), the replica counts them as a replica that no longer serves their routes. Then it writes what is still owed, best effort, within 5 seconds after the last wake folded into a 10-second window is due: up to eight writes at a time, at most four of them for routes whose writes time out, failed writes retried, and writes refused with a client error other than a timeout, throttling or a conflict dropped. Serving ends before the drain, and with it new wakes, and the replica deletes its Lease (within 5 seconds), so after a drain of 10 seconds or more this takes at most 5 seconds, and the whole stop at most `--shutdown-timeout` + 10s after SIGTERM. The elected replica releases its election Lease meanwhile, within `--leader-elect-renew-deadline`.

## Simple Voice Chat data plane

The optional [shared voice relay](voice.md) reads registrations from ready backend endpoints and forwards UDP by voice header ID. It does not participate in the Java byte stream or lifecycle counters.

## Bedrock data plane

Bedrock clients from 26.60 join over NetherNet: an HTTP request for the server's status (`GET /v1/join`), then `POST /v1/join/{networkID}` with a WebRTC SDP offer, answered with an SDP answer, then WebRTC (ICE, DTLS, SCTP) over UDP. Bedrock Dedicated Server or the world's Geyser Standalone sidecar answers them. The gateway routes, relays and wakes, and reads no more than the hostname, the SDP candidates and ICE username fragments, and STUN usernames. Login data and the game stay end to end between client and server (DTLS). Each Bedrock listener port gets a TCP socket for signaling and a UDP socket for the media relay; `--bedrock-advertise-addresses` must name the IPs clients reach them at.

1. **Signaling** (HTTP/1.1 by default, HTTPS when `--bedrock-tls-dir` points to a directory with `tls.crt` and `tls.key`). HTTPS requires matching SNI and Host values (421 on mismatch). Headers are limited to 8 KiB and read within 5 seconds, bodies to 64 KiB; the rest of a request and the exchange with the backend each have `--handshake-timeout`.
   - The route is looked up by the `Host` header, normalized like the Java handshake address (port, trailing dot and case dropped). No `Host` (a join by IP), an unknown hostname or a replica that is not serving gives `404`.
   - `GET /v1/join`, if the route's Bedrock backend is available (not drained, a ready endpoint, the dial succeeds and, as for Java, the route is unchanged after the dial): the request is forwarded to it with `X-Forwarded-For` set to the client's IP (incoming `X-Forwarded-*`, `Forwarded` and hop-by-hop headers are dropped; `Host` is kept, Geyser's MOTD reads it), and its response passed back. Otherwise it answers `200 application/json` with the status JSON: `name` is `unavailable.motd`, 0/0 players, and `protocol` and `version` repeat the last status this replica got from that route's backend (0 and "" until then). Discovery wakes only with both `wakeOnJoin` and `--bedrock-wake-policy=OnDiscovery`. Without `spec.unavailable` it answers `503`.
   - `POST /v1/join/{networkID}` (one opaque path segment, else `400`; `Content-Type: application/sdp`, else `415`; over 64 KiB `413`):
     - unavailable: with `wakeOnJoin` and either `OnJoin` (default) or `OnDiscovery` a wake request, and `503 text/plain` with `unavailable.disconnectMessage`. The player joins again once the server runs;
     - available: the offer is forwarded without its ICE candidates (`a=candidate`, `a=end-of-candidates`), so the backend learns only the relay's address, from its connectivity checks. A `200` answer comes back with its candidates replaced by one host candidate per advertise address on the listener's port, and its ICE username fragment is registered with the relay for 30 seconds. An answer without a username fragment (or otherwise invalid) gives `502`; any other backend status passes unchanged. An offer or answer over 200 lines or with a NUL byte is refused;
     - over a session limit (below), or while the listener is closing: `503` before the backend is asked.
   - Other paths give `404`, other methods `405`.
2. **Relay.** The first datagram from a client address must be a STUN Binding Request whose `USERNAME` starts with a registered username fragment; it binds that address to the backend endpoint the answer came from, through a UDP socket of its own, and a fragment binds once. Every later datagram from the address goes to that backend, and every datagram from there back to the client. Anything else (unknown fragments, non-STUN first datagrams, datagrams over 1500 bytes) is dropped, so the relay only sends to backends an answer named in the last 30 seconds. The client's STUN source IP need not match its signaling IP (carrier NAT can differ between TCP and UDP).
   - A session ends after 60 seconds without a datagram either way (ICE consent checks run every few seconds), or when its backend socket fails.
   - **Limits:** 8 sessions per client IP (that of the join), and `--bedrock-max-sessions` per replica, joins waiting for their first datagram included.
   - **Counting:** a session that lasts 60 seconds becomes a counted connection, like a Java login after its Encryption Response, for activity reports and idle sleep; it stops counting when it ends.
3. **Listener changes and shutdown.** When a Bedrock listener closes (removed, moved, or this replica stops serving), its signaling socket closes at once and its requests finish, while its relay keeps relaying established sessions on its UDP socket until the last one ends; if the listener comes back meanwhile, the same relay serves it. On shutdown the same happens, and sessions still open after `--shutdown-timeout` end, like Java connections.
4. **Replicas.** Kubernetes distributes routes and endpoint changes. Each replica owns its own signaling and UDP sessions. The replica handling the join POST must receive the corresponding UDP traffic. Service affinity cannot guarantee the same choice across TCP and UDP. The chart requires one replica when Bedrock is enabled. See [session ownership](bedrock.md#replicas).

## Status and the Programmed acknowledgement

Route parent entries carry `Accepted`, `ResolvedRefs`, `PartiallyInvalid` (only while hostnames are lost) and `Programmed`, all with `observedGeneration`, plus `conflictedHostnames`.
- The writer only touches entries with its controller name for Gateways it manages: every Gateway, or only the `--gateway` one. Entries of other controllers and other deployments are kept.
- Writes are JSON merge patches that carry `metadata.resourceVersion`, so concurrent writers conflict and retry instead of overwriting each other.
- Gateways get `Accepted`, `Programmed`, and per listener `supportedKinds`, `attachedRoutes` (routes selected by `allowedRoutes` and `parentRefs`, conflicted routes included) and the conditions `Accepted`, `Programmed`, `ResolvedRefs` and `Conflicted`.
- GatewayClasses get `Accepted`.

**Watermark.** Each replica keeps one Lease, `qumine-gateway-replica-<replica name>`, in the lease namespace. The Lease is labelled `gateway.qumine.io/replica-scope=<hash of the served Gateway, or of "*">` and owned by the Pod. It is renewed every `--replica-lease-renew-interval`. Its annotation `gateway.qumine.io/applied-route-resource-version` is the replica's watermark: **the highest `metadata.resourceVersion` among all MinecraftRoutes in the informer cache listing that the snapshot currently used by its data plane was built from**.

- The cache is always a consistent state of a single watch stream, so every route change up to the watermark is reflected in that snapshot.
- The watermark is published after the snapshot took effect.
- It is published immediately (at most every 100 ms) while a served route waits for its acknowledgement, and otherwise with the regular renewal.
- It can go down when the newest route is deleted, which is harmless: the guarantee above still holds.

**The comparison.** For a route at generation N, the writer records the resourceVersion at which its own informer first delivered generation N (`r_N`), and when.
- `r_N` is the change that produced N, or a later one when the writer started after it, which only makes the check stricter.
- The writer writes `Programmed` at N (True when served on that parent, as under Routing, else False with reason `NotProgrammed`) only when its own snapshot holds generation N and every live replica Lease of the scope has a watermark ≥ `r_N`.
- That Lease list comes from an API read that started after the observation. Until then, an earlier `Programmed` condition is left as it was. `Accepted` does not wait.

**Liveness without cross-clock comparison.**
- The writer treats a Lease as live while it saw the Lease change (by its own clock) within `leaseDurationSeconds` + 1 s. Lease time fields are never compared across clocks, so after a failover the new writer waits up to one lease duration for replicas that died just before.
- It leaves a Lease out only on a fresh Lease list read that started after that time, so a stalled watch cannot hide a replica that still renews, or one that recreated its deleted Lease.
- A Lease that disappears counts with the watermark the writer last saw for `leaseDurationSeconds` + 1 s after the writer finds it gone (a deletion event, or a list without it), as its replica may still serve, also after a renewal the writer missed: a Pod deleted while its node is cut off from the API server keeps running. A new writer cannot have seen Leases deleted before it started watching, so it acknowledges nothing for `--replica-lease-duration` + 1 s after that.
- A replica stops accepting new connections (it closes its sockets and reports not ready) one second before its lease duration has passed since the start of its last successful renewal. From that deadline on it routes no connection and forwards no dial that was still running, even while a switch to serving is still opening sockets.
- Before it serves again, or for the first time, it runs a barrier, also when a renewal lands after the deadline, and when its Lease was deleted and it creates a new one. It writes its Lease, makes a fresh API list of all MinecraftRoutes, waits until its cache holds every listed route at the same or a newer resourceVersion (and no route the list no longer has, unless that route was created after the list), and then waits for a snapshot built after that. While a listed route is missing from the cache it lists again, up to three times, since the route may have been deleted after the list.
- So a replica that the writer did not see when it fetched the Lease list cannot serve anything older than the change being acknowledged.
- A stopping replica closes its sockets and deletes its Lease.

**Assumptions.**
- resourceVersions are compared numerically, as unsigned decimal integers, within one resource type (MinecraftRoutes, and replica Leases to tell a list from a newer watch event). This holds for etcd-backed API servers, where they are etcd revisions, although Kubernetes calls them opaque. A route whose resourceVersion does not parse is never acknowledged, and a barrier that lists or caches one fails, so the replica does not serve.
- Clocks may differ between replicas but must run at about the same rate.
- All deployments of one scope run the same version.

## Running it

`config/` holds one Deployment per Gateway: `qumine-gateway-minecraft` for `qumine-system/minecraft`.
- Its Pods carry `gateway.networking.k8s.io/gateway-name: minecraft`; the operator's server NetworkPolicies only admit Pods with that label.
- A `LoadBalancer` Service with `externalTrafficPolicy: Local` keeps players' addresses for PROXY v2.
- It includes RBAC generated from the markers in `rbac.go`, and a PodDisruptionBudget.
- The Deployment and the Service list 25565/TCP (`minecraft`) and 19132 over TCP (`bedrock`, signaling) and UDP (`bedrock-rtc`, media). The Service has `sessionAffinity: ClientIP`; see "Replicas" under "Bedrock data plane" for what it does not ensure.
- `config/samples` holds a GatewayClass and the Gateway, with listener `java` (`gateway.qumine.io/Minecraft`) on 25565 and listener `bedrock` (`gateway.qumine.io/Bedrock`) on 19132, the port Bedrock clients try first, both admitting routes from all namespaces; the file shows how to restrict that with a selector. Classes name the Bedrock listener in `exposure.gateway.bedrockSectionName`.
- The `bedrock` listener stays `Accepted=False` (`UnsupportedAddress`) until the gateway gets `--bedrock-advertise-addresses`: the shipped command sets it empty, so patch the IPs clients reach the Service at (its LoadBalancer IPs) into the args, as below. Run one replica while Bedrock is served (see "Replicas").
- To serve another Gateway, copy `config/gateway` and change the name, `--gateway` and the label.
- List every listener port in the Deployment and the Service.

The Deployment uses two replicas and rolling updates for Java. To serve Bedrock from the raw manifests, set one replica, replace the rolling strategy and supply the public IP together. This restarts the gateway and interrupts connections. The address below is an example. For repeat deployments, keep these changes in your deployment overlay or use the [Helm chart](helm.md#bedrock-and-upgrades). Applying the original manifests again can conflict with the replica and strategy changes.

```sh
kubectl -n qumine-system patch deploy qumine-gateway-minecraft --type=json \
  -p '[
    {"op":"add","path":"/spec/replicas","value":1},
    {"op":"add","path":"/spec/strategy","value":{"type":"Recreate"}},
    {"op":"add","path":"/spec/template/spec/containers/0/args","value":["--bedrock-advertise-addresses=203.0.113.7"]}
  ]'
```

| Flag | Default | Meaning |
|---|---|---|
| `--gateway` | (all) | Serve only `<namespace>/<name>`. The normal setup is one Deployment per Gateway. Without it, the process serves every Gateway of its classes; do not mix both setups for the same Gateway |
| `--bind-address` | all addresses | IP that listener sockets bind to. Must be an IP address |
| `--lease-namespace` | `$POD_NAMESPACE`, else `qumine-system` | Namespace of the replica and election Leases |
| `--replica-name` | `$POD_NAME`, else hostname | Replica identity. `$POD_UID` makes the Pod own its Lease |
| `--replica-lease-duration` / `--replica-lease-renew-interval` | 20s / 5s | Replica liveness (the interval must be positive, the duration at least 3 renew intervals) |
| `--leader-elect` (+ `-lease-duration`, `-renew-deadline`, `-retry-period`) | true (15s, 10s, 2s) | Status writer election. When enabled, lease duration > renew deadline > 1.2 × retry period > 0 |
| `--handshake-timeout` | 10s | Time to send the handshake, and for unavailable routes to finish the status exchange. Must be positive |
| `--backend-dial-timeout` | 5s | Per endpoint. Must be positive |
| `--shutdown-timeout` | 30s | Positive session drain time. Budget the preStop delay (5s by default), the longer of the drain or a 10s pending wake, and 10s for Lease release and final activity writes. Keep at least 45s of Pod grace. [Helm derives this budget](helm.md#rolling-updates). In raw manifests, adjust `terminationGracePeriodSeconds` when changing either delay. |
| `--max-held-connections` | 1000 | Joining players one replica holds at once (routes with `unavailable.holdTimeout`). Must be positive |
| `--bedrock-advertise-addresses` | (none) | Comma-separated IPs Bedrock clients reach the gateway's Bedrock listeners at (the LoadBalancer IPs), named as ICE candidates in join answers, so not hostnames. At most 16 unicast addresses without zones, each once. Empty, Bedrock listeners are not accepted (`UnsupportedAddress`). A later occurrence replaces the whole list, so args patched in after the command's empty value win |
| `--bedrock-wake-policy` | OnJoin | `OnJoin` wakes on POST. `OnDiscovery` also wakes on GET. `Disabled` suppresses all Bedrock wakes. |
| `--bedrock-tls-dir` | (none) | Directory containing a certificate and key for HTTPS signaling. |
| `--bedrock-max-sessions` | 10000 | Bedrock media sessions one replica relays at once, joins waiting for their first datagram included. Further joins get `503`. Must be positive |
| `--metrics-bind-address`, `--health-probe-bind-address` | `:8080`, `:8081` | `/metrics`, `/healthz`, `/readyz` |

Invalid values stop the process at startup, with exit code 2.

`/readyz` reports the replica's Lease: it fails while the Lease is not live. A replica that cannot reach the API server cannot renew its Lease either. A route whose counter writes fail (rejected, failed, throttled, or not answered within 5 seconds) is logged, counted in `qumine_gateway_status_write_failures_total{kind="counters"}` and retried, and the replica stays ready. A write refused with a client error other than a timeout, throttling or a conflict, or failed with a server error, is retried after a second, then after twice the previous wait up to a minute, until a write succeeds; other failures are retried every second. Routes whose writes time out come after the others and take at most four of the eight writes in flight until one of their writes succeeds, so routes the API server does not answer delay other routes' wakes only until each of them has timed out once: at most 5 seconds per eight routes that start hanging together. A fast failure does not move a route back. In a control plane with several API servers, a replica behind one that cannot reach a status webhook keeps serving, but can neither wake servers nor report its players' activity: if another replica keeps reporting for the route, the operator can put a server to sleep with players on that replica. Readiness does not show this: alert on the metric, for example when `sum by (kind) (increase(qumine_gateway_status_write_failures_total[10m])) > 0` holds for 15 minutes; `kind="status"` counts the elected replica's failed route, Gateway and GatewayClass status writes, and `kind="watch"` its failures to start watching for them.

See [Gateway logs and metrics](monitoring.md) for per-Pod Prometheus and VictoriaMetrics discovery, metric definitions, queries and log levels.

## Guarantees and limits

- Java connections and established Bedrock media sessions can drain until `--shutdown-timeout`. Voice stops forwarding as soon as the listener, route or paired backend is unavailable.
- A replica that cannot renew its Lease stops taking new players within the lease duration. If the API server is unreachable for longer than that, every replica stops accepting new connections. Existing Java and Bedrock sessions continue. Voice also checks the serving lease before forwarding packets.
- Programmed acknowledgements wait for every live replica. A replica whose watch is stuck while its Lease still renews blocks them, and consumers bound their wait (`stopGracePeriod`).
- Each snapshot is rebuilt in full on every relevant change, status-only route changes included (they move the watermark). Cost grows with the number of routes times the rate of route writes, mostly activity reports.
- Not implemented:
  - Gateway `status.addresses`, `spec.addresses`, ListenerSets, Gateway API listener certificate references and ReferenceGrants (backends are always in the route's namespace);
  - accepting a PROXY header from the load balancer in front;
  - connection or handshake rate limits per client (Bedrock has only its session limits);
  - Bedrock joins by IP (no `Host`), and Bedrock across several replicas behind a shared UDP address (see "Replicas");
  - arbitrary TCP and UDP forwarding.
- Counters are per route, not per parent; a route may also have Bedrock and voice parents.

## Develop

```sh
# from the repository root
make gateway-build  # bin/gateway
make manifests      # CRDs and RBAC from markers (controller-gen is a Go tool of the module)
make test           # unit and envtest suites with -race (kube-apiserver 1.36)
make test-compat ENVTEST_K8S_VERSION=1.35.x
make test-compat ENVTEST_K8S_VERSION=1.37.x
make gateway-image  # bin/linux/<arch>/gateway for the Docker daemon, then qumine/gateway:dev from it
```

The image build uses the host Go cache. Make and GoReleaser cross-compile static binaries before Docker runs. The [Dockerfile](../Dockerfile) pins the multi-platform digest of [Chainguard Static](https://images.chainguard.dev/directory/image/static/overview), which supplies the CA bundle. A version change relinks the binary and leaves the base layer reusable. The working directory is `/`.

The Bedrock tests use an `httptest` backend. One test sends signaling and media over loopback TCP and UDP and checks that an active session survives listener removal and reattachment. The protocol, relay, replica, status and activity tests use in-memory connections and a fake clock (`testing/synctest`) to check timeouts, keep-alives, lease expiry and wake requests.

The envtest suite runs the gateway against an isolated Kubernetes API server, real sockets and a fake backend. It installs the CRDs from `charts/gateway/crds` and the GatewayClass and Gateway CRDs from Gateway API. Kubernetes 1.35 is the minimum supported version.

The suite checks that

- GatewayClass, Gateway, listener and route conditions reflect the applied configuration.
- A drain takes effect locally while `Programmed` waits for a lagging replica to catch up.
- A held join requests a wake, then transfers the player back to the server once the drain ends.
- Removing a listener keeps existing sessions open.
- Two deployments sharing a route preserve each other's status. A counted session ending during shutdown advances `activeSequence`.
- The API server accepts the manifests in `config/`.
