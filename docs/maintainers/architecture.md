# Gateway implementation notes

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
| `minecraft` | Wire protocol before encryption: VarInt framing, handshake, legacy `0xFE` ping, status and login-disconnect packets, client login frames up to the Encryption Response, and the packets of a hold with their per-version IDs (`hack/hold-packets.sh`) |
| `proxyproto` | PROXY protocol v2 headers |
| `nethernet` | The pure parts of the Bedrock edge: SDP offer and answer rewrites, the STUN Binding Request USERNAME, the `/v1/join` status JSON |
| `routing` | `Build` turns Gateways, routes, Services and EndpointSlices into an immutable `Snapshot` (port tables, bindings, desired status) with Gateway API hostname matching. It is pure and unit tested. `Watcher` rebuilds the snapshot when the informer cache changes and applies it |
| `dataplane` | Java TCP proxy, Bedrock signaling and media relay, Simple Voice Chat UDP relay and socket lifecycle |
| `replica` | Replica Lease, watermark and serving gate |
| `status` | Status writer for routes, Gateways and GatewayClasses with the Programmed acknowledgement, and its leader election loop |
| `activity` | Wake requests and activity counters |
| `explain` | Read-only routing predictions from `routing.Build`, shared by both binaries |
| root (`options.go`, `gateway.go`, `http.go`, `rbac.go`) | Replica options and validation; `New` and `Run`, the wiring and ordered start and stop shared by the binary and the envtest suite; metrics and probe endpoints; RBAC markers |
| `cmd/gateway` | The gateway binary: flags and logging |
| `cmd/qumine-gateway` | The diagnostics CLI |

**Every replica** watches the cluster, builds snapshots and serves connections from its own cache. A new snapshot takes effect atomically for new connections, and sockets open and close as listeners change. Existing Java connections and Bedrock media sessions survive configuration changes. Voice checks the active snapshot on every packet, also while a stopping replica drains.

Each watcher rebuilds every binding and the route watermark on every pass. Only the validation results for Java icons, valid and invalid, carry over from its last snapshot. Changed icons and cache misses go through the same PNG checks as a standalone `routing.Build`.

**One elected replica** writes the status of routes, Gateways and GatewayClasses. It runs its own election loop (client-go `leaderelection` on the Lease `qumine-gateway-<scope hash>`). A controller-runtime manager would exit the process when it loses the election and drop every player.

**Any replica** writes the counters (`status.wakeRequests`, `status.activity`), with optimistic concurrency and retries on conflict.

## Data plane

[Connections and limits](../connections.md) lists the user-visible behavior, timeouts and limits. For each Java connection:

1. **Handshake.** With `--java-proxy-v2-trusted-cidrs`, Gateway first requires a PROXY v2 header from a trusted peer, which supplies the client's address and the address it connected to. The first bytes then decide the format. Malformed input, an unknown hostname or a replica that is not serving closes the connection.
   - **Java 1.7+ handshake.** Any protocol number is accepted. A ready backend gets the original handshake byte for byte and must support that client version.
   - **`0xFE`** is a legacy ping, unless the next two bytes continue a modern handshake frame (frames of 126 + 128·n bytes start with `0xFE` too). The 1.6 form carries a hostname. It is forwarded to an available backend, or answered with the unavailable MOTD in the legacy kick format. Older forms carry no hostname and get one answer for every server.
   - **`0x02`** is a login from 1.3 to 1.6, since no modern handshake frame is two bytes long. It carries a hostname and is routed like a handshake. Its session counts from the key response (`0xFC`), and an unavailable route answers with a kick.
