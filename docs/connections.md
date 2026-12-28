# Connections and limits

Route updates apply to new connections. Existing Java connections and established Bedrock sessions survive listener changes and get up to `--shutdown-timeout` to drain on shutdown. Voice checks the current route and backend on every packet and runs until the last of those sessions ends.

## Java

Gateway accepts the Java 1.7+ handshake with status, login or transfer intent, and joins from [Minecraft 1.3 to 1.6](#minecraft-13-to-16). The address can be up to 4096 bytes including properties and mod-loader suffixes. Malformed input and unknown hosts close the connection.

- **Connecting.** By default, a client has 10s to send its handshake (`--handshake-timeout`). Gateway tries up to two ready endpoints, starting at random, with 5s each to connect (`--backend-dial-timeout`). It then rechecks that the route is the same and undrained and the endpoint is still ready before replaying the original bytes. When one side closes cleanly, the other direction has 30s to finish.
- **Outgoing PROXY v2.** With `proxyProtocol: V2` on the route, Gateway sends the client's source and destination addresses to the backend first.
- **Incoming PROXY v2.** With [trusted CIDRs](helm.md#incoming-proxy-v2) configured, Gateway checks the TCP peer before reading the header. It accepts only a v2 PROXY command with TCP over IPv4 or IPv6 and skips framed TLVs. Untrusted, plain or malformed connections close before they can reach or wake a server. The header and Minecraft handshake share one deadline. The source IP determines hold limits. Routing still uses the Java hostname and listener port.
- **Pending limit.** Each replica shares its [Java limits](flags.md#connections-and-shutdown) across listeners. A connection uses a pending slot until Gateway forwards it, holds it or answers and closes it. At capacity, Gateway closes new sockets before reading a hostname or requesting a wake. Existing sessions continue. Players waiting on the same route and endpoints share one slot per readiness probe, which retries on the next tick if no slot is free.
- **Unavailable backend.** If the backend is drained, missing or unreachable, Gateway answers with the route's [unavailable settings](routes.md#unavailable-response). Status reports the client's own protocol so the entry does not look outdated. Logins and transfers can request a wake and [be held](hold.md), up to 1,000 per replica by default. A join over a hold limit gets the retry message and can still request a wake.
- **Activity.** To [count a login](status.md#counters), Gateway must see an encryption response within 16 plain client frames of at most 32 KiB each. Do not rely on activity counters for offline-mode servers.

### Minecraft 1.3 to 1.6

| Client | Join | Server list |
| --- | --- | --- |
| 1.6 | Routed by hostname | The server's own status, or the unavailable message |
| 1.3 to 1.5 | Routed by hostname | `Join to play`, the same for every server |
| 1.2 and earlier | Connection closed | `Join to play`, the same for every server |

- The login names the hostname the player typed, or the target of an SRV record, which clients follow since 1.3. You need no extra DNS record or port.
- The ping before 1.6 has no hostname. Clients from 1.4 show the version of another release in red, but can join.
- A join to an unavailable server can wake it and gets the retry message. Gateway can't [hold](hold.md) these clients, so the player joins again.
- Messages are one line of at most 256 characters, including the status fields.

## Bedrock

Clients (26.60+) signal over HTTP/1.1 or HTTPS. An SNI that differs from Host gives 421 and an unknown host 404. Headers can take 8 KiB and 5s, and the body 64 KiB. Reading the rest of the request and exchanging it with the backend each get the handshake timeout.

| Request | Behavior |
| --- | --- |
| `GET /v1/join` | Forwards the backend's status, or answers with the unavailable MOTD, 0/0 players and the last known version, else the [configured pair](routes.md#unavailable-response). Requests a wake only with [`OnDiscovery`](bedrock.md#wait-for-startup) and `wakeOnJoin`. |
| `POST /v1/join/{networkID}` | Needs one opaque ID segment and `application/sdp`. An invalid ID gives 400, an oversized body 413 and another media type 415. A session limit gives 503 at once. An unavailable backend gives 503 unless the join can [wait for readiness](bedrock.md#wait-for-startup). |
| Session setup | Keeps Host and replaces forwarded client address headers with Gateway's own `X-Forwarded-For`. Offers and answers can have at most 200 lines and no NUL. A malformed backend answer gives 502. |

The client then has 30s to connect over UDP to the advertised address. When its first STUN binding request arrives, the hostname must still select the same undrained route with the same ready endpoint pair. Otherwise Gateway drops the pending join and the player must join again.

Gateway drops datagrams above 1500 bytes and ends sessions after 60s idle. The [session limits](flags.md#bedrock) default to eight per signaling IP and 10,000 per replica, including pending joins. [Use one Bedrock replica](bedrock.md#replicas).

## Voice

The [shared bridge](voice.md) forwards packets only for a unique live registration. A bridge that sends no update for 15s loses its subscription. Datagrams can be up to 4,096 bytes.

| Scope | Limit |
| --- | --- |
| Listener per replica | 4,096 subscriptions, 65,536 registrations and 32,768 recent bindings |
| Client packets per second | 1,024 per IP and 160 per flow |
| Replies per flow per second | 2,048 packets and 1 MiB |
| Backend | 16 subscribers, 1,024 IDs, four candidate addresses per ID and 4,096 local sockets |
| Backend idle timeout | 60s, or 5s of silence for unanswered candidates |

Gateway has no general rate limit for TCP connections or handshakes per client.
