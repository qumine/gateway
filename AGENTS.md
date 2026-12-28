# Working on QuMine Gateway

Gateway routes Minecraft players to ready Kubernetes Service endpoints by hostname. QuMine Operator is an optional client of its route API.

## Start with the behavior

Read the [quickstart](docs/quickstart.md) and the nearest tests. Check `git status --short` and keep unrelated edits intact. This checkout is its own Go module and must build from its root without a sibling repository or a parent Go workspace.

## Where to work

| Change | Start here | Important neighboring code |
|---|---|---|
| Listener or hostname selection | `routing/` (`build.go`, then `listeners.go`, `routes.go`, `backend.go`) | `api/gateway/v1alpha1/`, `status/` |
| Java login, hold or transfer | `dataplane/java.go`, `dataplane/hold.go`, `minecraft/` | `mctest/`, [hold notes](docs/maintainers/hold.md) |
| Bedrock signaling or UDP sessions | `dataplane/bedrock_signaling.go`, `dataplane/bedrock_relay.go`, `nethernet/` | `activity/`, `proxyproto/` |
| Simple Voice Chat | `dataplane/voice.go`, [voice notes](docs/maintainers/voice.md) | `routing/voice_test.go`, `hack/voice/` |
| Join counters or route acknowledgement | `activity/`, `replica/`, `status/` | `gateway.go`, `gateway_test.go` |
| Replica options, startup and shutdown | `options.go`, `gateway.go`, `http.go` | `gateway_test.go` |
| Routing diagnostics | `explain/` | `routing/`, `cmd/qumine-gateway/` |
| Pod flags and permissions | `cmd/gateway/flags.go`, `rbac.go` | `config/`, `charts/gateway/` |

## Code layout

- Each package is one domain, one level below the root. Avoid `internal/`, `pkg/`, `utils/` and layer names such as `service/`.
- Name a file after the one concern it holds. Split a file or function when it mixes concerns, not to reach a line count.
- Keep binaries in `cmd/` to flags, logging setup and dispatch. Replica logic belongs in the root package or a domain package.
- Use the standard library first: `testing` with table tests, `testing/synctest` for time, and small hand-written fakes. Define an interface where it is consumed, once something needs a second implementation.

## Invariants

- Keep the gateway independent of the operator's qumine.io API. The gateway reads routes and Service endpoints, writes route status and never scales a StatefulSet.
- A Java server-list ping must not wake a sleeping server. Test login, transfer, unknown host and backend loss separately. A Bedrock status request may wake a route with `wakeOnJoin` only under `OnDiscovery`. The default is `OnJoin`.
- Route changes apply to new connections and preserve existing sessions. Verify the chosen endpoint is still ready before forwarding a handshake.
- Keep the replica lease and route-generation acknowledgement in sync. If a route is acknowledged too early, an operator can stop a backend while another replica still sends it traffic.
- Bedrock signaling and media must reach the same replica. Keep the chart's one-replica restriction until a different design is tested.

## Local work and data

Use a fake server on loopback for connection tests. The default chart requests a public LoadBalancer, so use ClusterIP and a port forward for local experiments. Keep secrets out of diffs, logs and reports, and [report sensitive findings privately](SECURITY.md).

Regular development has no deployment step. Check the target before running a command that uses a live cluster, publishes an image or creates a Git tag. A version tag starts a read-only [release rehearsal](.github/workflows/release.yml). Publishing needs manual approval of the tagged commit.

## Verify the change

Run the smallest relevant test while iterating. Report a reproduction or other evidence for every fix. Before adding or requesting a permanent test, follow the [test selection guidance](CONTRIBUTING.md#which-tests-should-stay) and name the regression and the gap in existing checks. Temporary proof can stay out of the commit.

Protect the distinction between a status ping and a login, a connection surviving a reload, and the acknowledgement of a drained route. Isolate a deliberately stale replica in its own Gateway scope.

Start with the affected packages.

```sh
go test ./routing ./status ./activity ./replica
go test ./dataplane ./minecraft ./nethernet ./proxyproto
go test ./dataplane -run TestHoldTransfersOnceTheBackendIsReady -count=1
```

Use `mctest` for protocol fixtures. Keep forwarding independent of the hold profiles. For a new Java version, follow the [hold check](docs/maintainers/hold.md#checking-a-new-minecraft-release).

CI runs the full suite. To reproduce it locally use Go 1.27.5 or later, Make, Helm 3.8+, kubectl and [golangci-lint v2.16.0](https://github.com/golangci/golangci-lint/releases/tag/v2.16.0).

```sh
go mod tidy -diff
go mod verify
make lint verify vet gateway-build chart bundle
make test
```

A bare `go test ./...` skips envtest without `KUBEBUILDER_ASSETS`. Use `make test-compat ENVTEST_K8S_VERSION=1.35.x` to reproduce a compatibility run. Put new tests that need the Kubernetes API server in the root package, which shares one server and runs in `test-compat`. See [running checks](CONTRIBUTING.md#running-checks) for the versions CI covers.

Regenerate CRDs, DeepCopy methods and RBAC from their Go declarations with `make generate manifests`. Review generated changes and include them in the same pull request. `make verify` checks for drift.

## Release examples

Keep release numbers out of install commands. Without `--version`, Helm uses the latest stable OCI chart. Keep the default image tied to the chart's `appVersion` and preserve explicit overrides.

## Commits and pull requests

Use [Conventional Commits](CONTRIBUTING.md#commits-and-pull-request-titles) for every commit and the PR title, for example `fix(routing): preserve exact hostname matches`. Mark breaking changes with `!` and document the migration. Gateway is squash-only, so the PR title should describe the result on `main`.

Prefer small, focused commits that can be tested and reverted independently. Keep tests and generated outputs with the code they cover, and run the relevant checks for each commit.

Follow the [DCO sign-off instructions](CONTRIBUTING.md#dco-sign-off). Only add a contributor's `Signed-off-by` trailer with their explicit authorization for the contribution. Use `git commit -s` for sign-off or `git commit -sS` to also sign cryptographically. Check each commit's trailer against its author before opening the PR. A verified SSH signature alone does not satisfy the DCO check.

## Finish

Keep the [chart guide](docs/helm.md), [reference](docs/reference.md) and [Unreleased notes](CHANGELOG.md#unreleased) consistent with changed behavior. Check `git diff --check`. State the client protocol, route and backend readiness. For a routing change, include a case where another hostname or replica must keep working. Report checks that actually ran and anything still unverified.
