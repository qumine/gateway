# QuMine Gateway Helm chart

Route Java and Bedrock players to Minecraft Services on Kubernetes 1.35+. Install the upstream Gateway API CRDs for GatewayClass and Gateway first. The chart creates both resources by default, permits routes from all namespaces and requests a LoadBalancer. Use `service.type=ClusterIP` for an internal test.

Inspect the latest stable chart with `helm show chart oci://ghcr.io/qumine/charts/qumine-gateway`. Helm uses the matching image by default. To follow `ghcr.io/qumine/gateway:latest` on container startup, see [image selection](https://gateway.qumine.io/docs/helm/#choosing-a-release).

- [Install Gateway and connect a server](https://gateway.qumine.io/docs/)
- [Configure public access, upgrades and registry credentials](https://gateway.qumine.io/docs/helm/)
- [Search Helm values](https://gateway.qumine.io/docs/values/) or inspect the packaged [values.yaml](values.yaml).
