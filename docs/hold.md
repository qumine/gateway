# Wake a Java server and hold the player

A player can wait on the loading screen while a controller starts the world. Once a ready endpoint accepts a test connection, Gateway asks the client to reconnect to the same address. If the wait expires, the player sees your retry message.

Players waiting on the same route and ready endpoint set share a TCP check on each replica. Checks start at most once every 500 ms. Each player keeps their own timeout and keep-alives. Gateway checks the route and endpoint again before each transfer.

## Before you start

- Start with the [local Java route](quickstart.md#2-route-your-first-connection) and a compatible client. Keep the port forward open for both connections. In production use a hostname and port that lead back to Gateway.
- Enable `accepts-transfers=true` in the backend's `server.properties` and restart it if needed. Keep online authentication enabled. First verify a normal join while the server is ready.
- **Automatic startup requires a controller** that watches `status.wakeRequests`, starts the right backend and clears any drain when ready. Gateway and the standalone Server chart alone cannot wake a world. Without a controller you can test the hold by starting the backend yourself.

For **QuMine Operator**, configure the managed world's class and gateway exposure. The Operator sets the hold while the world sleeps or starts, using the class's `startupTimeout` (up to **5m**). A deliberately stopped server has no hold. Leave managed routes to the Operator.

## Configure a manual route

This complete example extends the quickstart's `games/survival`. For an existing custom route, merge just `spec.unavailable` into its source, preserving the parents, hostnames and ports. Save the result as `survival.yaml`.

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

Choose a positive `holdTimeout` up to **10m** for a manually written route. Allow enough time for startup and readiness. Omit the timeout to request a wake and immediately show the retry message. Omit `wakeOnJoin` for a hold during a planned startup without automatic wake.

```sh
kubectl apply -f survival.yaml
kubectl -n games describe minecraftroute survival
kubectl -n games get minecraftroute survival -w \
  -o custom-columns=NAME:.metadata.name,WAKES:.status.wakeRequests
```

## How it works

1. Let a test world sleep through its controller. Keep the Service and route present. Confirm the backend has no ready endpoints or the route is drained. Watch the counter in a separate terminal.
2. Refresh **Multiplayer** at `localhost:25566`. Expect the sleeping MOTD and 0/0 players. Java server-list pings never wake the world.
3. Join the server. A login or transfer can advance the counter. Repeated joins may share one increment per replica within 10 seconds. Check that the controller starts the server.
4. While waiting, the player stays on a loading screen. Gateway checks every half second. When the route is undrained and the ready endpoint accepts a connection, the client reconnects and the backend authenticates the player.
5. If the world stays unavailable, expect the retry message at timeout. Check [the route and controller](troubleshooting.md#a-sleeping-server-stays-asleep) if the counter changed but startup never began. If transfer fails, check DNS and the backend's transfer setting.

Remove the hold and wake fields when the world should stay stopped. To restore the original local example, reapply the quickstart route from the same field manager.

## Who is held

Gateway has hold profiles for Java **1.20.5 through 26.4.1** (protocols 766–779). Older or unknown protocols and joins over the per-replica capacity (default 1,000) receive the retry message and can still request a wake. A ready server receives compatible Java handshakes unchanged regardless of hold support.

### Java 26.4 addresses

Match the primary hostname before `?`. With SRV, use the resolved target. Transfer preserves valid connection properties. A malformed escape can trigger the retry message.

## Security

Anyone with the hostname can trigger startup before authentication. A hold grants no access to the world. Only the new connection reaches the backend. Keep online mode enabled and treat client-supplied cookies as untrusted.

## Limits

A hold cannot preserve an existing play session through a restart. Removing the hold, deleting the route or recreating it ends the wait. A replica that stops serving may transfer early so the client can try another replica.

## Tested

A vanilla 26.3 client reached backend authentication after transfer and displayed the configured timeout message on an unavailable route. The run used an offline account and ended before authenticated play. Checks for 26.4 and 26.4.1 used client codecs and a fake backend. Verify modded clients and Geyser separately.

### Checking a new Minecraft release

See the [compatibility procedure and evidence](maintainers/hold.md#checking-a-new-minecraft-release) before extending the supported range.
