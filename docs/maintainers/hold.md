# Java hold protocol and test evidence

## How it works

A route asks for holds with `spec.unavailable.holdTimeout`. The operator sets it while a server starts or sleeps (the class's `startupTimeout`, at most 5 minutes), never while it is stopped.

1. **Join.** The route is drained, has no ready endpoint or could not connect. A login or transfer requests a wake if `wakeOnJoin` is set. The gateway then looks up the client's protocol in the [hold profiles](../../minecraft/hold.go).
2. **Offline login.** The gateway answers Login Start with Login Success for the name and UUID the client claimed, without an Encryption Request: an offline login.
   - It authenticates no one, grants nothing, and forwards nothing.
   - The client acknowledges and enters the configuration phase. It shows a loading screen there until the server finishes configuration, which the gateway never does.
3. **Waiting.** The gateway sends a keep-alive every 10 seconds (the client drops a connection that is silent for 30), and reads and drops what the client sends. A client that sends nothing for 45 seconds is gone. Every 500 ms the gateway checks the route.
4. **Transfer.** Once a test connection to a ready backend succeeds, the gateway sends a Transfer to the handshake hostname and port. It strips Forge and Floodgate suffixes. Starting with Java 26.4, the connection properties travel in a separate map. The probe avoids sending the client back to an endpoint that still refuses connections.
   - The client opens a new connection with intent transfer.
   - The gateway forwards that connection like any join, unchanged.
   - The server authenticates the player with Mojang as usual, which is why it must accept transfers (`accepts-transfers=true`, enforced by the runtime from 1.20.5).
5. **Giving up.** After `holdTimeout`, or when the route stops asking for holds (the server was stopped), disappears or is recreated, the client gets a configuration Disconnect with the route's current [unavailable disconnect message](../routes.md#unavailable-response) (the last one it had, if it disappeared), even if its backend is ready by then.
6. **Shutdown.** A replica that shuts down, or stops serving because its Lease lapsed, transfers its held clients at once, and so a join whose backend dial was still running. They reconnect through the load balancer to another replica, which holds them again.

A held client is never a counted connection, so a hold does not affect activity reports.

## Who is held

**Forwarding and holding have different requirements.** Gateway forwards a compatible Java handshake to a ready server without consulting the hold profiles. The backend handles the client version. While a server starts, Gateway must send packets the client understands.

| Java Edition | Protocol | Login Success after the player profile | Configuration Transfer |
|---|---|---|---|
| 1.20.5–1.21.1 | 766–767 | Strict error handling flag | `0x0B` |
| 1.21.2–26.1.2 | 768–775 | No extra fields | `0x0B` |
| 26.2 | 776 | Session UUID | `0x0B` |
| 26.3 | 777 | Session UUID | `0x0C` |
| 26.4–26.4.1 | 778–779 | Session UUID and connection options byte | `0x0C` with properties |

[Transfers arrived in 1.20.5](https://www.minecraft.net/en-us/article/minecraft-java-edition-1-20-5). Older clients, unknown protocols and joins beyond the [hold limits](../flags.md#connections-and-shutdown) (1,000 per replica by default) get the reconnect message. A Java status ping never requests a wake.

### Java 26.4 addresses

[Mojang's 26.4 protocol changes](https://www.minecraft.net/en-us/article/minecraft-java-edition-26-4) let the handshake carry addresses such as `play.example.com?_id=room%2B1&event`. Gateway matches only `play.example.com`. With an SRV redirect, this is the resolved target. The origin property `_o` cannot redirect a player to another route.

For a ready backend the entire original handshake passes through. For a hold, Gateway sends zero connection options, leaving encryption and compression off until the client reconnects to the server. It sends the decoded properties in the Transfer, including a zero count for a plain address. In the example, `_id` has value `room+1` and `event` has an empty value. The last occurrence of a repeated key wins. A malformed property escape falls back to the reconnect message before login completes.

### Checking a new Minecraft release

The [packet tests](../../minecraft/hold_test.go) check framed Login Success and Transfer bytes for each supported protocol. The expected bytes are independent of the profile the simulated client uses. Run `go test ./minecraft -run TestHoldPacketsByVersion -v` to check the matrix offline.

The `Test Minecraft` job in [Dev Release](../../.github/workflows/dev-release.yml) checks Mojang's latest stable release with the runner's Java 25 on pushes to `main` and weekly. Run Dev Release manually with `all_releases` for the full history. Pull requests use local fixtures.

From the repository root, run either command with Go, curl, Python 3.9+ and Docker. Omit `--latest` to compare every available report. To use an installed Java 25 instead of Docker, set `QUMINE_REPORT_JAVA` to the absolute path of its `java` executable.

```sh
hack/hold-packets.sh --latest
hack/hold-packets.sh
```

The script compares packet IDs with the compiled gateway and checks the field names, types and order in the handshake, Login Start, Login Success, Login Acknowledged and Transfer. Official reports start with 1.21. The 1.20.5–1.20.6 profile predates them. An unknown protocol or changed layout fails the check. Review the packet codecs and verify the login, wait and transfer before enabling a new profile. Matching fields alone cannot establish wire compatibility.

## Tested

- **Real client.** A vanilla 26.3 client with an offline account waited on a sleeping Folia server. It answered the keep-alive at 10 seconds, followed the Transfer and reached Folia's Encryption Request. The login then failed, as it must with an offline account, so authenticated play is untested. On a route that never became ready (`holdTimeout: 20s`), the client showed the route's message with § colors and the line break intact.
- **26.4 and 26.4.1 client codecs** decoded a sleeping status, Login Success, a keep-alive and a Transfer over loopback. A client using those codecs sent the transfer handshake to a fake backend. This check used no player account or running game server.
- **Client code.** The 26.3 client is not obfuscated. Its code confirms the rest of the design:
  - it follows a Transfer without a prompt or setting, in configuration and in play (`ClientCommonPacketListenerImpl.handleTransfer`);
  - its only timeout is the 30-second read timeout (`Connection`);
  - it accepts an offline Login Success without a warning;
  - it keeps its connect screen up while in configuration.
