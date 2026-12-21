# Verify QuMine Gateway releases

The [latest stable release](https://github.com/qumine/gateway/releases/latest) provides a Linux image for amd64 and arm64, the Helm archive and [two manifest bundles](manifests.md). Releases through v0.3.1 lack [diagnostics CLI archives](#install-the-diagnostics-cli). The checks below verify every CLI archive listed in the release checksums when available. For installation, follow the [Helm guide](helm.md). For compatibility and migration steps, read the [changelog](../CHANGELOG.md).

## Verify a release

Use a current GitHub CLI, shasum and an empty directory. Run both blocks in the same shell and stop at the first error. Resolve the latest stable tag once, then verify that exact release. The image alias `ghcr.io/qumine/gateway:latest` can move between checks. GitHub's [immutable release attestation](https://docs.github.com/en/code-security/concepts/supply-chain-security/immutable-releases) covers the tag, commit and uploaded release files.

```sh
repo=qumine/gateway
tag=$(gh release view -R "$repo" --json tagName --jq .tagName)
version=${tag#v}
gh release verify "$tag" -R "$repo"
gh release download "$tag" -R "$repo"
gh release verify-asset "$tag" checksums.txt -R "$repo"
shasum -a 256 -c checksums.txt
```

Verify build provenance separately with [GitHub artifact attestations](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/use-artifact-attestations). Sign in to GHCR for OCI verification. These checks require the Gateway repository, its release workflow and the exact tag. For a known commit, also pass `--source-digest` with its full SHA.

```sh
verify_gateway() {
  gh attestation verify "$1" -R "$repo" \
    --signer-workflow "$repo/.github/workflows/release.yml" \
    --source-ref "refs/tags/$tag"
}
(
  set -e
  verify_gateway checksums.txt
  if [ -f digests.txt ]; then verify_gateway digests.txt; fi
  while read -r digest archive; do
    case "$archive" in
      qumine-gateway_*.tar.gz|qumine-gateway_*.zip) verify_gateway "$archive" ;;
    esac
  done < checksums.txt
  verify_gateway qumine-crds.yaml
  verify_gateway qumine-install.yaml
  verify_gateway "qumine-gateway-$version.tgz"
  verify_gateway "oci://ghcr.io/qumine/gateway:$version"
  verify_gateway "oci://ghcr.io/qumine/charts/qumine-gateway:$version"
)
```

For deployments pinned by digest, verify the same `@sha256:…` reference you intend to deploy. The image attestation covers the multi-platform index. The Helm archive and the registry manifest have distinct digests. Use GitHub CLI for this chart's provenance. Helm's `--verify` requires a separate PGP `.prov` file.

## Install the diagnostics CLI

If your release has no CLI archives, use `gateway explain HOST` in the v0.3.1 image or `go run ./cmd/qumine-gateway explain HOST` from a checkout containing the CLI.

Otherwise, choose the archive matching your computer from the verified files above. Linux and macOS use `qumine-gateway_VERSION_linux_ARCH.tar.gz` and `qumine-gateway_VERSION_darwin_ARCH.tar.gz`. Use `amd64` for Intel or AMD and `arm64` for Apple silicon or ARM64. The CLI only runs [read-only hostname diagnostics](reference.md#explain-a-hostname).

For example, on Linux amd64, install the executable and optionally link it as a kubectl plugin. Use a directory on your `PATH`. The underscore in the plugin filename maps to a hyphen in the command.

```sh
tar -xzf "qumine-gateway_${version}_linux_amd64.tar.gz" qumine-gateway
mkdir -p "$HOME/.local/bin"
install -m 755 qumine-gateway "$HOME/.local/bin/qumine-gateway"
export PATH="$HOME/.local/bin:$PATH"
qumine-gateway --version
ln -s qumine-gateway "$HOME/.local/bin/kubectl-qumine_gateway"
kubectl plugin list
kubectl qumine-gateway explain localhost --gateway qumine-system/minecraft --bedrock-enabled=false
```

On Windows extract `qumine-gateway_VERSION_windows_ARCH.zip` and put `qumine-gateway.exe` on `PATH`. For plugin use, copy it alongside as `kubectl-qumine_gateway.exe`. Pass `--kubeconfig PATH` after the hostname to select another configuration.

## Development images

Use the matching chart and versioned image for a reproducible deployment. The [development image](helm.md#choosing-a-release) follows main and has a separate build process.

<a id="release-notes-and-version-choice"></a>
<a id="prepare-a-version"></a>
<a id="trusted-signers"></a>
<a id="publish"></a>
<a id="verify-delivery"></a>
<a id="discord-announcements"></a>

Maintainers can find [publication and delivery procedures](maintainers/publishing.md) in the repository.
