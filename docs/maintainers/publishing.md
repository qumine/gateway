# Releasing QuMine Gateway

Pushing an SSH-signed tag of the form `vMAJOR.MINOR.PATCH` starts a rehearsal in the [release workflow](../../.github/workflows/release.yml). To publish, you run the workflow again by hand on that tag with the reviewed commit SHA. Publishing does not deploy to Kubernetes.

## Development images

[Dev Release](../../.github/workflows/dev-release.yml) updates `ghcr.io/qumine/gateway:main` on every push to `main` once its checks pass. A superseded run skips publication. The binary reports `main-<commit SHA>` with `--version`. Only the release workflow publishes the `latest` tag, Helm charts and release attestations.

## Release notes and version choice

GoReleaser builds the release notes from the [squash titles](../../CONTRIBUTING.md#commits-and-pull-request-titles) since the previous tag, so write them for users. It groups them into breaking changes, security, features, fixes, performance, documentation and maintenance. A breaking change needs the `!` in its title, as in `feat(routing)!: require explicit listener selection`. A footer alone does not show up. The release links to the tagged changelog for migration steps.

Choose the version during review. For a mixed release, use the largest applicable bump. Document upgrade steps in `CHANGELOG.md`.

| Change | 0.x | From 1.0 |
| --- | --- | --- |
| Breaking change | Minor | Major |
| Compatible feature | Minor | Minor |
| Compatible fix | Patch | Patch |

## Prepare a version

1. Pick an unused version. Set `version` and `appVersion` in [Chart.yaml](../../charts/gateway/Chart.yaml) to the same version without the leading `v`. Keep `appVersion` quoted.
2. Smoke-test the [quickstart](../quickstart.md) and [chart guide](../helm.md). Move the relevant [Unreleased](../../CHANGELOG.md#unreleased) entries under a dated version heading. Leave a new Unreleased section at the top.
3. Run the [contributor checks](../../CONTRIBUTING.md#test-your-changes). Review the chart in `bin/` and confirm that the default image matches the release.
4. Merge the changes into `main`. Check the commit and passing CI before creating a tag.

Check the MinecraftRoute schema against hand-written routes and current operator clients. Include instructions for applying the CRD before the controller, and keep the upstream Gateway API prerequisites separate from QuMine's own CRD.

To rehearse locally, run `make release-snapshot` in a clean checkout with Docker, Buildx, jq and shasum. It rebuilds the ignored `dist/` directory, checks both image platforms and the native diagnostics CLI, and verifies checksums for all six CLI archives, the chart and both manifests. It publishes nothing.

To rehearse in GitHub Actions before tagging, run `gh workflow run release.yml --ref main` without an approval input. This also checks the Gateway and diagnostics CLI binaries against the Go advisory database with a pinned govulncheck. A failed check blocks publication. Resolve reported advisories and repeat the rehearsal, or retry later if the advisory service is down.

## Trusted signers

Repository admins maintain the Actions **variable** `RELEASE_SIGNERS`. It holds one OpenSSH allowed-signers entry per line, for example `maintainer namespaces="git" ssh-ed25519 PUBLIC_KEY_BASE64`. Confirm the key's fingerprint independently before adding it. Private keys stay in the maintainer's local SSH signer. Register the public key as a [GitHub signing key](https://docs.github.com/en/authentication/managing-commit-signature-verification/about-commit-signature-verification) for the Verified badge.

To rotate a key, add the new public key, verify a signed tag with it in a disposable repository and then remove the old key. Remove a compromised key immediately. An empty list blocks tagged runs. `bash hack/check-release-test.sh` tests the accept and reject cases offline.

## Publish

In the reviewed checkout, set up Git for SSH signing with your local signing agent. These commands create a signed tag, verify it against the repository's allowlist and push only that tag, which starts read-only checks and a rehearsal.

```sh
(
  set -eu
  version=$(awk '$1 == "version:" {print $2}' charts/gateway/Chart.yaml)
  signers=$(mktemp)
  trap 'rm -f "$signers"' EXIT
  gh variable get RELEASE_SIGNERS -R qumine/gateway > "$signers"
  git -c gpg.format=ssh tag -s "v$version" -m "QuMine Gateway $version"
  git -c gpg.ssh.allowedSignersFile="$signers" verify-tag "v$version"
  git push origin "refs/tags/v$version"
)
```

After the rehearsal passes, compare the full commit SHA of the reviewed checkout with the passing run. When you are ready to publish, approve by dispatching **Release** on the tag from that same checkout.

```sh
version=$(awk '$1 == "version:" {print $2}' charts/gateway/Chart.yaml)
gh workflow run release.yml --ref "v$version" -f approved_commit="$(git rev-parse HEAD)"
```

Anyone with write access can approve, without a second person, and the Actions run records who did. CI and the rehearsal run again. The workflow checks that the tag and checkout match the approved commit, that the commit is on `main` and that the tag matches both chart versions. Only the publishing job requests write access to repository contents and packages. GitHub Actions needs permission to publish both GHCR packages. If those names already exist, check the repository link and package access.

Wait for one publication to finish before approving another. Publishing jobs share a concurrency group, and GitHub may replace an older pending job with a newer one.

The publish job attests the uploaded files, the image index and the Helm OCI manifest through GitHub OIDC. The release stays in draft until all attestations succeed and the chart pulled back from GHCR matches both the pushed manifest digest and the local archive. Published releases are immutable, so a correction needs a new version.

## Verify delivery

Inspect the latest stable release with an account that has the intended pull access. The workflow moves the image's `latest` tag only if the new chart is the highest stable version.

```sh
docker buildx imagetools inspect ghcr.io/qumine/gateway:latest
helm show chart oci://ghcr.io/qumine/charts/qumine-gateway
```

Confirm both image platforms and the [registry access instructions](../helm.md#registry-access). Follow the [public verification steps](../releases.md#verify-a-release) to check the assets, checksums and provenance. Then test the published chart in a disposable cluster.

### Resume an interrupted publication

Inspect the draft and GHCR first. If the chart upload or final promotion failed, dispatch **Release** again on the same signed tag with the same approved commit. CI and the rehearsal repeat. Publication then continues from the original draft and skips packaging, GoReleaser and new file and image attestations.

The workflow accepts the draft only if:

- It contains exactly six CLI archives, the chart, both manifests, `checksums.txt` and `digests.txt`, which records the image index for the version and short commit tags.
- GitHub's asset digests, the checksum list and the build provenance of every file and the image index match the release workflow, tag and commit.
- Both image tags still serve that index with Linux amd64 and arm64.

Without a draft, it builds only when GHCR confirms both tags are unused. It checks GHCR before each chart push, including after a failed one, and accepts an existing chart only when the layer and downloaded archive match the draft. Before promotion, it rechecks the chart manifest digest, both image tags, the signed tag object and the draft and asset IDs.

Stop on incomplete uploads, missing provenance, changed tags or conflicting content, and inspect the failed run and package permissions. If the original evidence cannot be verified, leave existing tags and digests intact and prepare a new version. Test recovery offline with `python3 hack/release-draft-test.py` and `bash hack/release-registry-test.sh`.

## Discord announcements

After the approved publication succeeds, the **Announce** job posts the first three changelog bullets and a link to all notes. Rehearsals and drafts never announce a release.

Set the repository Actions secret `DISCORD_RELEASE_WEBHOOK` to the channel's Discord webhook URL without a query string or a `/github` suffix. To mention an opt-in role, set the Actions variable `DISCORD_RELEASES_ROLE_ID` to its numeric ID. No other role can be mentioned, and Discord permissions still apply.

To test the webhook, run **Release** from **Actions** on `main` with `test_announcement`. This skips every other job, sends a silent card labeled as a test without mentioning the role, and creates no tag or release. Check the delivery step for confirmation.

A failed announcement does not invalidate a published release. Check Discord before retrying to avoid duplicates.
