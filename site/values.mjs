import { parse } from 'yaml';

// Keep only guidance here. The chart supplies every key, type and default.
const groups = {
  'Image and registry': {
    'image.repository': 'Image path without a tag. Change this and `image.tag` together for a custom build.',
    'image.tag': 'Empty selects the chart appVersion. Set `"latest"` with `Always` for `ghcr.io/qumine/gateway:latest` at startup. See [release selection](helm.md#choosing-a-release).',
    'image.pullPolicy': '`IfNotPresent`, `Always` or `Never`. Use `Always` for a moving tag.',
    imagePullSecrets: 'Existing Secrets in the release namespace, for example `[{name: ghcr-pull}]`. See [registry access](helm.md#registry-access).',
  },
  'Pods and termination': {
    replicaCount: 'Use two or more for rolling Java updates. Bedrock requires exactly one.',
    preStopSeconds: 'Positive whole seconds for load balancer withdrawal. See [grace periods](helm.md#rolling-updates).',
    extraArgs: 'List of [Gateway flags](flags.md), for example `["--shutdown-timeout=1m30s"]`. Use whole h, m or s units for this timeout.',
    podAnnotations: 'String map for Pod metadata, for example `{prometheus.io/scrape: "true"}`. See [discovery](monitoring.md#discovery).',
    'resources.requests.cpu': 'Requested CPU per Pod. For example, `250m` requests a quarter core.',
    'resources.requests.memory': 'Requested memory per Pod. Size for typical concurrent sessions.',
    'resources.limits.memory': 'Memory ceiling per Pod. Allow room for peaks during joins and transfers.',
  },
  'Gateway and Service': {
    'gateway.name': 'Gateway in the release namespace. Match this in each route parent.',
    'gateway.className': 'Cluster-wide GatewayClass with controller `gateway.qumine.io/minecraft`.',
    'gateway.createClass': 'Set to `false` to use a class managed separately.',
    'gateway.javaEnabled': 'Expose Java on TCP. Disable for a [Bedrock-only release](helm.md#separate-java-and-bedrock-releases). Simple Voice Chat requires Java.',
    'gateway.javaPort': 'Public TCP listener and Service port. Choose an unprivileged port through 65535 distinct from probes, metrics and any other listener.',
    'gateway.allowedNamespaces.from': 'Gateway API defaults to `Same`. The chart allows `All`. Use `Selector` with `gateway.allowedNamespaces.selector` for [shared clusters](helm.md#public-access). `None` blocks attachment where supported by your API.',
    'service.type': '`LoadBalancer` may provision a public address. Use `ClusterIP` for [local tests](quickstart.md) or `NodePort` for node access.',
    'service.annotations': 'Provider-specific string map on the game Service, for example `{example.org/network: "private"}`. Replace with a key your provider supports.',
  },
  'Player protocols': {
    'voiceChat.enabled': 'Add the UDP listener and Service port. Requires a [private backend bridge](voice.md).',
    'voiceChat.port': 'Distinct UDP port from 1024 to 65535. Match the advertised voice address.',
    'bedrock.enabled': 'Expose TCP and UDP and switch to Recreate. See [Bedrock setup](helm.md#bedrock-and-upgrades).',
    'bedrock.port': 'Shared TCP and UDP listener and Service port. Choose 1024 through 65535, distinct from Java, voice, metrics and probes.',
    'bedrock.advertisePort': 'Public UDP port in SDP answers. Zero uses the listener port. Configure external forwarding separately.',
    'bedrock.advertiseAddresses': 'Required for Bedrock. Supply up to 16 unique numeric unicast IPs without zones, for example `["192.0.2.10"]`. Replace with reachable addresses.',
    'bedrock.joinWaitTimeout': 'Maximum [join wait](bedrock.md#wait-for-startup) requested by a route after wake. Zero disables waiting. Maximum 30s.',
    'bedrock.wakePolicy': '`OnJoin` wakes on POST, `OnDiscovery` also on GET, `Disabled` on neither. Requires route opt-in.',
    'bedrock.tlsSecretName': 'Empty uses HTTP. For HTTPS, name a TLS Secret in the release namespace covering all Bedrock hostnames.',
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
    'Search for a key with site search or Find in page. Use nested keys in a values file or dotted paths with Helm. [Download values.yaml](/downloads/values.yaml)',
    '', 'For example, the following override keeps the game Service internal and extends the drain window.',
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
