# Verify QuMine Gateway releases

The [latest stable release](https://github.com/qumine/gateway/releases/latest) includes a Linux image for amd64 and arm64, the Helm archive, [diagnostics CLI archives](#install-the-diagnostics-cli) and [two manifest bundles](manifests.md).

## Verify a release

You need a current GitHub CLI, shasum and an empty directory. Run both blocks in the same shell and stop at the first error. The first block resolves the latest stable tag once, because `ghcr.io/qumine/gateway:latest` can move between checks. It then verifies GitHub's [immutable release attestation](https://docs.github.com/en/code-security/concepts/supply-chain-security/immutable-releases), which covers the tag, commit and uploaded files.

```sh
repo=qumine/gateway
tag=$(gh release view -R "$repo" --json tagName --jq .tagName)
version=${tag#v}
gh release verify "$tag" -R "$repo"
gh release download "$tag" -R "$repo"
gh release verify-asset "$tag" checksums.txt -R "$repo"
shasum -a 256 -c checksums.txt
```

The second block verifies build provenance with [GitHub artifact attestations](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/use-artifact-attestations). Each artifact must come from the Gateway repository, its release workflow and that exact tag. Sign in to GHCR for the two `oci://` checks. If you know the commit, also pass `--source-digest` with its full SHA.

```sh
verify_gateway() {
  gh attestation verify "$1" -R "$repo" \
    --signer-workflow "$repo/.github/workflows/release.yml" \
    --source-ref "refs/tags/$tag"
}
(
  set -e
  verify_gateway checksums.txt
  verify_gateway digests.txt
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

If you pin by digest, verify the same `@sha256:…` reference you deploy. The image attestation covers the multi-platform index. The Helm archive and its registry manifest have different digests. Helm's `--verify` does not work for this chart, because it needs a PGP `.prov` file.

## Install the diagnostics CLI

The CLI runs [read-only hostname diagnostics](reference.md#explain-a-hostname). Pick the archive for your computer from the verified files: `qumine-gateway_VERSION_linux_ARCH.tar.gz` or `qumine-gateway_VERSION_darwin_ARCH.tar.gz`, with `amd64` for Intel or AMD and `arm64` for Apple silicon or ARM64.

This example installs it on Linux amd64. The `ln` line and the commands after it are optional and add the kubectl plugin. The underscore in the plugin filename becomes a hyphen in the command.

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

On Windows, extract `qumine-gateway_VERSION_windows_ARCH.zip` and put `qumine-gateway.exe` on `PATH`. For the plugin, copy it alongside as `kubectl-qumine_gateway.exe`. To use another kubeconfig, pass `--kubeconfig PATH` after the hostname.
