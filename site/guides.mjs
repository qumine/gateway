// Keep the Markdown readable on GitHub. Only these sources ship to Pages.
import { readFile } from 'node:fs/promises';
import { posix as path } from 'node:path';
import { valuesGuide } from './values.mjs';
import { docSlug } from './url.mjs';

const repo = 'https://github.com/qumine/gateway';
const pages = {
  'docs/quickstart.md': ['quickstart', 'Quickstart', 'Install QuMine Gateway with Helm and join a Java world over a local port forward.'],
  'docs/helm.md': ['helm', 'Helm installation', 'Control which namespaces can publish servers, configure DNS and expose game ports safely.'],
  'docs/routing.md': ['routing', 'Route multiple servers', 'Give two Java worlds distinct hostnames on a single load balancer.'],
  'docs/hold.md': ['hold', 'Java wake and transfer', 'Configure wake requests, hold timeouts and automatic reconnects for sleeping Java worlds.'],
  'docs/bedrock.md': ['bedrock', 'Bedrock and cross-play', 'Route NetherNet joins to a native Bedrock server or a Java world with Geyser.'],
  'docs/voice.md': ['voice', 'Simple Voice Chat', 'Connect a private voice bridge and share a public UDP listener across Java servers.'],
  'docs/monitoring.md': ['monitoring', 'Logs and metrics', 'Scrape Gateway Pods with Prometheus or VictoriaMetrics and diagnose joins by replica.'],
  'docs/troubleshooting.md': ['troubleshooting', 'Troubleshooting', 'Trace a failed join from the player address to listener, route status and backend readiness.'],
  'docs/upgrades.md': ['upgrades', 'Upgrades and rollback', 'Update CRDs, budget drain time and check player connections during a Gateway rollout.'],
  'docs/reference.md': ['reference', 'Gateway reference', 'Find chart settings, MinecraftRoute fields, client limits, conditions and deployment options.'],
  'docs/routes.md': ['routes', 'MinecraftRoute and listeners', 'Look up listener protocols, attachment rules, hostname precedence and Service ports.'],
  'docs/status.md': ['status', 'Status and drain', 'Interpret Gateway and route conditions, generation acknowledgements, wake and activity counters.'],
  'docs/connections.md': ['connections', 'Connections and limits', 'Check Java, Bedrock and voice connection behavior, timeouts and capacity limits.'],
  'docs/flags.md': ['flags', 'Gateway flags', 'Configure Gateway timeouts, replica leases, logging, probes and Bedrock signaling.'],
  'docs/manifests.md': ['manifests', 'Kubernetes manifests', 'Compare the release bundles with Helm and configure listeners for a manifest deployment.'],
  'charts/gateway/values.yaml': ['values', 'Helm values', 'Search QuMine Gateway chart settings by key, type, default and supported options.'],
  'CHANGELOG.md': ['changelog', 'Changelog', 'Review QuMine Gateway releases, compatibility changes and migration steps.'],
  'CONTRIBUTING.md': ['contributing', 'Contributing', 'Set up a checkout, run local tests and prepare a signed-off Gateway contribution.'],
  'docs/ci.md': ['ci', 'CI and merge queue', 'Understand required Gateway pull request checks and investigate merge queue failures.'],
  'docs/releases.md': ['releases', 'Verify a release', 'Verify checksums and provenance for Gateway images, Helm charts and Kubernetes manifests.'],
  'SECURITY.md': ['security', 'Report a security issue', 'Report sensitive QuMine Gateway issues privately and coordinate a fix.'],
};

export const assets = [
  'charts/gateway/values.yaml',
  'config/samples/shared-values.yaml',
  'config/samples/monitoring-policy.yaml',
  'docs/assets/logo.png',
  'docs/assets/portal-icon.png',
];

function link(source, href) {
  if (/^(?:https?:|mailto:|#|\/)/.test(href)) return href;
  const [file, fragment] = href.split('#');
  const name = path.normalize(path.join(path.dirname(source), file));
  const hash = fragment ? '#' + fragment : '';
  if (pages[name]) return '/' + docSlug(pages[name][0]) + '/' + hash;
  if (assets.includes(name)) {
    return (name.startsWith('docs/') ? '/images/' : '/downloads/') + path.basename(name);
  }
  return repo + '/blob/main/' + name + hash;
}

// Keep links relative on GitHub and resolve them for Pages only at render time.
export async function loadGuides({ config, parseData, renderMarkdown, store }) {
  for (const [source, [slug, label, description]] of Object.entries(pages)) {
    const filePath = '../' + source;
    const fileURL = new URL(filePath, config.root);
    const id = docSlug(slug);
    const text = await readFile(fileURL, 'utf8');
    const title = slug === 'values' ? label : text.match(/^# (.+)/)?.[1];
    if (!title) throw new Error('Missing top-level heading in ' + source);
    // Generated help uses the same relative links as the Markdown guides.
    const linkBase = slug === 'values' ? 'docs/values.md' : source;
    const body = (slug === 'values' ? valuesGuide(text) : text.replace(/^# [^\n]+\n/, ''))
      .replace(/\]\(([^)\s]+)\)/g, (_, href) => '](' + link(linkBase, href) + ')')
      .replace(/^```promql$/gm, '```text'); // Expressive Code has no PromQL grammar.
    const data = await parseData({
      id,
      filePath,
      data: { title, description, editUrl: repo + '/edit/main/' + source, sidebar: { label } },
    });
    const rendered = await renderMarkdown(body, { fileURL });
    store.set({ id, body, data, rendered, filePath });
  }
}
