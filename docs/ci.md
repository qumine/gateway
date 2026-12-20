# Gateway CI and merge queue

Pull requests and merge groups run the same two checks with read-only tokens. Keep both required checks free of path filters. For a local rerun see [contributor checks](../CONTRIBUTING.md#running-checks).

| Check | Coverage |
| --- | --- |
| `quality / Quality and integrity` | Action pins, clean module verification, workflow lint, Go lint, tidy, generated files, vet, build, chart, bundle and release configuration |
| `Kubernetes race tests` | Full race suite with Kubernetes 1.36 plus the API server tests on 1.35 and 1.37 |

The tests share one runner. With a cold or partial cache, the full suite compiles common dependencies first. With an exact cache hit, all three suites start together. Each uses its own API server and etcd. A failed suite fails the job. Quality and race builds have separate Go caches. Integrity checks use a clean module directory before the quality cache is restored.

[Minecraft compatibility](../.github/workflows/minecraft.yml) checks upstream reports on relevant main pushes, weekly and on manual request. It downloads Mojang artifacts and stays outside the required checks. [Release rehearsals](releases.md) also run CI and check both packaged binaries.

The [documentation workflow](../.github/workflows/pages.yml) builds the site on changes to its inputs and checks the generated links. Keep this path-filtered job optional in the merge queue. Publication runs only from public `qumine/gateway` on `main` with [Pages enabled](../site/README.md#publish).

## Enable the queue after publication

1. Keep the `GATEWAY_MERGE_QUEUE` repository variable unset while direct pushes to main are possible. By default, every main push runs full CI. Confirm the [repository supports a merge queue](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-a-merge-queue).
2. Keep Actions defaults read-only, automatic PR approval disabled and full commit SHA pinning enabled. Require approval for all outside contributors' fork workflows once public. Check that a fork PR gets no secrets or write token. Complete the [private reporting checklist](releases.md#when-the-repository-goes-public).
3. Run a sample PR. Select the two checks above from the actual GitHub Actions results as required checks for main. Require pull requests and the merge queue, block force pushes and deletion, and avoid direct-push bypasses. Leave the separate up-to-date branch requirement off because the queue tests the combined commit. Restrict changes to version tags to release maintainers.
4. Choose **Squash** as the queue merge method to match the repository's [PR title conventions](../CONTRIBUTING.md#commits-and-pull-request-titles). Start with one concurrent queue build and allow a single PR to merge without waiting for a batch. Require all entries to pass. Set the queue timeout above the 30-minute job limit. Increase concurrency only if queue wait time justifies it.
5. Verify a failing group cannot merge, a passing group merges and direct pushes are blocked. Confirm that both checks ran on the merge group SHA. Then set the Actions repository variable `GATEWAY_MERGE_QUEUE` to `true`. It suppresses post-merge work only on protected main. GitHub's protection flag alone cannot certify queue enforcement.

On a normal queued merge the main push now skips both jobs. [Cache refresh](../.github/workflows/refresh.yml) runs them once on main for dependency, toolchain or build configuration changes so the [default-branch caches](https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching) stay useful to PRs. Run `gh workflow run ci.yml --ref main` to refresh manually. Compare elapsed time and summed runner seconds separately on warm and cold runs.

**Rollback** — Unset the variable before disabling the queue or permitting direct pushes. Run CI manually on main and verify both checks.
