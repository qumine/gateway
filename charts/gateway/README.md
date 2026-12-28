# QuMine Gateway Helm chart

Route Java and Bedrock players to Minecraft Services on Kubernetes 1.35+. Install the upstream Gateway API CRDs for GatewayClass and Gateway first.

By default, the chart creates a GatewayClass and Gateway, accepts routes from all namespaces and requests a LoadBalancer. Use `service.type=ClusterIP` for an internal test.

Inspect the latest stable chart with `helm show chart oci://ghcr.io/qumine/charts/qumine-gateway`. By default, the chart installs the matching image. See [Choosing a release](https://gateway.qumine.io/docs/helm/#choosing-a-release) for other image tags.

- [Install Gateway and connect a server](https://gateway.qumine.io/docs/)
- [Configure public access, Bedrock and registry credentials](https://gateway.qumine.io/docs/helm/)
- [Look up Helm values](https://gateway.qumine.io/docs/values/) or read [values.yaml](values.yaml)
