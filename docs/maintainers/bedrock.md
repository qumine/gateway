# Bedrock acceptance checks

Follow the [Bedrock guide](../bedrock.md) first.

## Public acceptance

Use two signed-in clients behind the same NAT. Check two hostnames on the same external port, one native and one cross-play. Verify list entries, concurrent joins, movement in distinct worlds, reconnects, per-world access and a rejected unknown hostname. Check a third Java connection on the cross-play hostname. Repeat after sleep and during drain. Test certificate renewal and inspect the offered UDP address from outside the cluster. A successful list ping alone cannot verify gameplay.
