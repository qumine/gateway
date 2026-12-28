import { parse } from 'yaml';

// Keep only guidance here. The chart supplies every key, type and default.
const groups = {
  'Image and registry': {
    'image.repository': 'Image path without a tag. For a custom build, change `image.tag` too.',
    'image.tag': 'Empty uses the chart appVersion. For `latest`, also set `image.pullPolicy` to `Always`. See [Choosing a release](helm.md#choosing-a-release).',
    'image.pullPolicy': '`IfNotPresent`, `Always` or `Never`. Use `Always` for a moving tag.',
    imagePullSecrets: 'Existing Secrets in the release namespace, for example `[{name: ghcr-pull}]`. See [registry access](helm.md#registry-access).',
  },
  'Pods and termination': {
    replicaCount: 'Use two or more for rolling Java updates. Bedrock requires exactly one.',
    preStopSeconds: 'Whole seconds to wait for the load balancer before shutdown starts. Must be positive. See [grace periods](helm.md#rolling-updates).',
    extraArgs: 'List of [Gateway flags](flags.md), for example `["--shutdown-timeout=1m30s"]`. Use whole h, m or s units for this timeout.',
    podAnnotations: 'String map for Pod metadata, for example `{prometheus.io/scrape: "true"}`. See [discovery](monitoring.md#discovery).',
    'resources.requests.cpu': 'Requested CPU per Pod. `250m` is a quarter core.',
    'resources.requests.memory': 'Requested memory per Pod. Size it for typical concurrent sessions.',
    'resources.limits.memory': 'Memory limit per Pod. Leave room for peaks during joins and transfers.',
  },
  'Gateway and Service': {
    'gateway.name': 'Name of the Gateway in the release namespace. Routes name it in `parentRefs`.',
    'gateway.className': 'Cluster-wide GatewayClass with controller `gateway.qumine.io/minecraft`.',
    'gateway.createClass': 'Set to `false` if the class is managed separately.',
    'gateway.javaEnabled': 'Expose Java on TCP. Disable for a [Bedrock-only release](helm.md#separate-java-and-bedrock-releases). Simple Voice Chat requires Java.',
    'gateway.javaPort': 'Public TCP listener and Service port. Choose 1024 through 65535, distinct from probes, metrics and any other listener.',
    'gateway.allowedNamespaces.from': 'Namespaces whose routes may attach: `All`, `Same` or `Selector`. On [shared clusters](helm.md#public-access), use `Selector` with `gateway.allowedNamespaces.selector`.',
    'service.type': '`LoadBalancer` may provision a public address. Use `ClusterIP` for [local tests](quickstart.md) or `NodePort` for node access.',
    'service.annotations': 'String map for the game Service, for example `{example.org/network: "private"}`. Use the keys your provider supports.',
  },
  'Player protocols': {
    'voiceChat.enabled': 'Add the UDP listener and Service port. Requires a [private backend bridge](voice.md).',
    'voiceChat.port': 'Distinct UDP port from 1024 to 65535. Match the advertised voice address.',
    'bedrock.enabled': 'Expose Bedrock on TCP and UDP and switch the Deployment to Recreate. See [Bedrock setup](helm.md#bedrock-and-upgrades).',
    'bedrock.port': 'Shared TCP and UDP listener and Service port. Choose 1024 through 65535, distinct from Java, voice, metrics and probes.',
    'bedrock.advertisePort': 'Public UDP port in SDP answers, if an external router forwards a different one. Zero uses the listener port.',
    'bedrock.advertiseAddresses': 'Required for Bedrock. Up to 16 unique unicast IPs without zones that players can reach, for example `["192.0.2.10"]`.',
    'bedrock.joinWaitTimeout': 'Longest [join wait](bedrock.md#wait-for-startup) a route can request. Zero disables waiting. Maximum 30s.',
    'bedrock.wakePolicy': '`OnJoin` requests a wake on a join, `OnDiscovery` also on a list refresh, `Disabled` on neither. The route must set `wakeOnJoin`.',
    'bedrock.tlsSecretName': 'TLS Secret in the release namespace covering all Bedrock hostnames. Empty uses HTTP.',
  },
};

function collect(object, defaults, prefix = '') {
  for (const [key, value] of Object.entries(object)) {
    const name = prefix + key;
    if (value && typeof value === 'object' && !Array.isArray(value) && Object.keys(value).length) {
      collect(value, defaults, name + '.');
    } else {
      defaults.set(name, value);
    }
  }
}

export function valuesGuide(yaml) {
  const defaults = new Map();
  collect(parse(yaml), defaults);
  const lines = [
    'Nest these keys in a values file, or use the dotted paths with `--set`. [Download values.yaml](/downloads/values.yaml)',
    '', 'This example keeps the game Service internal and extends the drain.',
    '', '```yaml', 'service:', '  type: ClusterIP', 'extraArgs: ["--shutdown-timeout=60s"]', '```',
  ];
  for (const [heading, entries] of Object.entries(groups)) {
    lines.push('', '## ' + heading, '', '| Key and type | Default and usage |', '| --- | --- |');
    for (const [name, help] of Object.entries(entries)) {
      const value = defaults.get(name);
      if (!defaults.delete(name)) throw new Error('Stale or duplicate Helm value: ' + name);
      const type = Array.isArray(value) ? 'list' : Number.isInteger(value) ? 'integer' : typeof value;
      lines.push(`| \`${name}\` (${type}) | \`${JSON.stringify(value)}\` — ${help} |`);
    }
  }
  if (defaults.size) throw new Error('Undocumented Helm values: ' + [...defaults.keys()]);
  return lines.join('\n');
}
