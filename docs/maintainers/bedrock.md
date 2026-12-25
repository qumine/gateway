# Bedrock acceptance checks

Follow the [Bedrock guide](../bedrock.md) first.

## Public acceptance

Use two signed-in clients behind the same NAT. Check two hostnames on the same external port, one native and one cross-play. Verify list entries, concurrent joins, movement in distinct worlds, reconnects, per-world access and a rejected unknown hostname. Check a third Java connection on the cross-play hostname. Repeat after sleep and during drain. Test certificate renewal and inspect the offered UDP address from outside the cluster. A successful list ping alone cannot verify gameplay.

## Real-client startup test plan

Use one replica and two test hostnames, one sleeping and one ready. Record the Bedrock client platform, build, backend type and version, TLS setting, effective policy and timeout. Repeat with native Bedrock and Geyser. Keep SDP, client addresses and ICE credentials out of reports.

1. Refresh the list under `OnJoin`. Check that wake requests stay flat. Join the ready world and keep a second player moving there throughout the test.
2. Join the sleeping hostname with the [example settings](../bedrock.md#wait-for-startup). Record whether the client sends a POST, how long it stays connected and when the endpoint pair becomes ready. Clear drain and wake before publishing the pair within 8s. Check for one wake, a successful answer, UDP binding and movement without a second tap.
3. Delay readiness beyond 8s. Record the client timeout or 503 and verify a fresh join works once ready. Repeat while canceling in the client, then while replacing the route. Neither abandoned offer should reach the backend.
4. Refresh with `OnDiscovery` on both sides, then restrict one side to `OnJoin`. Only the first refresh should wake. Repeat with `Disabled` and confirm even a join leaves wake requests unchanged. Compare [join outcomes and relay drops](../monitoring.md) across runs and allow for wake coalescing.

## Multi-replica loopback prototype

The production chart still requires one Bedrock replica and uses Recreate.
Run the experiment from the Gateway module root without a cluster or game server.

```sh
go test -race ./dataplane -run '^TestBedrockReplicas$' -count=1 -v
```

The test starts two independent Gateway dataplanes behind one TCP address
that alternates join requests between them. Each advertises its own UDP port.
It checks that media stays on the replica that answered the join and
registered its ICE username, including while one replica drains and is
replaced. The single-replica test cannot catch media sent to the wrong replica.

### Proposed deployment

1. Give each replica a stable identity, for example a StatefulSet ordinal.
   Use one shared TCP Service for both hostnames. Preserve the Host header
   and plan TLS termination and client IP preservation for signaling limits.
2. Provision a dedicated UDP forwarding rule per ordinal. For example,
   `203.0.113.7:19132/UDP` targets only A and `203.0.113.7:19133/UDP`
   targets only B, both on Pod port 19132. Inject each ordinal's own
   `--bedrock-advertise-addresses` and `--bedrock-advertise-port`. Verify
   bidirectional reachability before adding that Pod to TCP rotation.
   Source-IP affinity cannot distinguish players sharing a NAT.
3. Withdraw one replica from TCP rotation, drain persistent signaling
   connections and allow outstanding answers their 30-second ICE binding
   window before stopping the listener. Listener shutdown drops pending
   registrations. Keep the dedicated UDP target reachable through session
   drain. A shared readiness gate that removes the Pod from both Services
   would break this sequence. Verify provider behavior during termination
   and budget termination grace for withdrawal and Gateway shutdown.
4. Reassign the endpoint only after the old owner exits. Check the replacement
   before rotating the next replica. A crash or expired shutdown deadline
   interrupts remaining sessions. Players must reconnect.

This experiment uses synthetic NetherNet signaling, STUN and opaque media.
It does not exercise a real NAT, NAT rebinding, DTLS/SCTP gameplay, TLS,
Kubernetes readiness, replica leases or cloud load balancers. Before changing
the chart, repeat public acceptance through a real rollout, including joins
between SDP delivery and first media, and verify that UDP stays pinned while
TCP drains.
