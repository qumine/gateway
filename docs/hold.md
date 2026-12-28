# Wake a Java server and hold the player

A player can wait on the loading screen while a controller starts the world. Once the server accepts connections, Gateway asks the client to reconnect to the same address. If the wait runs out, the player sees your retry message.

## Before you start

- Complete the [local Java route](quickstart.md#2-route-your-first-connection) and confirm you can join while the server is ready, using a [client that can be held](#who-is-held). Keep the port forward open, since the client connects twice. In production, use a hostname and port that lead back to Gateway.
- Set `accepts-transfers=true` in the backend's `server.properties` and restart it if needed. Keep online authentication enabled.
- **Automatic startup requires a controller** that watches `status.wakeRequests`, starts the right backend and clears any drain when it is ready. Gateway and the standalone Server chart cannot start a world. To test the hold without a controller, start the backend yourself.

[QuMine Operator](https://operator.qumine.io/docs/gateway/) can start worlds for you. Configure the managed world's class and gateway exposure, and leave its routes to the Operator. It sets the hold while the world sleeps or starts, using the class's `startupTimeout` (up to **5m**). A world you stopped deliberately has no hold.

## Configure a manual route

This example extends the quickstart's `games/survival`. For an existing route, merge only `spec.unavailable` into its source. Save the result as `survival.yaml`.

```yaml
apiVersion: gateway.qumine.io/v1alpha1
kind: MinecraftRoute
metadata:
  name: survival
  namespace: games
spec:
  parentRefs:
    - name: minecraft
      namespace: qumine-system
      sectionName: java
  hostnames: [localhost]
  backendRef:
    name: survival-server
    port: 25565
  unavailable:
    motd: "Survival is sleeping. Join to start."
    disconnectMessage: "Survival is starting. Please join again shortly."
    wakeOnJoin: true
    holdTimeout: 2m
```

Set a positive `holdTimeout` that covers startup and readiness, up to **10m**. Without it, a join requests a wake and gets the retry message at once. Without `wakeOnJoin`, players wait during a planned startup but don't trigger one.

```sh
kubectl apply -f survival.yaml
kubectl -n games describe minecraftroute survival
kubectl -n games get minecraftroute survival -w \
  -o custom-columns=NAME:.metadata.name,WAKES:.status.wakeRequests
```

## Try the hold

1. Let a test world sleep through its controller. Keep the Service and route. Confirm the backend has no ready endpoints or the route is drained, and watch the wake counter in a separate terminal.
2. Refresh **Multiplayer** at `localhost:25566`. Expect the sleeping MOTD and 0/0 players. The counter should not change.
3. Join the server. The counter should advance and the controller should start the world. Repeated joins within 10 seconds may share one increment per replica.
4. Wait on the loading screen. Gateway checks every half second. When the route is undrained and a ready endpoint accepts a connection, the client reconnects and the backend authenticates the player.
5. If the world stays unavailable, expect the retry message at timeout. If the counter changed but startup never began, check [the route and controller](troubleshooting.md#a-sleeping-server-stays-asleep). If the transfer fails, check DNS and the backend's transfer setting.

Remove the hold and wake fields when the world should stay stopped. To restore the original example, reapply the quickstart route from the same field manager.

## Who is held

Gateway can hold Java **1.20.5 through 26.4.1** (protocols 766–779). Other versions, and joins over the per-replica capacity (default 1,000), get the retry message and can still request a wake. A ready server receives every compatible Java client, whether or not Gateway can hold it.

### Java 26.4 addresses

Use the primary hostname, without anything from `?` on, in the route. With an SRV record, use the resolved target. The transfer keeps valid connection properties. A malformed escape can trigger the retry message.

## Security

Anyone with the hostname can trigger startup before authentication. A hold grants no access to the world, and only the new connection reaches the backend. Keep online mode enabled and treat client-supplied cookies as untrusted.

## Limits

A hold cannot carry an existing play session through a restart. Removing the hold, deleting the route or recreating it ends the wait. A replica that stops serving may transfer players early so they can try another one.

Players waiting for the same route and endpoints share one TCP check per replica, at most every 500 ms. Each player keeps their own timeout. Gateway checks the route and endpoint again before each transfer.

## Tested

With an offline account, a vanilla 26.3 client reached backend authentication after a transfer, but not authenticated play. On a route that stayed unavailable, it displayed the timeout message. Checks for 26.4 and 26.4.1 used client codecs and a fake backend. Test modded clients and Geyser yourself. See the [test evidence](maintainers/hold.md#tested).
