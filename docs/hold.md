# Holding joining players

A player joining a sleeping server can wait on the loading screen until it starts. The gateway then asks the client to reconnect to the same address. A player whose client cannot be held gets the route's disconnect message and can rejoin manually.

During a hold the gateway never authenticates the player. The destination server authenticates them after transfer.

## How it works

A route asks for holds with `spec.unavailable.holdTimeout`. The operator sets it while a server starts or sleeps (the class's `startupTimeout`, at most 5 minutes), never while it is stopped.

1. **Join.** The route is drained, has no ready endpoint or could not connect. A login or transfer requests a wake if `wakeOnJoin` is set. The gateway then looks up the client's protocol in the [hold profiles](../minecraft/hold.go).
2. **Offline login.** The gateway answers Login Start with Login Success for the name and UUID the client claimed, without an Encryption Request: an offline login.
   - It authenticates no one, grants nothing, and forwards nothing.
   - The client acknowledges and enters the configuration phase. It shows a loading screen there until the server finishes configuration, which the gateway never does.
3. **Waiting.** The gateway sends a keep-alive every 10 seconds (the client drops a connection that is silent for 30), and reads and drops what the client sends. A client that sends nothing for 45 seconds is gone. Every 500 ms the gateway checks the route.
4. **Transfer.** Once a test connection to a ready backend succeeds, the gateway sends a Transfer to the handshake hostname and port. It strips Forge and Floodgate suffixes. Starting with Java 26.4, the connection properties travel in a separate map. The probe avoids sending the client back to an endpoint that still refuses connections.
   - The client opens a new connection with intent transfer.
   - The gateway forwards that connection like any join, unchanged.
   - The server authenticates the player with Mojang as usual, which is why it must accept transfers (`accepts-transfers=true`, enforced by the runtime from 1.20.5).
5. **Giving up.** After `holdTimeout`, or when the route stops asking for holds (the server was stopped), disappears or is recreated, the client gets a configuration Disconnect with the route's current `disconnectMessage` (the last one it had, if it disappeared), even if its backend is ready by then.
6. **Shutdown.** A replica that shuts down, or stops serving because its Lease lapsed, transfers its held clients at once, and so a join whose backend dial was still running. They reconnect through the load balancer to another replica, which holds them again.

A join to a sleeping server also counts as a wake request (`wakeOnJoin`), exactly as before. The hold does not change how sleep and activity are measured: a held client is never a counted connection.

## Who is held

**Forwarding and holding have different requirements.** Gateway forwards a compatible Java handshake to a ready server without consulting the hold profiles. The backend handles the client version. While a server starts, Gateway must send packets the client understands.

| Java Edition | Protocol | Login Success after the player profile | Configuration Transfer |
|---|---|---|---|
| 1.20.5–1.21.1 | 766–767 | Strict error handling flag | `0x0B` |
| 1.21.2–26.1.2 | 768–775 | No extra fields | `0x0B` |
| 26.2 | 776 | Session UUID | `0x0B` |
| 26.3 | 777 | Session UUID | `0x0C` |
| 26.4–26.4.1 | 778–779 | Session UUID and connection options byte | `0x0C` with properties |

[Transfers arrived in 1.20.5](https://www.minecraft.net/en-us/article/minecraft-java-edition-1-20-5). Older clients, unknown protocols and joins beyond `--max-held-connections` (1000 by default) get the reconnect message. A Java status ping never requests a wake.

### Java 26.4 addresses

[Mojang's 26.4 protocol changes](https://www.minecraft.net/en-us/article/minecraft-java-edition-26-4) let the handshake carry addresses such as `play.example.com?_id=room%2B1&event`. Gateway matches and logs only `play.example.com`. With an SRV redirect, this is the resolved target. The origin property `_o` cannot redirect a player to another route.

For a ready backend the entire original handshake passes through. For a hold, Gateway sends zero connection options, leaving encryption and compression off until the client reconnects to the server. It sends the decoded properties in the Transfer, including a zero count for a plain address. In the example, `_id` has value `room+1` and `event` has an empty value. The last occurrence of a repeated key wins. A malformed property escape falls back to the reconnect message before login completes.

### Checking a new Minecraft release

The [packet tests](../minecraft/hold_test.go) check framed Login Success and Transfer bytes for each supported protocol. The expected bytes are independent of the profile the simulated client uses. Run `go test ./minecraft -run TestHoldPacketsByVersion -v` to check the matrix offline.

The [compatibility workflow](../.github/workflows/minecraft.yml) checks Mojang's latest stable release with the runner's Java 25 on relevant pushes to `main` and weekly. Run it manually with `all_releases` for the full history. Pull requests use local fixtures.

From the repository root, run either command with Go, curl, Python 3.9+ and Docker. To use an installed Java 25 instead of Docker, set `QUMINE_REPORT_JAVA` to the absolute path of its `java` executable.

```sh
hack/hold-packets.sh --latest
hack/hold-packets.sh
```

The script compares packet IDs with the compiled gateway and checks the field names, types and order in the handshake, Login Start, Login Success, Login Acknowledged and Transfer. Official reports start with 1.21. The 1.20.5–1.20.6 profile predates them. An unknown protocol or changed layout fails the check. Review the packet codecs and verify the login, wait and transfer before enabling a new profile. Matching fields alone cannot establish wire compatibility.

## Security

- **The offline login proves nothing and unlocks nothing.** The gateway never forwards the held connection. The player only reaches the server through the new, transferred connection, which the server authenticates with Mojang.
- **Accepting transfers does not weaken authentication.** Intent transfer only tells the server that the client was redirected; the login that follows is the normal online-mode login. Plugins must not trust cookies a client brings from elsewhere, transferred or not.
- **Anyone can be held**, as anyone can already wake a server by joining. The cost is a goroutine and a socket per held client, bounded by the per-replica limit, the hold timeout and the 45-second silence timeout.

## Limits

- Players who are already in a running server are still disconnected when it restarts. The hold can help them rejoin, but it cannot keep an existing session alive.
- A transfer uses the primary hostname and port in the handshake. Configure DNS so that address leads back to this gateway.
- Modded clients (Forge, NeoForge, Fabric) and Geyser's Java side have not been tested yet. They should behave like the vanilla client, but a client that insists on a mod handshake during configuration would wait until the hold ends.

## Tested

- **Unit tests** (`minecraft`, `dataplane`, on a fake clock):
  - the encodings, as golden bytes: modified UTF-8 in NBT, each Login Success layout, Transfer and keep-alives;
  - a hold that transfers once the backend is ready, with keep-alives every 10 seconds, and a slow test dial that neither stops them nor outlasts the hold;
  - the hold timeout; an endpoint that refuses connections; a test dial that reaches an endpoint a rollout replaced meanwhile; a route that stops holding (also as it becomes available), disappears (with the last message the hold saw, also just before the timeout) or is recreated; a client that leaves; malformed logins;
  - old clients, the hold limit, and the transfer on shutdown and when the replica stops serving, also during the backend dial.
- **envtest** exercises a drained `MinecraftRoute` with a Java 26.4.1 login (protocol 779). The client requests a wake, receives its decoded properties when transferred and rejoins through the gateway. The fake backend sees the original bytes of that second handshake.
- **26.4 and 26.4.1 client codecs** decoded a sleeping status, Login Success, a keep-alive and a Transfer over loopback. A client using those codecs sent the transfer handshake to a fake backend. This check used no player account or running game server.
- **OrbStack, protocol level** (a scripted 26.3 client against the sleeping Folia 26.3 server through the gateway):
  - Login Success from the gateway at once, then a keep-alive at 10 seconds.
  - The server woke, and the Transfer arrived at 12 seconds, when Folia was ready.
  - The reconnect with intent transfer got Folia's own Encryption Request, so the server accepted the transfer and authenticated the player itself.
- **OrbStack, real client.** The vanilla 26.3 client ran headless (Xvfb and Mesa, quick-play join, packet trace in its debug log) against the cluster, with an offline account:
  - *Sleeping Folia:*
    1. The client decoded the gateway's Login Success, acknowledged it and sent its brand and client information.
    2. It sat on "Joining world..." and answered the keep-alive at 10 seconds.
    3. At 11.5 seconds, when Folia was ready, it took the Transfer ("Transferring to new server...") and reconnected with intent transfer.
    4. Folia sent its Encryption Request. The login then failed with "Invalid session", as it must with an offline account: the server authenticated the player itself. A real account joins.
  - *A route that never becomes available* (`holdTimeout: 20s`): after 20 seconds the client showed the configuration Disconnect with the route's message, § colours and line break intact.
  - The first run found a bug the unit tests could not: 26.2 added a session UUID to Login Success, and the client refused the gateway's shorter packet. Since then, the tests decode Login Success exactly as the client does, and `hack/hold-packets.sh` lists its fields per release.
  - The client's code (26.3 is not obfuscated) confirms the rest of the design:
    - it follows a Transfer without a prompt or setting, in configuration and in play (`ClientCommonPacketListenerImpl.handleTransfer`);
    - its only timeout is the 30-second read timeout (`Connection`);
    - it accepts an offline Login Success without a warning;
    - it keeps its connect screen up while in configuration.

| Waiting on a sleeping server | After the transfer (offline test account) | Hold timeout |
|---|---|---|
| ![Joining world...](images/hold-waiting.jpg) | ![Connection failed while transferring: Invalid session](images/hold-transferred.jpg) | ![Connection Lost with the route's message](images/hold-timeout.jpg) |
