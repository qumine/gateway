# Troubleshoot a connection

Start with the address the player entered, then check the route and its backend. The commands use the [quickstart](quickstart.md) names. Substitute your own.

The [diagnostics CLI](releases.md#install-the-diagnostics-cli) can check listener selection, ready endpoints and the last route acknowledgement without waking a world. Run [`qumine-gateway explain localhost --gateway qumine-system/minecraft`](reference.md#explain-a-hostname).

## Why can't I join?

### Connection refused

For the local quickstart, check that the port forward is still running, or start it again.

```sh
kubectl -n qumine-system port-forward \
  service/edge-gateway 25566:25565
```

Wait for **Forwarding from** and enter `localhost:25566`. `127.0.0.1` does not match the `localhost` route.

### Check the Gateway and route

For a public installation, first check that the player's hostname resolves to the external address of the game Service.

```sh
kubectl -n qumine-system get service edge-gateway
kubectl -n qumine-system get pods -l app.kubernetes.io/instance=edge
kubectl -n qumine-system describe gateway minecraft
kubectl -n games describe minecraftroute survival
```

Look at the parent and listener that serve this address. A condition is current only if its observed generation matches the resource's generation.

| What you see | What to check |
| --- | --- |
| No parent status | Check the Gateway name, namespace, GatewayClass controller and listener name. |
| `NotAllowedByListeners` | Check the route kind and the listener's namespace policy. For a [selector](helm.md#public-access), inspect the namespace labels with `kubectl get namespace games --show-labels`. |
| `HostnameConflict` | Inspect `conflictedHostnames`. The oldest route keeps a contested name on that listener. Choose a unique name or coordinate with the route owner. |
| `BackendNotFound` | Confirm the backend name and Service port in the route's namespace. |
| `Programmed` has not caught up | Check listener binding, replica readiness and [Lease acknowledgements](status.md). |

## The route looks healthy but the server is unavailable

A Service can resolve before it has an endpoint ready to accept players.

```sh
kubectl -n games get service survival-server -o yaml
kubectl -n games get endpointslices \
  -l kubernetes.io/service-name=survival-server -o yaml
kubectl -n games get minecraftroute survival -o yaml
```

Check the Service selector, port mapping and endpoint readiness. Then check `spec.drain` on the route, which stops new connections to the backend on purpose. If a controller owns the route, check the controller's status before you change anything.

## A sleeping server stays asleep

Java server-list pings never request a wake. Check that the route sets `spec.unavailable.wakeOnJoin`, then join while you watch the wake counter.

```sh
kubectl -n games get minecraftroute survival -w \
  -o custom-columns=NAME:.metadata.name,WAKES:.status.wakeRequests
```

Gateway groups repeated requests, so the count can lag. If it increases but no server starts, check the controller, since Gateway does not start Pods itself. If the player gets the retry message instead of waiting, check [which clients can be held](hold.md#who-is-held), the route's hold timeout and the backend's `accepts-transfers` setting.

## Bedrock lists the world but cannot join

Confirm that TCP signaling and UDP media reach the same replica. Check that each advertised IP and public UDP port forwards to the [Bedrock listener](helm.md#bedrock-and-upgrades) (default 19132). A rising number of expired joins in the [metrics](monitoring.md#reading-the-signals) means signaling succeeded but the first UDP binding never arrived.

## Where to look next

```sh
kubectl -n qumine-system logs -l app.kubernetes.io/instance=edge \
  --prefix --since=10m --tail=100
```

Use the replica name to narrow down a listener or Lease problem. See [logs and metrics](monitoring.md) for per-Pod checks and [voice diagnostics](voice.md#validation-and-rollback) for audio problems.

Redact player addresses, real hostnames and private session data before sharing logs. [Report sensitive issues privately](../SECURITY.md).
