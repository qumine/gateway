# Gateway CI and merge queue

Pull requests and merge groups run the same two required CI checks with read-only tokens. To reproduce a failure locally, see [Running checks](../CONTRIBUTING.md#running-checks).

| Check | Coverage |
| --- | --- |
| `quality / Quality and integrity` | Action pins, clean module verification, workflow lint, Go lint, tidy, generated files, vet, build, chart, bundle and release configuration |
| `Kubernetes race tests` | Full race suite with Kubernetes 1.36 plus the API server tests on 1.35 and 1.37 |

The tests share one runner. With a cold or partial cache, the full suite compiles common dependencies first. With an exact cache hit, all three suites start together. Each uses its own API server and etcd. A failed suite fails the job. Quality and race builds have separate Go caches. Integrity checks use a clean module directory before the quality cache is restored.

[Minecraft compatibility](../.github/workflows/minecraft.yml) checks upstream reports on relevant main pushes, weekly and on manual request. It downloads Mojang artifacts and stays outside the required checks. [Release rehearsals](releases.md) also run CI and check both packaged binaries.

The [documentation workflow](../.github/workflows/pages.yml) builds the site and checks links when a pull request changes a documentation source. It [publishes the site](../site/README.md#publish) from `main` independently of Gateway releases.

## How the merge queue works

The queue tests your changes against the latest `main` and any changes ahead of yours. If a queued check fails after your PR passed, open the failing workflow run and check the merge group commit. It can include changes that were absent from your PR build.

Gateway squash-merges each PR, so the [PR title](../CONTRIBUTING.md#commits-and-pull-request-titles) becomes the commit title on `main`. Each commit on your branch still needs a [DCO sign-off](../CONTRIBUTING.md#dco-sign-off).

## Builds on main

When `GATEWAY_MERGE_QUEUE` is `true` and `main` is protected, CI skips the duplicate push checks. Changes to dependencies, the toolchain or build configuration still trigger a [cache refresh](../.github/workflows/refresh.yml) so subsequent PRs can reuse the build outputs. Otherwise, CI runs on every push to `main`.
