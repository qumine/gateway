# Gateway CI and merge queue

| Workflow | Runs for | Jobs |
| --- | --- | --- |
| [Pull Request](../.github/workflows/pull-request.yml) | Pull requests and merge groups | `Lint`, `Test`, `Build`, `Docs` |
| [Dev Release](../.github/workflows/dev-release.yml) | Pushes to `main`, weekly and manual runs | `Checks`, `Publish`, `Publish Docs`, `Test Minecraft` |
| [Release](../.github/workflows/release.yml) | Version tags and their manual approval | `Checks`, `Rehearse`, `Publish`, `Announce` |

`Checks` repeats the four pull request jobs before anything is published. All four are required on pull requests and in the merge queue, and run with read-only tokens.

## Required checks

| Check | Coverage |
| --- | --- |
| `Lint` | Action pins, workflow lint, Go lint, tidy, generated files and vet |
| `Test` | Full race suite with Kubernetes 1.36 plus the API server tests on 1.35 and 1.37 |
| `Build` | Gateway build, chart, install bundle, release configuration and release scripts |
| `Docs` | Documentation site and its links |

To reproduce a failure locally, see [Running checks](../CONTRIBUTING.md#running-checks).

`Test Minecraft` compares Gateway's packet formats with Mojang's own reports. It downloads Mojang artifacts, so it stays out of pull requests, and a failure does not hold back the development image. See [Checking a new Minecraft release](maintainers/hold.md#checking-a-new-minecraft-release).

## How the merge queue works

The queue tests your changes on top of the latest `main` and any changes ahead of yours. If a check fails there after your PR passed, open the failing run and check the merge group commit, which can include changes your PR build did not have.

Gateway squash-merges each PR, so the [PR title](../CONTRIBUTING.md#commits-and-pull-request-titles) becomes the commit title on `main`. Each commit on your branch still needs a [DCO sign-off](../CONTRIBUTING.md#dco-sign-off).

## Builds on main

Dev Release repeats the checks on `main`, which also fills the caches for later pull requests. It then publishes the development image and [the site](../site/README.md#publish). Pushes run one at a time, and a newer push replaces one that is still waiting.
