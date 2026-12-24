# CI administration

The tests share one runner. With a cold or partial cache, the full suite compiles common dependencies first. With an exact cache hit, all three suites start together. Each uses its own API server and etcd. A failed suite fails the job. `Lint`, `Test` and `Build` have separate Go caches. Integrity checks use a clean module directory before the lint cache is restored.

## Builds on main

[Dev Release](../../.github/workflows/dev-release.yml) runs the [pull request checks](../ci.md#required-checks) on every push to `main`. This also fills the caches that later pull requests restore.
