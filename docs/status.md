# Status and drain

Check the parent matching your Gateway, controller and listener. Compare each condition's `observedGeneration` to `metadata.generation` before acting.

```sh
kubectl -n qumine-system describe gateway minecraft
kubectl -n games get minecraftroute survival -o yaml
```

## Route conditions

| Condition | Interpretation |
| --- | --- |
| `Accepted` | The route attaches and retains a hostname. Check namespace policy, listener and hostname intersection on failure. |
| `ResolvedRefs` | The Service and required ports resolve. Check EndpointSlices separately for ready addresses. |
| `PartiallyInvalid` | A listener lost some claims. Inspect `conflictedHostnames`. Losing every claim gives `Accepted=False` with `HostnameConflict`. |
| `Programmed` | The generation has been acknowledged. True means a hostname reaches a served listener. False (`NotProgrammed`) means the parent is unserved. Neither proves the backend accepts joins. |

GatewayClass reports `Accepted`. Gateway reports `Accepted` and `Programmed`. Each listener also reports `Conflicted`, `ResolvedRefs`, supported kinds and attached route count. The count includes conflicted routes. Gateway listener conditions describe the elected writer’s sockets.

For route parents, the writer checks its own sockets and the open ports reported on live replica Leases in the same scope. A parent needs at least one matching port open across those replicas. A failed bind can therefore leave one parent at `Programmed=False` while other listeners keep serving. The next successful Lease renewal reports a recovered socket without a route edit. An expired peer drops out after the Lease safety margin and a fresh list.

During a rolling upgrade, older replicas omit the open-port report. They still count for generation acknowledgement, but their sockets cannot be checked. An older writer checks only its own sockets. Finish the rollout before relying on cross-replica socket status.

## Backend availability

Run `kubectl -n games get mcroute` for a quick check. The Java, Bedrock and Voice columns show the first matching reason across parents for each protocol. A blank cell means no matching condition was reported. For multiple parents, inspect `-o yaml` and check the parent and generation.

A parent reports `JavaBackendAvailable`, `BedrockBackendAvailable` or `VoiceBackendAvailable` for each protocol where a hostname reaches the route. The elected writer uses its local routing snapshot. EndpointSlice changes can update these conditions without a new route generation.

| Reason | Meaning |
| --- | --- |
| `Ready` (True) | The message counts ready endpoints. Java needs TCP. Bedrock and voice each need paired TCP and UDP targets. A voice target counts only when Java also has a ready endpoint at that IP. |
| `Drained` (False) | The writer has applied drain locally. This takes precedence over endpoint and reference checks. |
| `Unresolved` (False) | The Service or required port cannot be resolved for this protocol. |
| `NoReadyEndpoints` (False) | The Service ports resolve but no ready endpoint supplies the required targets. |

These conditions are advisory. For example, Java can be ready while Bedrock lacks a UDP target. Readiness does not probe the server, check listener sockets or confirm voice registration. **Only `Programmed` acknowledges drain across replicas.**

## Draining a route

Set `spec.drain: true` through the route owner. Wait for **every relevant parent** to report `Programmed` at the generation that set drain. Either True or False at that generation acknowledges the change across live replicas of that scope. An earlier True can remain visible during rollout. A missing Gateway or unattached route may never acknowledge. Bound the wait and investigate stale replicas before stopping the backend.

New joins then receive the unavailable response and can still request wakes if enabled. Existing Java and Bedrock sessions continue. Allow them to leave before stopping the world. Voice forwarding stops on drain.

## Replica readiness

Each replica renews a Lease every 5s by default. One second before the 20s lease expires it stops accepting new traffic and fails `/readyz`. It must renew and catch up with routes before serving again. Existing Java and Bedrock sessions survive loss of the Lease. A replica with a stuck route watch that still renews can delay acknowledgements.

Keep replicas in a scope on matching versions and use API servers with numeric resource versions. A writer change or missing Lease can delay acknowledgement by a lease duration plus one second. See [lease flags](flags.md).

## Counters

Counters belong to the route across parents. Each replica can update them.

- `status.wakeRequests` increases for unavailable joins with wake enabled. Each replica groups requests within 10 seconds, so the counter can lag. Java pings never count. Bedrock discovery requires `OnDiscovery`.
- With `activityReportInterval`, `status.activity.reportSequence` advances as replicas report. Each replica advances `activeSequence` as soon as its first session counts, at each interval while it has counted sessions, and when its last counted session ends. These sequences measure change, not player totals.
- Java connections count after staying open 60 seconds following the encryption response. Bedrock media sessions count after 60 seconds. Held clients and voice traffic do not count. A replica that loses a route can still report active sessions from before the change.

For a single Gateway, check that `reportSequence` advances within two report intervals before inferring idleness. If `spec.parentRefs` names multiple Gateways, check **each Gateway** in `status.activity.gatewayReports`. Each entry has a `namespace`, a `name` and the aggregate `reportSequence` at that Gateway’s last report. Several listener sections on one Gateway share an entry. The list holds at most eight entries. Removed parents drop out on the next activity write.

For example, if Java advances from 12 to 15 while Bedrock stays at 11, the route still receives reports but Bedrock may be silent. Use your own clock and wait for every expected Gateway to advance within the last two intervals. A missing or stale entry leaves activity unknown. Start observations over when the route UID or parents change. Continue checking the route-wide `activeSequence` for player activity.

A ready replica can fail to write counters. Wake requests can be delayed. While the replica can renew its Lease, peers in the same scope [report its counted sessions](maintainers/architecture.md#counter-write-failures) on their next report after observing the failure. If Lease updates also stop, an occupied world can still appear idle. Alert on [status write failures](monitoring.md#reading-the-signals) and check API access and webhooks.
