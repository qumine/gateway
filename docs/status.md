# Status and drain

Look at the parent entry for your Gateway, controller and listener. A condition is current only if its `observedGeneration` matches `metadata.generation`.

```sh
kubectl -n qumine-system describe gateway minecraft
kubectl -n games get minecraftroute survival -o yaml
```

## Route conditions

| Condition | Interpretation |
| --- | --- |
| `Accepted` | The route is attached and keeps at least one hostname. If false, check the namespace policy, the listener and whether the hostnames intersect. |
| `ResolvedRefs` | The Service and required ports exist. Check EndpointSlices separately for ready addresses. |
| `PartiallyInvalid` | The route lost some hostnames, listed in `conflictedHostnames`. Losing all of them gives `Accepted=False` with `HostnameConflict`. |
| `Programmed` | All live replicas have applied this generation. True means at least one matching port is open on every live replica that reports its ports. False (`NotProgrammed`) means Gateway cannot confirm that, and some replicas may still serve the route. Neither proves the backend accepts joins. |

A GatewayClass reports `Accepted`. A Gateway reports `Accepted` and `Programmed`. Each listener also reports `Conflicted`, `ResolvedRefs`, supported kinds and the number of attached routes, including conflicted ones. Listener conditions describe the sockets of the elected writer, the one replica that writes status.

For route parents, the writer checks its own sockets and the open ports that live replicas in the same scope report in their Leases. A parent needs at least one matching port open on all of them. A failed bind can therefore leave one parent at `Programmed=False` while other listeners keep serving. Once the socket recovers, the next Lease renewal reports it without a route edit. An expired replica drops out after the Lease safety margin and a fresh list.

Older versions don't report open ports and, as the writer, check only their own sockets. They still count for generation acknowledgement. Finish a rolling upgrade before relying on socket status across replicas.

## Backend availability

Run `kubectl -n games get mcroute` for a quick check. The Java, Bedrock and Voice columns show the first reason found across parents. A blank cell means no parent reported one. For multiple parents, use `-o yaml` and check each parent and generation.

A parent reports `JavaBackendAvailable`, `BedrockBackendAvailable` or `VoiceBackendAvailable` for each protocol where a hostname reaches the route. The writer uses its own view of the endpoints, and endpoint changes update these conditions without a new route generation.

| Reason | Meaning |
| --- | --- |
| `Ready` (True) | The message gives the number of ready endpoints. Java needs TCP. Bedrock and voice need both TCP and UDP. A voice target counts only when Java also has a ready endpoint at that IP. |
| `Drained` (False) | The writer has applied drain locally. This hides endpoint and reference problems. |
| `Unresolved` (False) | The Service or required port cannot be resolved for this protocol. |
| `NoReadyEndpoints` (False) | The Service ports resolve but no ready endpoint has the required targets. |

These conditions are advisory. They don't probe the server, check listener sockets or confirm voice registration. **Only `Programmed` acknowledges drain across replicas.**

## Draining a route

Set `spec.drain: true` through the route owner. Wait for **every relevant parent** to report `Programmed` at the generation that set drain. True and False both acknowledge the change across live replicas of that Gateway scope. A True from an earlier generation does not count and can stay visible for a while. A missing Gateway or unattached route may never acknowledge, so limit the wait and investigate stale replicas before you stop the backend.

New joins then get the unavailable response and can still request wakes if enabled. Existing Java and Bedrock sessions continue, so let players leave before stopping the world. Voice forwarding stops on drain.

## Replica readiness

Each replica renews a 20s Lease every 5s by default. If it cannot renew, it stops accepting new traffic and fails `/readyz` one second before the Lease expires. It must renew and catch up with routes before serving again. Existing Java and Bedrock sessions survive. A replica that renews but has a stuck route watch can delay acknowledgements.

Keep replicas in a scope on the same version and use an API server with numeric resource versions. A writer change or missing Lease can delay acknowledgement by the lease duration plus one second. See [lease flags](flags.md#scope-and-replica-leases).

## Counters

Counters belong to the route across parents. Each replica can update them.

- `status.wakeRequests` increases when a join finds the backend unavailable and wake is enabled. Each replica groups requests within 10 seconds, so the counter can lag. Java pings never count. Bedrock discovery counts only with `OnDiscovery`.
- With `activityReportInterval`, `status.activity.reportSequence` advances as replicas report. Each replica advances `activeSequence` as soon as its first session counts, at each interval while it has counted sessions, and when its last counted session ends. These sequences measure change, not player totals.
- A Java connection counts once it stays open for 60 seconds after its encryption response, and a Bedrock media session once it lasts 60 seconds. Held clients and voice traffic do not count. A replica that loses a route can still report sessions from before the change.

To decide that a world is idle, first check that `reportSequence` still advances within two report intervals. If `spec.parentRefs` names several Gateways, check **each Gateway** in `status.activity.gatewayReports`. An entry has a `namespace`, a `name` and the route-wide `reportSequence` at that Gateway's last report. Listener sections on one Gateway share an entry. The list holds at most eight entries, and removed parents drop out on the next activity write.

Use your own clock and require every expected Gateway to have advanced within the last two intervals. With a missing or stale entry, activity is unknown, even if the route-wide sequence still advances. Start over when the route UID or parents change. Player activity itself is in the route-wide `activeSequence`.

A ready replica can still fail to write counters, which delays wake requests. While it can renew its Lease, other replicas in the same scope [report its counted sessions](maintainers/architecture.md#counter-write-failures). If Lease updates also stop, an occupied world can look idle. Alert on [status write failures](monitoring.md#reading-the-signals) and check API access and webhooks.
