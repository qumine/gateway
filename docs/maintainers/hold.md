# Java hold protocol and test evidence

## How it works

A route asks for holds with `spec.unavailable.holdTimeout`. QuMine Operator sets it while a server starts or sleeps (the class's `startupTimeout`, at most 5 minutes), never while it is stopped.

1. **Join.** A login or transfer arrives while the route is drained, has no ready endpoint or could not connect. It requests a wake if `wakeOnJoin` is set. The gateway then looks up the client's protocol in the [hold profiles](../../minecraft/hold.go).
2. **Offline login.** The gateway answers Login Start with Login Success for the name and UUID the client claimed, without an Encryption Request. This authenticates no one, grants nothing and forwards nothing. The client enters the configuration phase and shows a loading screen until the server finishes configuration, which the gateway never does.
3. **Waiting.** The gateway sends a keep-alive every 10 seconds, because the client drops a connection that is silent for 30. It reads and discards what the client sends, and closes a client that sends nothing for 45 seconds. It checks the route every 500 ms.
4. **Transfer.** Once a test connection to a ready backend succeeds, the gateway sends a Transfer to the handshake hostname and port, without Forge and Floodgate suffixes. From Java 26.4, the connection properties travel in a separate map. The client opens a new connection with intent transfer, which the gateway forwards unchanged like any join. The server authenticates the player with Mojang as usual. It must accept transfers (`accepts-transfers=true`, enforced by the runtime from 1.20.5).
5. **Giving up.** The hold ends after `holdTimeout`, or when the route stops asking for holds (the server was stopped), disappears or is recreated. The client then gets a configuration Disconnect with the route's current [disconnect message](../routes.md#unavailable-response), or the last one if the route is gone, even if its backend is ready by then.
6. **Shutdown.** A replica that shuts down, or stops serving because its Lease lapsed, transfers its held clients at once, including a join whose backend dial was still running. They reconnect through the load balancer to another replica, which holds them again.

A held client is never a counted connection, so a hold does not affect activity reports.

## Who is held

To forward a join, Gateway needs no hold profile, since the ready server handles the client version. To hold one, Gateway must send packets the client understands.

| Java Edition | Protocol | Login Success after the player profile | Configuration Transfer |
|---|---|---|---|
| 1.20.5–1.21.1 | 766–767 | Strict error handling flag | `0x0B` |
| 1.21.2–26.1.2 | 768–775 | No extra fields | `0x0B` |
| 26.2 | 776 | Session UUID | `0x0B` |
| 26.3 | 777 | Session UUID | `0x0C` |
| 26.4–26.4.1 | 778–779 | Session UUID and connection options byte | `0x0C` with properties |

[Transfers arrived in 1.20.5](https://www.minecraft.net/en-us/article/minecraft-java-edition-1-20-5). Older clients, unknown protocols and joins beyond the [hold limits](../flags.md#connections-and-shutdown) (1,000 per replica by default) get the retry message.

### Java 26.4 addresses

[Mojang's 26.4 protocol changes](https://www.minecraft.net/en-us/article/minecraft-java-edition-26-4) let the handshake carry addresses such as `play.example.com?_id=room%2B1&event`. Gateway matches only `play.example.com`. With an SRV record, this is the resolved target. The origin property `_o` cannot send a player to another route.

A ready backend gets the entire original handshake. For a hold, Gateway sends zero connection options, leaving encryption and compression off until the client reconnects to the server. The Transfer carries the decoded properties, with a zero count for a plain address. In the example, `_id` is `room+1` and `event` is empty. The last occurrence of a repeated key wins. With a malformed property escape, the client gets the retry message before login completes.

### Checking a new Minecraft release

The [packet tests](../../minecraft/hold_test.go) check framed Login Success and Transfer bytes for each supported protocol against expected bytes that do not come from the profiles. Run them offline with `go test ./minecraft -run TestHoldPacketsByVersion -v`.

The `Test Minecraft` job in [Dev Release](../../.github/workflows/dev-release.yml) checks Mojang's latest stable release with the runner's Java 25 on pushes to `main` and weekly. Run Dev Release manually with `all_releases` for the full history. Pull requests use local fixtures.

To run the check yourself from the repository root, you need Go, curl, Python 3.9+ and Docker. The first command checks the latest release and the second every available report. To use an installed Java 25 instead of Docker, set `QUMINE_REPORT_JAVA` to the absolute path of its `java` executable.

```sh
hack/hold-packets.sh --latest
hack/hold-packets.sh
```

The script compares packet IDs with the compiled gateway and checks the field names, types and order in the handshake, Login Start, Login Success, Login Acknowledged and Transfer. An unknown protocol or changed layout fails the check. Official reports start with 1.21, so they do not cover 1.20.5–1.20.6.

Matching fields do not prove wire compatibility. Before enabling a new profile, review the packet codecs and verify the login, wait and transfer.

## Tested

- **Real client.** A vanilla 26.3 client with an offline account waited on a sleeping Folia server. It answered the keep-alive at 10 seconds, followed the Transfer and reached Folia's Encryption Request. The login then failed, as expected with an offline account, so authenticated play is untested. On a route that never became ready (`holdTimeout: 20s`), the client showed the route's message with § colors and the line break intact.
- **26.4 and 26.4.1 client codecs** decoded a sleeping status, Login Success, a keep-alive and a Transfer over loopback. A client using those codecs sent the transfer handshake to a fake backend. This check used no player account or running game server.
- **Client code.** The 26.3 client is not obfuscated. Its code shows that:
  - it follows a Transfer without a prompt or setting, in configuration and in play (`ClientCommonPacketListenerImpl.handleTransfer`);
  - its only timeout is the 30-second read timeout (`Connection`);
  - it accepts an offline Login Success without a warning;
  - it keeps its connect screen up while in configuration.
