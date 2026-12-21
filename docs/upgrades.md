# Upgrade and roll back Gateway

Check the [changelog](../CHANGELOG.md), [release provenance](releases.md) and current cluster context first. These commands assume the Helm release `edge` in `qumine-system`. For a raw deployment, review the [manifest differences](manifests.md).

## Before changing the release

Record the current revision and save your overrides in a private directory. Review the file before reusing it. Keep the Service type, namespace restrictions, TLS and enabled listeners explicit. An old image override can prevent a binary upgrade.

```sh
kubectl config current-context
helm history edge -n qumine-system
helm get values edge -n qumine-system -o yaml > edge-values.yaml
```

Helm skips existing CRDs on upgrade. Review the shared MinecraftRoute schema with other owners first. Use the same chart version for both steps. With GitHub CLI, resolve the latest stable tag once. Confirm it matches the release you verified and keep the same shell open.

```sh
chart=oci://ghcr.io/qumine/charts/qumine-gateway
tag=$(gh release view -R qumine/gateway --json tagName --jq .tagName)
version=${tag#v}
helm show crds "$chart" --version "$version" > edge-crds.yaml
kubectl diff --server-side -f edge-crds.yaml
```

A diff exit code of 1 means changes. Investigate errors before proceeding. Apply only the reviewed changes. The upstream Gateway API CRDs have their own upgrade lifecycle.

## Roll out and check joins

Schedule downtime for Bedrock. Its single replica restarts under Recreate. For Java, review the [drain budget](helm.md#rolling-updates). Existing connections can end when the budget expires.

```sh
kubectl apply --server-side -f edge-crds.yaml
helm upgrade edge "$chart" -n qumine-system --version "$version" -f edge-values.yaml --wait
kubectl -n qumine-system rollout status deployment/edge-gateway
kubectl -n qumine-system describe gateway minecraft
kubectl -n games describe minecraftroute survival
```

Use your actual route name. Check current conditions, ready endpoints and [replica metrics](monitoring.md). Join each hostname and test voice or Bedrock gameplay if enabled. A successful list ping checks only discovery.

## Roll back

Confirm the previous revision supports the current schema and all routes in use. Revert incompatible settings through their owners first. Rolling back restarts Pods and may interrupt players. Replace the sample revision with the last known good one from Helm history.

```sh
revision=1
helm rollback edge "$revision" -n qumine-system --wait
```

Repeat the connection checks. Helm rollback leaves the shared CRD in place. Deleting a CRD destroys its objects across the cluster.
