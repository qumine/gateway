# Voice bridge protocol and synthetic tests

## How a session moves

- Simple Voice Chat 2.6 sends a player UUID in the client header. The experimental adapter for protocol 21 in 2.7 uses an independent connection UUID. The JVM observer publishes the current header IDs, including compatibility mode where available. It never publishes voice key material. The association can take a short time to arrive. Unknown IDs are dropped, including early packets while a client negotiates.
- Each serving Gateway independently connects to every eligible ready bridge in its snapshot. A backend cannot name an alternate upstream. The endpoint must also be ready for Java on that Service. Draining, lost readiness, route replacement, loss of the serving lease and overlapping claims all prevent forwarding. A disconnected subscriber loses its registrations. Reconnection obtains a complete snapshot.
- The agent keeps one loopback socket per voice ID and client tuple. A replica computes the same opaque tag for the same tuple. The next client packet through a different replica changes the return path while keeping the plugin-facing socket stable. No transfer of Java TCP connections is attempted. A change to the client's public IP or port creates a separate candidate and can require renegotiation.
- The registration index is eventually consistent. Network interruptions can drop packets. Per-replica NAT, UDP load balancers that rewrite source addresses, or a changed game Pod can interrupt voice. A lost Java game connection still requires a game reconnect. No voice packet or registration triggers wake or extends game activity.

## Internal protocol and limits

The private TCP stream carries complete snapshots on changes and every four seconds. A frame is ASCII `QMV1`, a 16-byte per-stream random capability, a big-endian 16-bit count, then that many 16-byte UUIDs. Gateway drops the subscription after 15 seconds without a complete report. The agent expires the probe's view after ten seconds without a refresh.

Private UDP in either direction contains the capability, a 16-byte client tag and the unmodified Simple Voice Chat datagram. The tag is the first 16 bytes of SHA-256 over the header UUID, 16-byte source IP (mapped for IPv4) and big-endian source port. Only the same address as the TCP peer can use its capability. Gateway accepts replies on the connected backend socket only for a known tag, matching subscription and unique live registration. UUIDs and tags are routing hints. The game plugin still authenticates players.

Use an isolated network with enforced NetworkPolicies or an encrypted cluster overlay. The private control stream has no built-in TLS and is not a public registration API. A malicious backend reporting someone else's UUID can cause a denial of service for a conflicting ID. It cannot displace the original claim or redirect an existing flow to another client. Keep untrusted route and EndpointSlice writers out of trusted namespaces.

- Per Gateway listener, per replica: 4,096 backend subscriptions, 65,536 registrations, 32,768 recent UDP bindings, 1,024 client packets per IP per second and 160 per flow per second. Replies are capped at 2,048 packets and 1 MiB per flow per second.
- Per server: 16 Gateway subscribers, up to 1,024 header IDs, four candidate addresses per ID, 4,096 local sockets and a 60-second idle timeout. Unanswered candidates expire after five seconds of silence. Maximum datagram size is 4,096 bytes.
- Prometheus exposes `qumine_gateway_voice_subscriptions`, `qumine_gateway_voice_registrations`, `qumine_gateway_voice_flows`, `qumine_gateway_voice_packets_total{result}` and `qumine_gateway_voice_subscription_failures_total{stage}`. See the [metric definitions](../monitoring.md#reading-the-signals). Sum packet rates across replicas. Registration counts describe each replica's copy, so summing them overcounts. Check plugin health and two-way traffic using the operator stats endpoint.

## Synthetic validation

Use `./hack/voice/check.sh` with Server checked out alongside Gateway, or set `SERVER_DIR`. It runs two Gateway instances and two Server Agent bridges against synthetic UDP clients and plugin sockets. Set `VOICE_LOAD=1` for a five-second simulation of 16 clients at 50 packets per second each, with a replica switch halfway through. The regular Gateway build stays independent.
