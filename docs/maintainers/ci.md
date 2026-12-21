# CI administration

The tests share one runner. With a cold or partial cache, the full suite compiles common dependencies first. With an exact cache hit, all three suites start together. Each uses its own API server and etcd. A failed suite fails the job. Quality and race builds have separate Go caches. Integrity checks use a clean module directory before the quality cache is restored.

## Builds on main

When `GATEWAY_MERGE_QUEUE` is `true` and `main` is protected, CI skips the duplicate push checks. Changes to dependencies, the toolchain or build configuration still trigger a [cache refresh](../../.github/workflows/refresh.yml) so subsequent PRs can reuse the build outputs. Otherwise, CI runs on every push to `main`.
