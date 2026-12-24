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
| `minecraft` | Wire protocol before encryption: VarInt framing, handshake, legacy `0xFE` ping, status and login-disconnect packets, following client login frames up to the Encryption Response, and the packets of a hold (offline Login Success, configuration keep-alive, Transfer and Disconnect) with their per-version IDs (`hack/hold-packets.sh`) |
| `proxyproto` | PROXY protocol v2 headers |
| `nethernet` | The pure parts of the Bedrock edge: SDP offer and answer rewrites, the STUN Binding Request USERNAME, the `/v1/join` status JSON |
| `routing` | `Build`: Gateways, routes, Services and EndpointSlices → an immutable `Snapshot` (port tables, bindings, desired status), with Gateway API hostname matching. Pure and unit tested. `Watcher`: rebuilds the snapshot when the informer cache changes and applies it |
| `dataplane` | Java TCP proxy, Bedrock signaling and media relay, Simple Voice Chat UDP relay and socket lifecycle |
| `replica` | Replica Lease, watermark and serving gate |
| `status` | Status writer for routes, Gateways and GatewayClasses with the Programmed acknowledgement, and its leader election loop |
| `activity` | Wake requests and activity counters |
| `explain` | Read-only routing predictions from `routing.Build`, shared by both binaries |
| root (`options.go`, `gateway.go`, `http.go`, `rbac.go`) | Replica options and validation; `New` and `Run`: the wiring and the ordered start and stop, shared by the binary and the envtest suite; metrics and probe endpoints; RBAC markers |
| `cmd/gateway` | The gateway binary: flags and logging |
| `cmd/qumine-gateway` | The diagnostics CLI |

**Every replica** watches the cluster, builds snapshots and serves connections from its own cache. A new snapshot takes effect atomically for new connections. Sockets open and close at runtime as listeners change. Existing Java connections and Bedrock media sessions survive configuration changes. Voice checks the active snapshot on every packet.

Each watcher keeps the validation results for up to 4,096 distinct Java icons from its last snapshot. It keys both valid and invalid results by the SHA-256 digest of the complete data URI. Changed icons and cache misses go through the same PNG checks as a standalone `routing.Build`. The watcher still rebuilds every binding and computes the route watermark on every pass.

**One elected replica** writes the status of routes, Gateways and GatewayClasses. It runs its own election loop (client-go `leaderelection` on the Lease `qumine-gateway-<scope hash>`), not a controller-runtime manager's, because losing that election exits the process and would drop every player.

**Any replica** writes the counters (`status.wakeRequests`, `status.activity`), with optimistic concurrency and retries on conflict.

## Data plane

For each connection:

