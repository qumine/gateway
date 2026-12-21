# Bedrock acceptance checks

Follow the [Bedrock guide](../bedrock.md) first.

## Public acceptance

Use two signed-in clients behind the same NAT. Check two hostnames on the same external port, one native and one cross-play. Verify list entries, concurrent joins, movement in distinct worlds, reconnects, per-world access and a rejected unknown hostname. Check a third Java connection on the cross-play hostname. Repeat after sleep and during drain. Test certificate renewal and inspect the offered UDP address from outside the cluster. A successful list ping alone cannot verify gameplay.

## Multi-replica loopback prototype

The production chart still requires one Bedrock replica and uses Recreate.
Run the experiment from the Gateway module root without a cluster or game server.

```sh
go test -race ./dataplane -run '^TestBedrockReplicas$' -count=1 -v
```

The test starts two independent Gateway dataplanes, A and B. An HTTP proxy
on one TCP socket alternates join requests while preserving Host. Both
replicas route `play.example.com` and `other.example.com` to separate fake
worlds with ready signaling and media endpoints. Each replica advertises
one loopback UDP port in its SDP answers. The verbose log shows each join's
source and advertised destination.

The existing single-replica test cannot catch a deployment that sends media
to a different replica from the one that registered the ICE username.
The prototype passed 20 consecutive runs under the race detector with these checks.

- Four clients share one source IP and use distinct UDP ports, modeling the
  public side of a NAT. Both worlds join through both replicas. Clients read
  the sole candidate from SDP and send STUN checks in reverse join order.
  Sending A's check to B first leaves that tuple free for B's own world.
  Each client exchanges distinct datagrams and replies with its expected world.
- With A removed from signaling and its TCP listener closed, both of its
  established sessions still pass media. B keeps both worlds working and
  accepts a fifth join. The fixture closes A's upstream UDP sockets to end
  the sessions without waiting for the 60-second idle timeout. A exits before
  forced shutdown and releases its port.
- A replacement reuses A's endpoint and handles a sixth join. B's existing
  and newly admitted clients still exchange media.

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
