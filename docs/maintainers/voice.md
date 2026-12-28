# Voice bridge protocol and synthetic tests

## How a session moves

- **IDs.** Simple Voice Chat 2.6 sends a player UUID in the client header. The experimental adapter for protocol 21 in 2.7 uses an independent connection UUID. The JVM observer publishes the current header IDs, including compatibility mode where available, and never voice key material. Gateway drops unknown IDs, including early packets that arrive before the registration.
- **Subscriptions.** Each serving replica connects to every eligible ready bridge in its snapshot. A backend cannot name an alternate upstream, and its endpoint must also be ready for Java on that Service. A drained or replaced route, lost readiness, a lost serving lease and overlapping claims all stop forwarding. A replica that shuts down gives up its lease on purpose and keeps forwarding until its last session ends. A disconnected subscriber loses its registrations and gets a complete snapshot when it reconnects.
- **Changing replicas.** The agent keeps one loopback socket per voice ID and client tuple, and every replica computes the same opaque tag for the same tuple. When a client's next packet arrives through another replica, the return path changes but the plugin-facing socket stays the same. If the client's public IP or port changes, that creates a separate candidate and can require renegotiation. Java TCP connections are never transferred.
- **Interruptions.** Registrations are eventually consistent. Per-replica NAT, UDP load balancers that rewrite source addresses, or a changed game Pod can interrupt voice. Voice packets and registrations never wake a world or extend its activity.

## Internal protocol and limits

The private TCP stream carries complete snapshots on changes and every four seconds. A frame is ASCII `QMV1`, a 16-byte per-stream random capability, a big-endian 16-bit count, then that many 16-byte UUIDs. Gateway drops the subscription after 15 seconds without a complete report. The agent expires the probe's view after ten seconds without a refresh.

Private UDP in both directions carries the capability, a 16-byte client tag and the unmodified Simple Voice Chat datagram. The tag is the first 16 bytes of SHA-256 over the header UUID, 16-byte source IP (mapped for IPv4) and big-endian source port. Only the TCP peer's own address can use its capability. Gateway accepts replies on the connected backend socket only for a known tag, matching subscription and unique live registration. UUIDs and tags are routing hints. The game plugin still authenticates players.

The control stream has no built-in TLS and is not a public registration API. Use an isolated network with enforced NetworkPolicies or an encrypted cluster overlay. A malicious backend that reports someone else's UUID can block voice for that ID, but cannot displace the original claim or redirect an existing flow to another client. Keep untrusted route and EndpointSlice writers out of trusted namespaces.

See the [capacity limits](../connections.md#voice) and [metric definitions](../monitoring.md#reading-the-signals). The operator stats endpoint shows plugin health and two-way traffic.

## Synthetic validation

Run `./hack/voice/check.sh` with Server checked out alongside Gateway, or set `SERVER_DIR`. It runs two Gateway instances and two Server Agent bridges against synthetic UDP clients and plugin sockets. Set `VOICE_LOAD=1` to simulate 16 clients at 50 packets per second each for five seconds, with a replica switch halfway through. The regular Gateway build does not need Server.
