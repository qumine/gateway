# Releasing QuMine Gateway

The [release workflow](../.github/workflows/release.yml) rehearses stable tags of the form `vMAJOR.MINOR.PATCH`. Publication requires a separate manual run on the tag with the reviewed commit SHA. Publishing changes package contents and does not deploy to Kubernetes.

## When the repository goes public

Enable [GitHub private vulnerability reporting](https://docs.github.com/en/code-security/security-advisories/working-with-repository-security-advisories/configuring-private-vulnerability-reporting-for-a-repository) and confirm a non-maintainer can open the [report form](https://github.com/qumine/gateway/security/advisories/new) before announcing the repository. Do not submit a test report. Check maintainer notifications and review who can create or modify release tags and dispatch workflows. Follow the [merge queue rollout](ci.md#enable-the-queue-after-publication) before suppressing post-merge CI.

## Prepare a version

1. Pick an unused version. Set `version` and `appVersion` in [Chart.yaml](../charts/gateway/Chart.yaml) to the same version without the leading `v`. Keep `appVersion` quoted.
2. Smoke-test the [quickstart](../README.md#quickstart) and [chart guide](../charts/gateway/README.md). Move the relevant [Unreleased](../CHANGELOG.md#unreleased) entries under a dated version heading. Leave a new Unreleased section at the top.
3. Run the [contributor checks](../CONTRIBUTING.md#test-your-changes). Review the chart in `bin/` and confirm that the default image matches the release.
4. Merge the changes into `main`. Check the commit and passing CI before creating a tag.

Check the MinecraftRoute schema against both hand-written routes and current operator clients. Include instructions for applying the CRD before the controller. Keep the upstream Gateway API prerequisites separate from QuMine's own CRD.

Use `make release-snapshot` with Docker, Buildx, jq and shasum in a clean checkout. This rebuilds the ignored `dist/` directory, checks both local image platforms and verifies checksums for the chart and both manifests. It does not publish anything.

To rehearse in GitHub Actions before tagging, run `gh workflow run release.yml --ref main` without an approval input. The rehearsal also checks the Linux amd64 and arm64 binaries against the Go advisory database using pinned govulncheck. The release maintainer must resolve reported advisories and repeat the rehearsal. If the advisory service is unavailable, retry when it recovers. A failed check blocks publication.

## Publish

From the reviewed checkout, push only the version tag. This starts read-only checks and a rehearsal. Release signing and signer verification are disabled.

```sh
version=$(awk '$1 == "version:" {print $2}' charts/gateway/Chart.yaml)
git tag --no-sign -a "v$version" -m "QuMine Gateway $version"
git push origin "refs/tags/v$version"
```

After the tag rehearsal passes, a release maintainer approves publication by dispatching **Release** on that tag. Compare the full commit SHA from the reviewed checkout with the passing run. From that same checkout, run the following command only when ready to publish.

```sh
gh workflow run release.yml --ref "v$version" -f approved_commit="$(git rev-parse HEAD)"
```

The Actions run records who dispatched it. This is a manual approval by someone with write access. It does not require a second person. CI and the rehearsal run again. The workflow checks that the tag and checkout match the approved commit, verifies ancestry on `main` and compares the tag with both chart versions. Only the publishing job requests write access to repository contents and packages. GitHub Actions needs permission to publish both GHCR packages. Check the repository link and package access if those names already exist.

Publishing jobs share one concurrency group so two releases cannot update the stable channel simultaneously. Wait for the current publication to finish before approving another. GitHub may replace an older pending job with a newer one.

The release workflow uses GoReleaser to build Linux images for amd64 and arm64. It attaches the chart, `qumine-crds.yaml`, `qumine-install.yaml` and `checksums.txt` to the GitHub release. The release stays in draft until the workflow pushes the Helm package to GitHub Container Registry, pulls it back and verifies that the downloaded archive matches the original byte for byte.

## Verify delivery

Use an account with the intended pull access to inspect the latest stable release. The `latest` alias follows the stable image. The workflow moves this alias only if the new chart is the highest stable version. Chart installations use the corresponding versioned tag.

```sh
docker buildx imagetools inspect ghcr.io/qumine/gateway:latest
helm show chart oci://ghcr.io/qumine/charts/qumine-gateway
```

Download the [release assets](https://github.com/qumine/gateway/releases/latest) to an empty directory and check the SHA-256 sums with `shasum -a 256 -c checksums.txt`. Confirm both image platforms and the [registry access instructions](../charts/gateway/README.md#registry-access). Test an installation in a disposable cluster before announcing availability.

If a step failed after publishing an artifact, inspect the registry and release first. Reuse an already built chart when retrying its upload. For a change to the released contents, use a new version and leave previous tags and digests intact.