2. **Backend.** Gateway dials a ready endpoint (random start, up to two tries, `--backend-dial-timeout` each). It forwards only if the dialed endpoint is still a ready endpoint of the same route, using the route's settings at that point. With `proxyProtocol: V2` it first writes a PROXY v2 header with the client's address and the address the client connected to. It then replays the bytes already read and copies both ways. A clean end of one direction half-closes the other side, which has 30 seconds to finish. An error tears down both sides.
3. **Unavailable response.** This applies when the route has `spec.drain`, no ready endpoint or an unresolved backend, or when the dial fails. It also applies if, during the dial, the route was drained, deleted or recreated or the dialed endpoint stopped being ready. The response follows the route as it is after the dial, or as it was before if the route was deleted.
   - **Status intent.** Gateway answers the Status Request with `version.protocol` set to the client's protocol, zero online, optional `javaMaxPlayers` and `javaIcon`, and the [unavailable message](../routes.md#unavailable-response) (§ codes pass through). It answers the Ping with a Pong.
   - **Login or transfer intent.** With `unavailable.holdTimeout`, Gateway [holds](hold.md#how-it-works) clients that have a [verified protocol profile](hold.md#who-is-held). Everyone else gets a login Disconnect with the effective disconnect message as a JSON text component.
   - Without `spec.unavailable`, the connection is closed.
   - Gateway half-closes and drains the client before closing, so the client reads the response instead of a reset.
   - A replica that stopped serving or began shutting down during the dial forwards nothing and requests no wake, even if it serves again by then. It transfers a join it can hold to another replica right after the login, and closes other connections.
4. **Wake requests.** A login or transfer that gets the unavailable response of a route with `wakeOnJoin` increments `status.wakeRequests`, also if the client cannot be held. Each replica increments at most once per route per 10 seconds. It folds joins inside that window into one increment at its end, so every join is followed by an increment. Status pings never count.
5. **Counted connections.** For logins, Gateway parses client frames (plain and uncompressed at this point) until the Encryption Response (login packet `0x01`), then copies the stream unparsed. It gives up after 16 frames or on a frame over 32 KiB. A connection counts once it stays open 60 seconds after its Encryption Response, until it closes.
6. **Activity**, only while `spec.activityReportInterval` is set. Each replica that serves the route ticks every interval.
   - It increments `reportSequence` unless another replica reported since its previous tick. With several distinct Gateway parents, it skips the tick only if every Gateway served here has advanced past the previous aggregate baseline. A report stamps the new aggregate sequence only on the served Gateways in [`gatewayReports`](../status.md#counters). A change of generation or served Gateways discards pending heartbeats but keeps session and wake increments.
   - It increments `activeSequence` as soon as its first connection counts, at each tick while it holds counted connections, and once more when the last one closes.
   - A replica that no longer serves the route (its listener was removed or moved) stops incrementing `reportSequence`. While the route asks for activity, it keeps incrementing `activeSequence` at the current interval for the connections it still holds, also those that become counted after the move.
7. **Shutdown.** Serving ends first, and with it new wakes. The replica deletes its Lease within 5 seconds. While open connections drain (`--shutdown-timeout`), it counts them like a replica that no longer serves their routes. Voice keeps its sockets and follows new snapshots until the drain ends, because a load balancer keeps sending known UDP clients to a Pod until it is gone.

   The replica then writes the counters it still owes, best effort, within 5 seconds after the last wake folded into a 10-second window is due. It makes up to eight writes at a time, at most four of them for routes whose writes time out, and retries failures. It drops writes refused with a client error other than a timeout, throttling or a conflict. After a drain of 10 seconds or more this takes at most 5 seconds, and the whole stop at most `--shutdown-timeout` + 10s after SIGTERM. The elected replica releases its election Lease meanwhile, within `--leader-elect-renew-deadline`.

## Simple Voice Chat data plane

The [shared voice relay](../voice.md) reads registrations from ready backend endpoints and forwards UDP by voice header ID. It takes no part in the Java byte stream or lifecycle counters. See the [bridge protocol](voice.md).

## Bedrock data plane

Bedrock clients from 26.60 join over NetherNet. They request the server's status with `GET /v1/join`, then send a WebRTC SDP offer to `POST /v1/join/{networkID}`, get an SDP answer and continue with WebRTC (ICE, DTLS, SCTP) over UDP. Bedrock Dedicated Server or the world's Geyser Standalone sidecar answers them.

Gateway routes, relays and wakes. It reads only the hostname, the SDP candidates and ICE username fragments, and STUN usernames. Login data and the game stay end to end between client and server (DTLS). Each Bedrock listener port gets a TCP socket for signaling and a UDP socket for the media relay. `--bedrock-advertise-addresses` must name the IPs clients reach them at.

1. **Signaling** uses HTTP/1.1, or HTTPS when `--bedrock-tls-dir` points to a directory with `tls.crt` and `tls.key`. See [Connections](../connections.md#bedrock) for size limits, timeouts and status codes.
   - Gateway looks up the route by the `Host` header, normalized like the Java handshake address (port, trailing dot and case dropped). No `Host` (a join by IP), an unknown hostname or a replica that is not serving gives `404`. So do other paths. Other methods give `405`.
   - **`GET /v1/join`** is forwarded if the backend is available: not drained, a ready endpoint, a successful dial and, as for Java, an unchanged route after the dial. Gateway sets `X-Forwarded-For` to the client's IP and drops incoming `X-Forwarded-*`, `Forwarded` and hop-by-hop headers. It keeps `Host`, which Geyser's MOTD reads.
   - Otherwise Gateway answers `200 application/json` with the effective unavailable MOTD as `name` and 0/0 players. `protocol` and `version` repeat the last status this replica got from the route's backend, or until then the configured fallback pair or 0 and "". Without `spec.unavailable` it answers `503`. Discovery wakes only with `wakeOnJoin` and an effective policy of `OnDiscovery`, after applying the route's restriction.
   - **`POST /v1/join/{networkID}` while unavailable** requests a wake with `wakeOnJoin` and an effective policy of `OnJoin` or `OnDiscovery`. By default it gets `503 text/plain` with the effective disconnect message. An [opted-in POST](../bedrock.md#wait-for-startup) can wait before the first dial. Gateway never replays a forwarded offer.
   - **`POST` while available** is forwarded without its ICE candidates (`a=candidate`, `a=end-of-candidates`), so the backend learns only the relay's address, from its connectivity checks. In a `200` answer, Gateway replaces the candidates with one host candidate per advertise address on the public UDP port (`--bedrock-advertise-port`, defaulting to the listener port), and registers the ICE username fragment with the relay for 30 seconds. An answer without a username fragment or otherwise invalid gives `502`. Any other backend status passes unchanged.
   - Over a session limit, or while the listener is closing, Gateway answers `503` without asking the backend.
2. **Relay.** The first datagram from a client address must be a STUN Binding Request whose `USERNAME` starts with a registered username fragment. It binds that address to the backend endpoint the answer came from, through a UDP socket of its own. A fragment binds once. The hostname must select the same undrained route with the same ready endpoint pair both before and after the UDP dial, or the pending join is dropped.
   - Every later datagram from the address goes to that backend, and every datagram from there back to the client. Anything else (unknown fragments, non-STUN first datagrams, datagrams over 1500 bytes) is dropped, so the relay only sends to backends an answer named in the last 30 seconds.
   - The client's STUN source IP need not match its signaling IP, because carrier NAT can differ between TCP and UDP. The per-IP session limit uses the signaling IP.
   - A session ends after 60 seconds without a datagram either way (ICE consent checks run every few seconds), or when its backend socket fails.
   - A session that lasts 60 seconds becomes a counted connection, like a Java login after its Encryption Response, until it ends.
3. **Listener changes and shutdown.** When a Bedrock listener closes (removed, moved, or this replica stops serving), its signaling socket closes at once and its requests finish. Its relay keeps established sessions on its UDP socket until the last one ends. If the listener comes back meanwhile, the same relay serves it. Shutdown works the same way, and sessions still open after `--shutdown-timeout` end, like Java connections.
4. **Replicas.** Each replica owns its own signaling and UDP sessions, so the replica that handles the join POST must receive the corresponding UDP traffic. Service affinity cannot guarantee that across TCP and UDP, so the chart requires [one replica](../bedrock.md#replicas) when Bedrock is enabled.

## Status and the Programmed acknowledgement

[Status and drain](../status.md) explains the conditions. The writer follows these rules:

- Route parent entries carry `Accepted`, `ResolvedRefs`, `PartiallyInvalid` (only while hostnames are lost), `Programmed` and the [backend conditions](../status.md#backend-availability) for each protocol where a hostname reaches the route. All have `observedGeneration`. `conflictedHostnames` lists the lost hostnames. The backend conditions come from the writer's local snapshot and acknowledge nothing.
- Gateways get `Accepted`, `Programmed`, and per listener `supportedKinds`, `attachedRoutes` (routes selected by `allowedRoutes` and `parentRefs`, conflicted routes included) and the conditions `Accepted`, `Programmed`, `ResolvedRefs` and `Conflicted`. GatewayClasses get `Accepted`.
- The writer only touches entries with its controller name for Gateways it manages: every Gateway, or only the `--gateway` one. Entries of other controllers and deployments are kept.
- Writes are JSON merge patches that carry `metadata.resourceVersion`, so concurrent writers conflict and retry instead of overwriting each other.

**Watermark.** Each replica keeps one Lease, `qumine-gateway-replica-<replica name>`, in the lease namespace. It is labelled `gateway.qumine.io/replica-scope=<hash of the served Gateway, or of "*">`, owned by the Pod and renewed every `--replica-lease-renew-interval`. Its annotation `gateway.qumine.io/applied-route-resource-version` is the replica's watermark: **the highest `metadata.resourceVersion` among all MinecraftRoutes in the informer cache listing that the snapshot currently used by its data plane was built from**.

- The cache is always a consistent state of a single watch stream, so every route change up to the watermark is reflected in that snapshot.
- The watermark is published after the snapshot took effect: immediately (at most every 100 ms) while a served route waits for its acknowledgement, and otherwise with the regular renewal.
- It can go down when the newest route is deleted. That is harmless, because the guarantee above still holds.

**The comparison.** For a route at generation N, the writer records when its own informer first delivered generation N, and the resourceVersion at that point (`r_N`). `r_N` is the change that produced N, or a later one if the writer started after it, which only makes the check stricter.

- The writer writes `Programmed` at N only when its own snapshot holds generation N and every live replica Lease of the scope has a watermark ≥ `r_N`. It is True when at least one of the parent's ports is open on the writer and on every live peer that reports ports, else False with reason `NotProgrammed`.
- That Lease list comes from an API read that started after the observation. Until then, an earlier `Programmed` condition is left as it was. `Accepted` does not wait.
- Each renewal lists the ports with successful bind results, sorted and comma-separated, in `gateway.qumine.io/open-listener-ports`. Empty means none. Missing means a legacy peer that provides no evidence. The writer intersects reports from live peers with its local sockets and requeues routes whose ports change, including after a peer expires. This affects only the condition value, not the acknowledgement.

**Liveness without cross-clock comparison.**

- The writer treats a Lease as live while it saw the Lease change (by its own clock) within `leaseDurationSeconds` + 1 s. It never compares Lease time fields across clocks, so after a failover the new writer waits up to one lease duration for replicas that died just before.
- It leaves a Lease out only on a fresh Lease list read that started after that time. A stalled watch therefore cannot hide a replica that still renews, or one that recreated its deleted Lease.
- The replica of a deleted Lease may still serve: a Pod deleted while its node is cut off from the API server keeps running. So a Lease that disappears counts with the watermark the writer last saw for `leaseDurationSeconds` + 1 s after the writer finds it gone (a deletion event, or a list without it), also after a renewal the writer missed. A new writer cannot have seen Leases deleted before it started watching, so it acknowledges nothing for `--replica-lease-duration` + 1 s after that.
- A replica stops accepting new connections (it closes its sockets and reports not ready) one second before its lease duration has passed since the start of its last successful renewal. From that deadline on it routes no connection and forwards no dial that was still running, even while a switch to serving is still opening sockets.
- A replica runs a barrier before it first serves or serves again, also when a renewal lands after the deadline or when it recreates its deleted Lease:
  1. It writes its Lease and makes a fresh API list of all MinecraftRoutes.
  2. It waits until its cache holds every listed route at the same or a newer resourceVersion, and no route the list no longer has, unless that route was created after the list. While a listed route is missing from the cache it lists again, up to three times, since the route may have been deleted after the list.
  3. It waits for a snapshot built after that.
- So a replica that the writer did not see when it fetched the Lease list cannot serve anything older than the change being acknowledged.
- A stopping replica closes its sockets and deletes its Lease.

**Assumptions.**

- resourceVersions are compared numerically, as unsigned decimal integers, within one resource type (MinecraftRoutes, and replica Leases to tell a list from a newer watch event). This holds for etcd-backed API servers, where they are etcd revisions, although Kubernetes calls them opaque. A route whose resourceVersion does not parse is never acknowledged, and a barrier that lists or caches one fails, so the replica does not serve.
- Clocks may differ between replicas but must run at about the same rate.
- All deployments of one scope run the same version.

## Counter write failures

A replica whose counter writes fail (rejected, failed, throttled, or not answered within 5 seconds) logs the route, counts it in `qumine_gateway_status_write_failures_total{kind="counters"}`, retries and stays ready. `/readyz` fails only while its Lease is not live, which is also what happens when it cannot reach the API server at all.

- A write refused with a client error other than a timeout, throttling or a conflict, or failed with a server error, is retried after a second, then after twice the previous wait up to a minute, until a write succeeds. Other failures are retried every second.
- Routes whose writes time out come after the others and take at most four of the eight writes in flight until one of their writes succeeds. Routes the API server does not answer therefore delay other routes' wakes only until each has timed out once: at most 5 seconds per eight routes that start hanging together. A fast failure does not move a route back.

**Partial failure.** A replica may still renew its Lease while its API server cannot reach a route status webhook. On each renewal it lists the UIDs of activity-enabled routes with counted sessions and failed writes in `gateway.qumine.io/unreported-activity`. A successful retry or the last session ending removes the UID on the next renewal. Sessions that outlive a listener still qualify. A replacement route with the same name has a different UID.

Once a second, each replica checks the cached Leases of the other replicas in its namespace and Gateway scope. When it is due to advance `reportSequence` for a listed UID, it advances `activeSequence` in the same patch, even with no local players. The owner still retries its increments. Consumers should compare sequences for change, since several replicas can report the same activity. The hint never requests wakes or affects watermarks, serving deadlines or drain acknowledgements.

- The fallback depends on a renewing owner, a working Lease watch and a reporting peer in the same scope. It cannot cover a complete API partition or a stopped replica during shutdown. Allow for failure detection, Lease renewal, cache propagation and the next reporting tick.
- Each observed Lease version counts for at most one configured lease duration by the reader's clock, so a stale watch cannot keep a world active indefinitely. Removal or replacement of the hint takes effect on the next cache sample.
- The list is limited to 32 KiB. If it overflows, the replica publishes `*`. Peers then withhold idle reports across the scope while continuing to report known activity. This can delay sleep for other worlds.

Alert on the metric, since readiness does not show these failures, for example when `sum by (kind) (increase(qumine_gateway_status_write_failures_total[10m])) > 0` holds for 15 minutes. `kind="status"` counts the elected replica's failed route, Gateway and GatewayClass status writes, and `kind="watch"` its failures to start watching for them. See [Logs and metrics](../monitoring.md) for the other metrics.

## Image build

Make and GoReleaser cross-compile static binaries with the host Go cache before Docker runs. The [Dockerfile](../../Dockerfile) pins the multi-platform digest of [Chainguard Static](https://images.chainguard.dev/directory/image/static/overview), which supplies the CA bundle. A version change relinks the binary and leaves the base layer reusable. The working directory is `/`.
