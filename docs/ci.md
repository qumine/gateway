# Gateway CI and merge queue

Three workflows cover every change:

| Workflow | Runs for | Jobs |
| --- | --- | --- |
| [Pull Request](../.github/workflows/pull-request.yml) | Pull requests and merge groups | `Lint`, `Test`, `Build`, `Docs` |
| [Dev Release](../.github/workflows/dev-release.yml) | Pushes to `main`, weekly and manual runs | `Checks`, `Publish`, `Publish Docs`, `Test Minecraft` |
| [Release](../.github/workflows/release.yml) | Version tags and their manual approval | `Checks`, `Rehearse`, `Publish`, `Announce` |

`Checks` repeats the four pull request jobs before anything is published.

## Required checks

Pull requests and merge groups run the same four checks with read-only tokens. To reproduce a failure locally, see [Running checks](../CONTRIBUTING.md#running-checks).

| Check | Coverage |
| --- | --- |
| `Lint` | Action pins, workflow lint, Go lint, tidy, generated files and vet |
| `Test` | Full race suite with Kubernetes 1.36 plus the API server tests on 1.35 and 1.37 |
| `Build` | Gateway build, chart, install bundle, release configuration and release scripts |
| `Docs` | Documentation site and its links |

`Test Minecraft` checks upstream reports on pushes to `main`, weekly and on manual request. It downloads Mojang artifacts, so it stays out of pull requests and does not hold back the development image. For a failing compatibility check, see the [protocol checks](maintainers/hold.md#checking-a-new-minecraft-release).

## How the merge queue works

The queue tests your changes against the latest `main` and any changes ahead of yours. If a queued check fails after your PR passed, open the failing workflow run and check the merge group commit. It can include changes that were absent from your PR build.

Gateway squash-merges each PR, so the [PR title](../CONTRIBUTING.md#commits-and-pull-request-titles) becomes the commit title on `main`. Each commit on your branch still needs a [DCO sign-off](../CONTRIBUTING.md#dco-sign-off).

## Builds on main

Dev Release runs the checks again on `main`, which fills the caches that later pull requests restore. It then publishes the development image and [the site](../site/README.md#publish). Pushes take turns, and a newer push replaces one that is still waiting.
