# Connections and limits

Route updates apply to new connections. Existing Java connections and established Bedrock media sessions can survive listener changes. On shutdown they get up to `--shutdown-timeout` to drain. Voice checks the current route and backend on every packet and keeps running until the last of those sessions ends.

## Java

Gateway accepts the Java 1.7+ handshake layout with status, login or transfer intent. The address limit is 4096 bytes including properties and mod-loader suffixes. Malformed input and unknown hosts close the connection.

[Minecraft 1.3 to 1.6](#minecraft-13-to-16) uses other packets, which Gateway routes by hostname too.

- The handshake timeout defaults to 10s. Gateway tries up to two ready endpoints starting at random, with a 5s dial timeout each. After dialing, it rechecks the route identity, drain state and endpoint readiness before replaying the original bytes.
- With `proxyProtocol: V2`, Gateway prepends the client's source and destination addresses. To receive these addresses from a trusted load balancer, configure [incoming PROXY v2](helm.md#incoming-proxy-v2) separately. A clean half-close allows the other direction 30s to finish.
- With [trusted CIDRs](helm.md#incoming-proxy-v2) configured, Gateway checks the TCP peer before reading an incoming header. Only a v2 PROXY command with TCP over IPv4 or IPv6 is accepted. Gateway skips framed TLVs and closes untrusted, plain or malformed connections before routing or waking a server. The header and Minecraft handshake share one deadline. Routing still uses the Java hostname and listener port. The source IP determines hold limits.
- Each replica shares [Java limits](flags.md#connections-and-shutdown) across listeners. A pending slot covers handshake reading, backend dialing and handshake replay, or the local reply and close. Forwarded sessions and admitted holds release the slot. Players waiting on the same route and endpoints share one slot per readiness probe. If no slot is available, the probe retries on the next tick. At capacity, Gateway closes new sockets before reading a hostname or requesting a wake. Existing sessions continue.
- Drained, missing or unreachable backends use the [unavailable settings](routes.md#unavailable-response). Status reports the client's protocol, zero online players, the configured capacity (default zero), message and optional icon. Logins and transfers can request a wake. [Holds](hold.md) default to a maximum of 1,000 per replica. A join over a hold limit gets the retry message and can still request a wake.
- Activity detection expects an encryption response within 16 plain client frames, each at most 32 KiB. Do not rely on it for offline-mode login.

### Minecraft 1.3 to 1.6

| Client | Join | Server list |
| --- | --- | --- |
| 1.6 | Routed by hostname | The server's own status, or the unavailable message |
| 1.3 to 1.5 | Routed by hostname | `Join to play`, the same for every server |
| 1.2 and earlier | Connection closed | `Join to play`, the same for every server |

- The login names the hostname the player typed, or the target of an SRV record, which clients follow since 1.3. No extra DNS record or port is needed.
- The ping before 1.6 has no hostname. Clients from 1.4 show the version of another release in red, but can join.
- A join to an unavailable server can wake it and gets the message. These clients can't be [held](hold.md), so the player joins again.
- Messages are one line of at most 256 characters, including the status fields.

## Bedrock

NetherNet clients (26.60+) use HTTP/1.1 or HTTPS. A mismatch between SNI and Host gives 421. Unknown hosts return 404. Headers are limited to 8 KiB and 5s. The request body limit is 64 KiB. Reading the remaining request and exchanging with the backend each use the handshake timeout.

| Request | Behavior |
| --- | --- |
| `GET /v1/join` | Forward status or return the unavailable MOTD with 0/0 players. Until a live version and protocol are cached, Gateway uses the configured pair (default empty and zero). Discovery can wake only with `OnDiscovery` and route opt-in. |
| `POST /v1/join/{networkID}` | One opaque ID segment and `application/sdp` required. Invalid paths, oversized bodies and other media types can yield 400, 413 and 415. An opted-in POST can [wait for readiness](bedrock.md#wait-for-startup) before forwarding. Unavailable joins or exhausted capacity return 503. |
| Session setup | Signaling keeps Host and replaces forwarded client address headers with Gateway's own `X-Forwarded-For`. Offers and answers allow at most 200 lines and no NUL. A malformed backend answer yields 502. |

The client has 30s to establish UDP through the advertised address. At the first STUN binding request, the hostname must still select the same undrained Bedrock route with the original TCP and UDP endpoint pair ready. Otherwise Gateway drops the pending join and the player must join again.

Gateway drops datagrams above 1500 bytes. Sessions expire after 60s idle. Pending joins count toward both session limits, which [default](flags.md#bedrock) to eight per signaling IP and 10,000 per replica. [Use one Bedrock replica](bedrock.md#replicas).

## Voice

The [shared bridge](voice.md) requires a unique live registration. Missing updates for 15s drop the subscription. The datagram limit is 4,096 bytes.

| Scope | Limit |
| --- | --- |
| Listener per replica | 4,096 subscriptions, 65,536 registrations and 32,768 recent bindings |
| Client packets per second | 1,024 per IP and 160 per flow |
| Replies per flow per second | 2,048 packets and 1 MiB |
| Backend | 16 subscribers, 1,024 IDs, four candidate addresses per ID and 4,096 local sockets |
| Backend idle timeout | 60s, or 5s of silence for unanswered candidates |

Gateway has no general per-client TCP connection or handshake rate limit. It only forwards the supported game protocols.
