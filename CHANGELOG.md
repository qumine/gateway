# QuMine Gateway changelog

Changes are grouped by release, newest first. Upgrade notes call out steps for existing installations.

## Unreleased

- Linux images now use Chainguard Static and its CA bundle. They still run as `65532:65532`. Custom deployments should use absolute paths for mounted files because the working directory is now `/`. If your kubeconfig relies on system trust, check that the new bundle trusts your API server or specify the cluster CA explicitly.
- The README and Helm chart use the new rendered portal logo. A compact version appears in the documentation header and browser tab.
- Stable releases now send a short summary to the QuMine Discord releases channel.
- GitHub release notes group changes by impact, put breaking changes first and link to upgrade guidance and the full comparison.

- Switch between two example hostnames on the [homepage](https://gateway.qumine.io/) to see which Kubernetes Service receives each connection.
- Find the quickstart and Helm guide through the [documentation](https://gateway.qumine.io/docs/). Both READMEs link to the same guides that GitHub Pages publishes from `docs/`.

## 0.1.0 — 2026-12-20

### Shared voice

- Serve Simple Voice Chat on an optional shared UDP listener. Replicas learn registrations from ready agents, with bounded flows and separate diagnostics. See [voice setup](docs/voice.md).

### Added

- Scrape bounded Bedrock join results, voice subscription failures, wake triggers, serving state, listener bind failures and Java hold durations. See [monitoring and log settings](docs/monitoring.md).

- Route Java connections by handshake hostname and route Bedrock by signaling hostname to a native server or Geyser Standalone. Support optional HTTPS and opaque join IDs. The default wake policy now wakes only on join. Set `bedrock.wakePolicy=OnDiscovery` to retain wake on list refresh.
- Hold Java Edition players through startup on protocols 766–779 (1.20.5 through 26.4.1). Starting with 26.4, Gateway preserves connection properties such as `_id` across transfers.
- Forward compatible Java handshakes regardless of protocol number. Clients without a hold profile can still request a wake and receive the reconnect message.
- Install the gateway separately with Helm. The chart owns the MinecraftRoute CRD and defaults to Java on port 25565.

### Fixed

- Use Go 1.27.5 for release builds and update `golang.org/x/net` to v0.65.0 to address published advisories.
- Bedrock joins using `Expect: 100-continue` now receive the backend’s final answer or rejection. Canceling a signaling request closes the backend connection without requesting a wake.
- Listener conflicts report the occupied port without incorrectly labeling voice traffic as TCP.

### Operational notes

- [Shared-cluster installs](docs/helm.md#public-access) can restrict route attachment and [monitoring access](docs/monitoring.md#shared-cluster-access). Status permissions now use patch only. Update RBAC with the deployment.
- Readiness now fails after one unsuccessful check. Helm budgets termination grace for `preStopSeconds` and the session drain. Set `--shutdown-timeout` overrides in whole hours, minutes or seconds.
- Metrics are served during cache synchronization. Known counters start at zero. Legacy pings that received no reply and failed voice reply writes no longer count as successful responses.
- The binary uses the standard Go and process collectors. Check dashboards that depended on extended runtime metrics. The chart rejects TCP game ports that overlap metrics or probes.
- The Helm chart now requires Kubernetes 1.35 or later. Upgrade older clusters before installing or upgrading the chart.
- For Java 26.4 and 26.4.1 SRV records, route the resolved hostname. Gateway forwards the original address to a ready backend and keeps connection properties out of hostname logs.
- Install GatewayClass and Gateway before installing the chart. Bedrock currently requires a single gateway replica and an advertised IP. [Installation guide](docs/helm.md)

### Distribution

- Try the latest development build with `ghcr.io/qumine/gateway:main`. Use the chart default for a versioned release.

- Select versioned `ghcr.io/qumine/gateway` images by default. The Helm chart accepts explicit image overrides and pull Secrets. Quickstarts follow the latest stable chart.
- Release tags require a trusted SSH signature, a packaging rehearsal and Go advisory checks. [Publication](docs/releases.md#publish) requires explicit approval of the tagged commit. The `latest` alias tracks the newest stable release.
- [Verify release assets and OCI digests](docs/releases.md#verify-a-release) with GitHub CLI. Releases are immutable after publication.
