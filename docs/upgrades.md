# Upgrade and roll back Gateway

Read the [changelog](../CHANGELOG.md) and [verify the release](releases.md#verify-a-release) first. These commands assume the Helm release `edge` in `qumine-system`. If you deployed from manifests, see [Kubernetes manifests](manifests.md).

## Before changing the release

Check the cluster context, note the current revision and save your overrides in a private directory. Review the file before reusing it. Keep the Service type, namespace restrictions, TLS and enabled listeners explicit. An old image override can keep the old binary running.

```sh
kubectl config current-context
helm history edge -n qumine-system
helm get values edge -n qumine-system -o yaml > edge-values.yaml
```

Helm skips existing CRDs on upgrade, so you apply the MinecraftRoute CRD yourself. Review schema changes with others who use it. These commands resolve the latest stable tag once with GitHub CLI so both steps use the same chart version. Confirm it matches the release you verified and keep the shell open.

```sh
chart=oci://ghcr.io/qumine/charts/qumine-gateway
tag=$(gh release view -R qumine/gateway --json tagName --jq .tagName)
version=${tag#v}
helm show crds "$chart" --version "$version" > edge-crds.yaml
kubectl diff --server-side -f edge-crds.yaml
```

Exit code 1 from `kubectl diff` means there are changes. Investigate any errors before you continue, and apply only changes you reviewed. The upstream Gateway API CRDs are upgraded separately.

## Roll out and check joins

Schedule downtime for Bedrock, because its single replica restarts. For Java, review the [drain budget](helm.md#rolling-updates). Connections still open when it expires are closed.

```sh
kubectl apply --server-side -f edge-crds.yaml
helm upgrade edge "$chart" -n qumine-system --version "$version" -f edge-values.yaml --wait
kubectl -n qumine-system rollout status deployment/edge-gateway
kubectl -n qumine-system describe gateway minecraft
kubectl -n games describe minecraftroute survival
```

Use your own route name. Check conditions, ready endpoints and [replica metrics](monitoring.md). Then join each hostname and test voice or Bedrock gameplay if enabled. A server-list ping does not prove players can join.

## Roll back

Confirm the previous revision supports the current schema and all routes in use. Have route owners revert incompatible settings first. Rolling back restarts Pods and may interrupt players. Set `revision` to the last good one from Helm history.

```sh
revision=1
helm rollback edge "$revision" -n qumine-system --wait
```

Repeat the connection checks. Helm leaves the shared CRD in place. Never delete it to roll back: that deletes every MinecraftRoute in the cluster.
