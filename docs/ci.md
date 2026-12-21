# Gateway CI and merge queue

Pull requests and merge groups run the same two required CI checks with read-only tokens. To reproduce a failure locally, see [Running checks](../CONTRIBUTING.md#running-checks).

| Check | Coverage |
| --- | --- |
| `quality / Quality and integrity` | Action pins, clean module verification, workflow lint, Go lint, tidy, generated files, vet, build, chart, bundle and release configuration |
| `Kubernetes race tests` | Full race suite with Kubernetes 1.36 plus the API server tests on 1.35 and 1.37 |

[Minecraft compatibility](../.github/workflows/minecraft.yml) checks upstream reports on relevant main pushes, weekly and on manual request. It downloads Mojang artifacts and stays outside the required checks. For a failing compatibility check, see the [protocol checks](maintainers/hold.md#checking-a-new-minecraft-release).

The [documentation workflow](../.github/workflows/pages.yml) builds the site and checks links when a pull request changes a documentation source. It [publishes the site](../site/README.md#publish) from `main` independently of Gateway releases.

## How the merge queue works

The queue tests your changes against the latest `main` and any changes ahead of yours. If a queued check fails after your PR passed, open the failing workflow run and check the merge group commit. It can include changes that were absent from your PR build.

Gateway squash-merges each PR, so the [PR title](../CONTRIBUTING.md#commits-and-pull-request-titles) becomes the commit title on `main`. Each commit on your branch still needs a [DCO sign-off](../CONTRIBUTING.md#dco-sign-off).

## Builds on main

Check the merge group run for the revision that passed the queue. A protected branch can skip duplicate push checks. The documentation and development image workflows run separately.
