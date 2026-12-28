# Contributing to QuMine Gateway

Gateway routes Minecraft players to ready Kubernetes Service endpoints by hostname. QuMine Operator is an optional client of its route API.

## Choose a starting point

For help with setup or routing, [join the QuMine Discord](https://discord.gg/BaHJGws575) and start a post in **support** with the **Gateway** tag. Remove credentials and private addresses from logs before sharing them.

- [Report a bug](https://github.com/qumine/gateway/issues/new?template=bug.yml) with a minimal, reproducible example.
- [Suggest a feature](https://github.com/qumine/gateway/issues/new?template=feature.yml) by describing the task you want to accomplish.
- [Report a documentation problem](https://github.com/qumine/gateway/issues/new?template=documentation.yml) with the page, section and confusing step.
- [Report a security concern privately](SECURITY.md).

For API, storage format or deployment changes, consider opening an issue to discuss compatibility before coding. Small corrections can go straight into a pull request.

## Set up a checkout

Use Go 1.27.5 or later, Make, Helm 3.8+, kubectl and [golangci-lint v2.16.0](https://github.com/golangci/golangci-lint/releases/tag/v2.16.0). You also need Docker to build images.

```sh
git clone https://github.com/qumine/gateway.git
cd gateway
git switch -c my-change
go mod download
```

Run all commands in this guide from the repository root. For background, read the [implementation notes](docs/maintainers/architecture.md) and the notes on [holds](docs/maintainers/hold.md), [Bedrock](docs/maintainers/bedrock.md) and [voice](docs/maintainers/voice.md).

## Test your changes

### Which tests should stay?

Show how you verified the change. For a narrow fix, a reproduction command, a before-and-after observation or a temporary test can be enough. Keep a permanent test when it catches a realistic failure that existing checks miss and that you would fix promptly.

Keep regression tests for protocol compatibility, route selection, wake requests, replica handoff and established connections. Use packet fixtures for parser rules, loopback sockets for connection behavior and envtest for Kubernetes watches and status writes.

Extend an existing case at the simplest layer that exposes the failure. Before removing a test, check that its important outcomes are still covered. For asynchronous work, use a completion signal or a controlled clock.

### Running checks

Start with the affected packages, or with one focused test.

```sh
go test ./routing ./status ./activity ./replica
go test -race ./dataplane -run TestHoldTransfersOnceTheBackendIsReady
```

Use `mctest` for protocol fixtures. Keep forwarding independent of the hold profiles. For a new Java version, follow the [hold check](docs/maintainers/hold.md#checking-a-new-minecraft-release).

Format changed Go files with `gofmt` and run the checks relevant to your change. CI runs the full suite, which you can reproduce with these commands.

```sh
go mod tidy -diff
go mod verify
make lint verify vet gateway-build chart bundle
make test
```

`make test` downloads isolated API server and etcd binaries for Kubernetes 1.36. A bare `go test ./...` skips envtest without `KUBEBUILDER_ASSETS`. CI runs the full race suite on 1.36 and repeats the API server tests on 1.35 and 1.37. Use `make test-compat ENVTEST_K8S_VERSION=1.35.x` to reproduce a compatibility run. See [CI and merge queue](docs/ci.md) for the required checks.

`make chart` renders the chart for Kubernetes 1.35, the minimum version, and checks that Helm rejects 1.34. Use `--kube-version 1.35.0` for a manual offline render if your Helm client defaults to an older version.

Regenerate CRDs, DeepCopy methods and RBAC with `make generate manifests`. Review the generated changes and include them in the same pull request. `make verify` checks for drift.

## Local images

Build `qumine/gateway:dev` and load it into your local cluster.

```sh
make gateway-image
```

With kind, use `kind load docker-image qumine/gateway:dev`. With minikube, use `minikube image load qumine/gateway:dev`. Clusters that share your Docker image store can use the image directly.

If needed, install the [two Gateway API definitions](docs/quickstart.md#1-install-the-gateway). The default chart requests a public LoadBalancer, so this example uses ClusterIP. Then [add a route](docs/quickstart.md#2-route-your-first-connection) and join through a port forward.

```sh
helm upgrade --install edge charts/gateway \
  -n qumine-system --create-namespace \
  --set image.repository=qumine/gateway \
  --set image.tag=dev \
  --set service.type=ClusterIP
```

## Documentation

Edit user guides in `docs/`. The [site](site/README.md) is built from them. Keep the two READMEs as short entry points. To test a documentation change with Node.js 26, run `cd site && npm ci --ignore-scripts && npm run build`.

## Commits and pull request titles

Use [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/) for **every commit in a pull request** and for the **PR title**. Start with a lowercase type, an optional scope in parentheses and a short description of the change. For example, a PR titled `fix(gateway): preserve held joins during rollouts` might contain these two commits.

- `fix(helm): reserve shutdown time for pending wakes`
- `docs(helm): explain how to size the drain window`

Use `!` before the colon for a breaking change, such as `feat(api)!: remove the deprecated route field`. Explain the impact and migration in the PR.

Prefer small commits that each build, pass their relevant tests and can be reverted independently. Keep a fix with its regression test and generated files with their source change.

Gateway uses squash merges only. The PR title becomes the default commit subject on `main`, so describe the overall result and check the title again before merging, including on automated PRs.

### DCO sign-off

Read the [Developer Certificate of Origin](https://developercertificate.org/) (DCO). By signing off, you certify that you have the right to submit the contribution under the project's license. Sign off every commit you author, even though the PR is squash-merged.

```sh
git commit -s -m "docs(helm): explain how to size the drain window"
git log -1 --format=%B
```

The `Signed-off-by` trailer must match your commit author name and email. Both appear in the public history. Lowercase `-s` adds the trailer from your Git committer identity, uppercase `-S` creates a cryptographic signature, and `-sS` does both.

If you forgot the trailer on your latest commit, run `git commit --amend --no-edit --signoff` before pushing. If the commit is already public, follow the DCO check's guidance and coordinate before rewriting a shared branch. Never sign off for someone else.

## Open a pull request

Keep one behavior change per pull request. Link any related issue, explain the user-visible result and include your verification steps. State the client protocol, route and backend readiness. For a routing change, include a case where another hostname or replica must keep working.

Update the affected guides and [reference pages](docs/reference.md). Add a short entry under [Unreleased](CHANGELOG.md#unreleased) for user-facing changes. Keep private data out of examples.

Maintainers release with the [release runbook](docs/maintainers/publishing.md).
