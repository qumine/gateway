# Bedrock acceptance checks

Set up routes with the [Bedrock guide](../bedrock.md) first.

## Public acceptance

Use two signed-in clients behind the same NAT and two hostnames on the same external port, one native and one cross-play.

- Verify list entries, concurrent joins, movement in separate worlds, reconnects, per-world access and a rejected unknown hostname. A successful list ping does not prove gameplay works.
- Add a third player from Java on the cross-play hostname.
- Repeat after sleep and during drain.
- Test certificate renewal and inspect the offered UDP address from outside the cluster.

## Real-client startup test plan

Use one replica and two test hostnames, one sleeping and one ready. Record the Bedrock client platform and build, backend type and version, TLS setting, effective policy and timeout. Repeat with native Bedrock and Geyser. Keep SDP, client addresses and ICE credentials out of reports.

1. Refresh the list under `OnJoin`. The wake requests should not change. Join the ready world and keep a second player moving there throughout the test.
2. Join the sleeping hostname with the [example settings](../bedrock.md#wait-for-startup). Clear drain and wake before publishing the endpoint pair within 8s. Record whether the client sends a POST, how long it stays connected and when the pair becomes ready. Check for one wake, a successful answer, UDP binding and movement without a second tap.
3. Delay readiness beyond 8s. Record the client timeout or 503 and verify a fresh join works once ready. Repeat while canceling in the client, then while replacing the route. Neither abandoned offer should reach the backend.
4. Refresh with `OnDiscovery` on both sides, then restrict one side to `OnJoin`. Only the first refresh should wake. Repeat with `Disabled`, where even a join should leave wake requests unchanged. Compare [join outcomes and relay drops](../monitoring.md#reading-the-signals) across runs and allow for wake coalescing.

## Multi-replica loopback prototype

The production chart still requires one Bedrock replica with Recreate. This experiment runs several replicas on loopback, without a cluster or game server. Run it from the repository root.

```sh
go test -race ./dataplane -run '^TestBedrockReplicas$' -count=1 -v
```

The test starts two independent Gateway dataplanes, each advertising its own UDP port, behind one TCP address that alternates join requests between them. It checks that media stays on the replica that answered the join and registered its ICE username, also while one replica drains and is replaced. The single-replica test cannot catch media sent to the wrong replica.

### Proposed deployment

1. Give each replica a stable identity, for example a StatefulSet ordinal. Use one shared TCP Service for both hostnames. Preserve the Host header and plan TLS termination and client IP preservation for signaling limits.
2. Provision a dedicated UDP forwarding rule per ordinal. For example, `203.0.113.7:19132/UDP` targets only A and `203.0.113.7:19133/UDP` targets only B, both on Pod port 19132. Inject each ordinal's own `--bedrock-advertise-addresses` and `--bedrock-advertise-port`. Verify that traffic flows both ways before adding that Pod to TCP rotation. Source-IP affinity cannot distinguish players sharing a NAT.
3. To stop a replica, withdraw it from TCP rotation, drain persistent signaling connections and give outstanding answers their 30-second ICE binding window before stopping the listener, since listener shutdown drops pending registrations. Keep the dedicated UDP target reachable until sessions have drained. A shared readiness gate that removes the Pod from both Services would break this sequence. Verify how the provider behaves during termination, and budget termination grace for withdrawal and Gateway shutdown.
4. Reassign the endpoint only after the old owner exits. Check the replacement before rotating the next replica. A crash or expired shutdown deadline interrupts remaining sessions, and players must reconnect.

The experiment uses synthetic NetherNet signaling, STUN and opaque media. It does not cover a real NAT, NAT rebinding, DTLS/SCTP gameplay, TLS, Kubernetes readiness, replica leases or cloud load balancers. Before changing the chart, repeat public acceptance through a real rollout, including joins between SDP delivery and first media, and verify that UDP stays pinned while TCP drains.