1. **Handshake.** Any protocol number is accepted for the Java 1.7+ handshake layout with status, login or transfer intent. Gateway reads it within `--handshake-timeout` and allows 4096 bytes for the address, including Java 26.4 properties or a mod-loader suffix. A ready backend gets the original handshake byte for byte and must support that client version. A first byte of `0xFE` is a legacy ping, unless the next two bytes continue a modern handshake frame (frames of 126 + 128·n bytes start with `0xFE` too). The 1.6 form carries a hostname and is forwarded to an available backend, or answered with the unavailable MOTD in the legacy kick format. Older forms carry no hostname and are closed gracefully. Malformed input, an unknown hostname, or a replica that is not serving closes the connection.
2. **Backend.** It dials a ready endpoint (random start, up to two tries, `--backend-dial-timeout` each) and forwards to it only if, once the dial succeeded, it is still a ready endpoint of the same route, with the route's settings at that point. With `proxyProtocol: V2` it first writes a PROXY v2 header with the client's address and the address the client connected to. It replays the bytes already read and copies both ways. A clean end of one direction half-closes the other side, which then has 30 seconds to finish. An error tears down both sides.
3. **Unavailable response.** This applies when the route has `spec.drain`, no ready endpoint, an unresolved backend, or the dial fails, and when, while the dial ran, the route was drained, deleted or recreated, or the dialed endpoint stopped being ready. The response follows the route as it is after the dial, or as it was before, when it was deleted. A replica that stopped serving or began shutting down while the dial ran forwards nothing and requests no wake: it transfers a join it can hold to another replica right after the login, even if it serves again by then, and closes other connections.
   - Status intent: the Status Request is answered with `version.protocol` set to the client's protocol, zero online, optional `javaMaxPlayers` and `javaIcon`, and the [unavailable message](../routes.md#unavailable-response) (§ codes pass through), and the Ping with a Pong.
   - Login or transfer intent: with `unavailable.holdTimeout`, the gateway holds the player until the backend is available (below). Otherwise, or for clients it cannot hold, it sends a login Disconnect with the effective disconnect message as a JSON text component.
   - Without `spec.unavailable`, the connection is closed.
   - **Hold** applies only to the [verified protocol profiles](../hold.md#who-is-held). An unrecognized client still requests a wake if configured and receives a login disconnect.
     - The gateway answers Login Start with an offline Login Success (no authentication, no encryption) and keeps the client in the configuration phase, which the client shows as a loading screen, with a keep-alive every 10 seconds.
     - Every 500 ms it checks for a ready endpoint on the undrained route. After a successful test dial, it sends a Transfer to the primary handshake hostname and port. Starting with 26.4, the packet includes the connection properties. The new connection has transfer intent and the backend handles authentication.
     - After `holdTimeout`, or when the route stops asking for holds, disappears or is recreated, the client gets a configuration Disconnect with the current effective disconnect message (the last one, if the route disappeared).
     - On shutdown, or when the replica stops serving, held clients are transferred right away, so they reconnect through another replica.
     - At most `--max-held-connections` clients per replica; further joins get the login Disconnect.
   - The gateway half-closes and drains the client before closing, so the client reads the response instead of a reset.
4. **Wake requests.** A join (login or transfer) that gets the unavailable response of a route with `wakeOnJoin` increments `status.wakeRequests`. Each replica increments at most once per route per 10 seconds. Joins inside that window are folded into one increment at its end, so every join is followed by an increment. Status pings never count.
5. **Counted connections.** For logins, the gateway parses client frames (plain and uncompressed at this point) until the Encryption Response (login packet `0x01`) and then copies the stream unparsed. It gives up after 16 frames or on a frame over 32 KiB. A connection is counted once it stays open 60 seconds after its Encryption Response, and stops counting when it closes.
6. **Activity**, only while `spec.activityReportInterval` is set. Each replica that serves the route ticks every interval:
   - It increments `reportSequence` unless another replica already reported since its previous tick. With multiple distinct Gateway parents, every Gateway served here must have advanced past the previous aggregate baseline to skip the tick. A report stamps the new aggregate sequence on just the served Gateways in [`gatewayReports`](../status.md#counters). A change of generation or served Gateways discards pending heartbeats while preserving session and wake increments.
   - It increments `activeSequence` as soon as its first connection counts and at each tick while it holds counted connections.
   - It increments `activeSequence` once more, at once, when its last counted connection closes.
   - A replica that no longer serves the route (its listener was removed or moved) keeps incrementing `activeSequence` for the counted connections it still holds, also those that became counted after the move, while the route asks for activity and at its current interval, but no longer `reportSequence`.
7. **Shutdown.** While open connections drain (`--shutdown-timeout`), the replica counts them as a replica that no longer serves their routes. Then it writes what is still owed, best effort, within 5 seconds after the last wake folded into a 10-second window is due: up to eight writes at a time, at most four of them for routes whose writes time out, failed writes retried, and writes refused with a client error other than a timeout, throttling or a conflict dropped. Serving ends before the drain, and with it new wakes, and the replica deletes its Lease (within 5 seconds), so after a drain of 10 seconds or more this takes at most 5 seconds, and the whole stop at most `--shutdown-timeout` + 10s after SIGTERM. The elected replica releases its election Lease meanwhile, within `--leader-elect-renew-deadline`.

## Simple Voice Chat data plane

The optional [shared voice relay](../voice.md) reads registrations from ready backend endpoints and forwards UDP by voice header ID. It does not participate in the Java byte stream or lifecycle counters.

## Bedrock data plane

Bedrock clients from 26.60 join over NetherNet: an HTTP request for the server's status (`GET /v1/join`), then `POST /v1/join/{networkID}` with a WebRTC SDP offer, answered with an SDP answer, then WebRTC (ICE, DTLS, SCTP) over UDP. Bedrock Dedicated Server or the world's Geyser Standalone sidecar answers them. The gateway routes, relays and wakes, and reads no more than the hostname, the SDP candidates and ICE username fragments, and STUN usernames. Login data and the game stay end to end between client and server (DTLS). Each Bedrock listener port gets a TCP socket for signaling and a UDP socket for the media relay; `--bedrock-advertise-addresses` must name the IPs clients reach them at.

1. **Signaling** (HTTP/1.1 by default, HTTPS when `--bedrock-tls-dir` points to a directory with `tls.crt` and `tls.key`). HTTPS requires matching SNI and Host values (421 on mismatch). Headers are limited to 8 KiB and read within 5 seconds, bodies to 64 KiB; the rest of a request and the exchange with the backend each have `--handshake-timeout`.
   - The route is looked up by the `Host` header, normalized like the Java handshake address (port, trailing dot and case dropped). No `Host` (a join by IP), an unknown hostname or a replica that is not serving gives `404`.
   - `GET /v1/join`, if the route's Bedrock backend is available (not drained, a ready endpoint, the dial succeeds and, as for Java, the route is unchanged after the dial): the request is forwarded to it with `X-Forwarded-For` set to the client's IP (incoming `X-Forwarded-*`, `Forwarded` and hop-by-hop headers are dropped; `Host` is kept, Geyser's MOTD reads it), and its response passed back. Otherwise it answers `200 application/json` with the status JSON: `name` is the effective unavailable MOTD, 0/0 players, and `protocol` and `version` repeat the last status this replica got from that route's backend (configured fallback pair or 0 and "" until then). Discovery wakes only with `wakeOnJoin` and effective policy `OnDiscovery` after applying the route restriction. Without `spec.unavailable` it answers `503`.
   - `POST /v1/join/{networkID}` (one opaque path segment, else `400`; `Content-Type: application/sdp`, else `415`; over 64 KiB `413`):
     - unavailable: with `wakeOnJoin` and either `OnJoin` (default) or `OnDiscovery` a wake request and, by default, `503 text/plain` with the effective disconnect message. An [opted-in POST](../bedrock.md#wait-for-startup) can wait before the first dial. Gateway never replays a forwarded offer;
     - available: the offer is forwarded without its ICE candidates (`a=candidate`, `a=end-of-candidates`), so the backend learns only the relay's address, from its connectivity checks. A `200` answer comes back with its candidates replaced by one host candidate per advertise address on the public UDP port (`--bedrock-advertise-port`, defaulting to the listener port), and its ICE username fragment is registered with the relay for 30 seconds. An answer without a username fragment (or otherwise invalid) gives `502`; any other backend status passes unchanged. An offer or answer over 200 lines or with a NUL byte is refused;
     - over a session limit (below), or while the listener is closing: `503` before the backend is asked.
   - Other paths give `404`, other methods `405`.
2. **Relay.** The first datagram from a client address must be a STUN Binding Request whose `USERNAME` starts with a registered username fragment; it binds that address to the backend endpoint the answer came from, through a UDP socket of its own, and a fragment binds once. Every later datagram from the address goes to that backend, and every datagram from there back to the client. Anything else (unknown fragments, non-STUN first datagrams, datagrams over 1500 bytes) is dropped, so the relay only sends to backends an answer named in the last 30 seconds. The client's STUN source IP need not match its signaling IP (carrier NAT can differ between TCP and UDP).
   - A session ends after 60 seconds without a datagram either way (ICE consent checks run every few seconds), or when its backend socket fails.
   - **Limits:** `--bedrock-max-sessions-per-ip` (8) per client IP (that of the join), and `--bedrock-max-sessions` per replica, joins waiting for their first datagram included.
   - **Counting:** a session that lasts 60 seconds becomes a counted connection, like a Java login after its Encryption Response, for activity reports and idle sleep; it stops counting when it ends.
3. **Listener changes and shutdown.** When a Bedrock listener closes (removed, moved, or this replica stops serving), its signaling socket closes at once and its requests finish, while its relay keeps relaying established sessions on its UDP socket until the last one ends; if the listener comes back meanwhile, the same relay serves it. On shutdown the same happens, and sessions still open after `--shutdown-timeout` end, like Java connections.
4. **Replicas.** Kubernetes distributes routes and endpoint changes. Each replica owns its own signaling and UDP sessions. The replica handling the join POST must receive the corresponding UDP traffic. Service affinity cannot guarantee the same choice across TCP and UDP. The chart requires one replica when Bedrock is enabled. See [session ownership](../bedrock.md#replicas).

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
- Each renewal includes the sorted, comma-separated ports with successful bind results in `gateway.qumine.io/open-listener-ports`. Empty means none. Missing means a legacy peer provides no evidence. The writer intersects reports from live peers with its local sockets and requeues routes whose ports change, including after a peer expires. This only affects the condition value after acknowledgement.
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

## Counter write failures

`/readyz` reports the replica's Lease: it fails while the Lease is not live. A replica that cannot reach the API server cannot renew its Lease either. A route whose counter writes fail (rejected, failed, throttled, or not answered within 5 seconds) is logged, counted in `qumine_gateway_status_write_failures_total{kind="counters"}` and retried, and the replica stays ready. A write refused with a client error other than a timeout, throttling or a conflict, or failed with a server error, is retried after a second, then after twice the previous wait up to a minute, until a write succeeds; other failures are retried every second. Routes whose writes time out come after the others and take at most four of the eight writes in flight until one of their writes succeeds, so routes the API server does not answer delay other routes' wakes only until each of them has timed out once: at most 5 seconds per eight routes that start hanging together. A fast failure does not move a route back.

**Partial failure.** A replica may still renew its Lease while its API server cannot reach a route status webhook. On each renewal it lists the UIDs of activity-enabled routes with counted sessions and failed writes in `gateway.qumine.io/unreported-activity`. A successful retry or the last session ending removes the UID on the next renewal. Sessions that outlive a listener still qualify. A replacement route with the same name has a different UID.

Once a second, each replica checks the cached Leases in its namespace and Gateway scope, excluding its own. When due to advance `reportSequence` for a listed UID, it advances `activeSequence` in the same patch, even with no local players. The owner still retries its increments. Consumers should compare sequences for change, since several replicas can report the same activity. The hint never requests wakes or affects watermarks, serving deadlines or drain acknowledgements.

- Allow for failure detection, Lease renewal, cache propagation and the next reporting tick. The fallback depends on a renewing owner, a working Lease watch and a reporting peer in the same scope. It cannot cover a complete API partition or a stopped replica during shutdown.
- Each observed Lease version counts for at most one configured lease duration by the reader's clock. Removal or replacement of the hint takes effect on the next cache sample. A stale watch cannot keep a world active indefinitely.
- The list is limited to 32 KiB. If it overflows or the Lease annotation budget is tight, the replica publishes `*`. Peers then withhold idle reports across the scope while continuing to report known activity. This can delay sleep for other worlds. If even the marker cannot fit, the serving Lease takes priority and the fallback is unavailable.

Readiness does not show counter failures. Alert on the metric, for example when `sum by (kind) (increase(qumine_gateway_status_write_failures_total[10m])) > 0` holds for 15 minutes; `kind="status"` counts the elected replica's failed route, Gateway and GatewayClass status writes, and `kind="watch"` its failures to start watching for them.

See [Gateway logs and metrics](../monitoring.md) for per-Pod Prometheus and VictoriaMetrics discovery, metric definitions, queries and log levels.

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

The image build uses the host Go cache. Make and GoReleaser cross-compile static binaries before Docker runs. The [Dockerfile](../../Dockerfile) pins the multi-platform digest of [Chainguard Static](https://images.chainguard.dev/directory/image/static/overview), which supplies the CA bundle. A version change relinks the binary and leaves the base layer reusable. The working directory is `/`.

The Bedrock tests use an `httptest` backend. One test sends signaling and media over loopback TCP and UDP and checks that an active session survives listener removal and reattachment. The protocol, relay, replica, status and activity tests use in-memory connections and a fake clock (`testing/synctest`) to check timeouts, keep-alives, lease expiry and wake requests.

The envtest suite runs the gateway against an isolated Kubernetes API server, real sockets and a fake backend. It installs the CRDs from `charts/gateway/crds` and the GatewayClass and Gateway CRDs from Gateway API. The CRD schema, default and validation tests in `crd_test.go` share that server. Kubernetes 1.35 is the minimum supported version.

The suite checks that

- GatewayClass, Gateway, listener and route conditions reflect the applied configuration.
- A drain takes effect locally while `Programmed` waits for a lagging replica to catch up.
- A held join requests a wake, then transfers the player back to the server once the drain ends.
- Removing a listener keeps existing sessions open.
- Two deployments sharing a route preserve each other's status. A counted session ending during shutdown advances `activeSequence`.
- The API server accepts the manifests in `config/`.
