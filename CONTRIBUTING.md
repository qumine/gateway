# Contributing to QuMine Gateway

Route Minecraft players to ready Kubernetes Service endpoints by hostname. Administrators can write MinecraftRoute objects by hand. QuMine Operator is an optional client of the route API.

## Choose a starting point

For help with setup or routing, [join the QuMine Discord](https://discord.gg/BaHJGws575) and start a post in **support** with the **Gateway** tag. Remove credentials and private addresses from logs before sharing them.

- [Report a bug](https://github.com/qumine/gateway/issues/new?template=bug.yml) with a minimal, reproducible example.
- [Suggest a feature](https://github.com/qumine/gateway/issues/new?template=feature.yml) by describing the task you want to accomplish.
- [Report a documentation problem](https://github.com/qumine/gateway/issues/new?template=documentation.yml) with the page, section and confusing step.
- [Report a security concern privately](SECURITY.md).

For API, storage format or deployment changes, an issue is a good place to discuss compatibility before coding. Small corrections can go straight into a pull request.

## Set up a checkout

Use Go 1.27.5 or later, Make, Helm 3.8+, kubectl and [golangci-lint v2.16.0](https://github.com/golangci/golangci-lint/releases/tag/v2.16.0). Docker is required for image builds. Run the commands from the repository root.

```sh
git clone https://github.com/qumine/gateway.git
cd gateway
git switch -c my-change
go mod download
```

The [routing reference](docs/routes.md) explains conflicts and attachment. The [hold guide](docs/hold.md) covers the Java transfer flow. The [Bedrock guide](docs/bedrock.md) explains signaling and media routing. The [voice notes](docs/maintainers/voice.md) cover the separate UDP listener and its optional cross-repository tests.

## Test your changes

### Which tests should stay?

Show how you verified the change. A reproduction command, a before-and-after observation or a temporary test can be enough for a narrow fix. Keep a permanent case when it catches a realistic failure the existing checks miss and the impact would justify fixing it promptly.

Keep regressions for protocol compatibility, route selection, wake requests, replica handoff and established connections. Use a packet fixture for a parser rule. Use loopback sockets for connection behavior and envtest for the effects of Kubernetes watches and status writes.

Extend an existing case at the simplest layer that exposes the failure. Before removing a test, identify where each important outcome is still checked. Use a completion signal or a controlled clock for asynchronous work.

### Running checks

To check one behavior quickly, run a focused test.

```sh
go test -race ./dataplane -run TestHoldTransfersOnceTheBackendIsReady
```

For hostname routing and activity changes, start with these packages.

```sh
go test ./routing ./status ./activity ./replica
```

Use `mctest` for protocol fixtures. Keep forwarding independent of the hold profiles. For a new Java version, run `hack/hold-packets.sh --latest` and verify the [hold exchange](docs/maintainers/hold.md#checking-a-new-minecraft-release) against the release codecs. Omit `--latest` to compare every available report. These checks download Mojang artifacts and require Docker, curl and Python 3.9+.

Format changed Go files with `gofmt` and run the checks relevant to your change. CI runs the full suite. To reproduce all the local checks, use the commands below.

```sh
go mod tidy -diff
go mod verify
make lint verify vet gateway-build chart bundle
make test
```

`make test` downloads isolated API server and etcd binaries for Kubernetes 1.36. A bare `go test ./...` skips envtest without `KUBEBUILDER_ASSETS`. CI runs the full race suite on 1.36 and repeats the API server tests on 1.35 and 1.37. Use `make test-compat ENVTEST_K8S_VERSION=1.35.x` to reproduce a compatibility run. See [CI and merge queue](docs/ci.md) for the required checks and how queued changes are tested.

`make chart` renders the chart for Kubernetes 1.35, the minimum version, and checks that Helm rejects 1.34. Use `--kube-version 1.35.0` for a manual offline render if your Helm client defaults to an older version.

Regenerate CRDs, DeepCopy methods and RBAC from their Go declarations with `make generate manifests`. Review generated changes and include them in the same pull request. `make verify` checks for drift.

## Local images

Use a fake server on loopback for connection tests. The default chart requests a public LoadBalancer. For a local experiment use ClusterIP and a port forward.

```sh
make gateway-image
```

The build creates `qumine/gateway:dev`. With kind, use `kind load docker-image qumine/gateway:dev`. With minikube, use `minikube image load qumine/gateway:dev`. Clusters that share your Docker image store can use the image directly.

If needed, install the [two Gateway API definitions](docs/quickstart.md#1-install-the-gateway). This example keeps the listener internal. Continue with [the route](docs/quickstart.md#2-route-your-first-connection).

```sh
helm upgrade --install edge charts/gateway \
  -n qumine-system --create-namespace \
  --set image.repository=qumine/gateway \
  --set image.tag=dev \
  --set service.type=ClusterIP
```

## Documentation

Edit user guides in `docs/`, including the [quickstart](docs/quickstart.md) and [Helm guide](docs/helm.md). The [GitHub Pages build](site/README.md) reads them directly. Keep the two READMEs as entry points to the guides. To test a documentation change with Node.js 26, run `cd site && npm ci --ignore-scripts && npm run build`.

## Commits and pull request titles

Use [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/) for **every commit in a pull request** and for the **PR title**. Start with a lowercase type, an optional scope in parentheses and a short description of the change. For example, a PR titled `fix(gateway): preserve held joins during rollouts` might contain the following two commits.

- `fix(helm): reserve shutdown time for pending wakes`
- `docs(helm): explain how to size the drain window`

Use `!` before the colon for a breaking change, such as `feat(api)!: remove the deprecated route field`. Explain the impact and migration in the PR.

Prefer small commits that each build, pass their relevant tests and can be reverted independently. Keep a fix with its regression test and include generated files with their source change. Split unrelated work into separate PRs.

Gateway uses squash merges only. The PR title becomes the default commit subject on `main`, so describe the overall result. Check the title again before merging, including on automated PRs.

### DCO sign-off

Read the [Developer Certificate of Origin](https://developercertificate.org/) (DCO). By signing off, you certify that you have the right to submit the contribution under the project's license. Sign off each commit you author, even when the PR will be squash-merged.

```sh
git commit -s -m "docs(helm): explain how to size the drain window"
git log -1 --format=%B
```

Check that the `Signed-off-by` trailer matches your commit author name and email. Both appear in the public history. Lowercase `-s` adds the trailer using your Git committer identity. Uppercase `-S` creates a cryptographic signature. Use `git commit -sS` for both.

If you forgot the trailer on your own latest commit, use `git commit --amend --no-edit --signoff` before pushing. If the commit is already public, follow the DCO check's guidance and coordinate with collaborators before rewriting a shared branch. Never sign off for someone else.

## Open a pull request

Keep one behavior change per pull request. Link any related issue, explain the user-visible result and include your verification steps. State the client protocol, route and backend readiness. For a routing change, include a case where another hostname or replica must keep working.

Update [the reference](docs/reference.md) and [chart guide](docs/helm.md) when applicable. Add a short entry under [Unreleased](CHANGELOG.md#unreleased) for user-facing changes. Keep examples free of private data.

CI runs race-enabled tests, formatting and packaging checks, dependency integrity checks and component-specific safeguards. Dependabot proposes dependency updates separately. See [implementation notes](docs/maintainers/architecture.md), [Bedrock QA](docs/maintainers/bedrock.md), [CI administration](docs/maintainers/ci.md) and the [release runbook](docs/maintainers/publishing.md) for repository procedures.
