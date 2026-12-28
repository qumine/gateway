// Keep the Markdown readable on GitHub. Only these sources ship to Pages.
import { readFile } from 'node:fs/promises';
import { posix as path } from 'node:path';
import { valuesGuide } from './values.mjs';
import { docSlug } from './url.mjs';

const repo = 'https://github.com/qumine/gateway';
const pages = {
  'docs/quickstart.md': ['quickstart', 'Quickstart', 'Install QuMine Gateway with Helm and join a Java world over a local port forward.'],
  'docs/helm.md': ['helm', 'Helm installation', 'Publish Gateway with Helm, restrict namespaces, tune rollouts and enable Bedrock, voice or PROXY v2.'],
  'docs/routing.md': ['routing', 'Route multiple servers', 'Give two Java worlds their own hostnames on one load balancer.'],
  'docs/hold.md': ['hold', 'Java wake and transfer', 'Keep Java players on the loading screen while a sleeping world starts, then reconnect them.'],
  'docs/bedrock.md': ['bedrock', 'Bedrock and cross-play', 'Route Bedrock players by hostname to a native server or a Java world with Geyser.'],
  'docs/voice.md': ['voice', 'Simple Voice Chat', 'Share one public UDP port for Simple Voice Chat across Java worlds.'],
  'docs/monitoring.md': ['monitoring', 'Logs and metrics', 'Scrape Gateway Pods with Prometheus or VictoriaMetrics, look up metrics and read logs.'],
  'docs/troubleshooting.md': ['troubleshooting', 'Troubleshooting', 'Find out why a player cannot join: address, listener, route status or backend.'],
  'docs/upgrades.md': ['upgrades', 'Upgrades and rollback', 'Update the CRD, roll out a new Gateway release, check joins and roll back.'],
  'docs/reference.md': ['reference', 'Gateway reference', 'Look up chart settings, route fields and connection limits, or check how Gateway routes a hostname.'],
  'docs/routes.md': ['routes', 'MinecraftRoute and listeners', 'Look up route fields, listener protocols, hostname precedence and backend selection.'],
  'docs/status.md': ['status', 'Status and drain', 'Read route conditions, drain a route safely and use wake and activity counters.'],
  'docs/connections.md': ['connections', 'Connections and limits', 'Look up Java, Bedrock and voice connection behavior, timeouts and capacity limits.'],
  'docs/flags.md': ['flags', 'Gateway flags', 'Look up command-line flags for timeouts, limits, leases, logging and Bedrock.'],
  'docs/manifests.md': ['manifests', 'Kubernetes manifests', 'Deploy Gateway from the release manifests instead of Helm.'],
  'charts/gateway/values.yaml': ['values', 'Helm values', 'Look up QuMine Gateway chart settings with their types, defaults and options.'],
  'CHANGELOG.md': ['changelog', 'Changelog', 'See what changed in each QuMine Gateway release and how to upgrade.'],
  'CONTRIBUTING.md': ['contributing', 'Contributing', 'Set up a checkout, run local tests and prepare a signed-off Gateway contribution.'],
  'docs/ci.md': ['ci', 'CI and merge queue', 'See what each required pull request check covers and how the merge queue works.'],
  'docs/releases.md': ['releases', 'Verify a release', 'Verify checksums and provenance of a Gateway release and install the diagnostics CLI.'],
  'SECURITY.md': ['security', 'Report a security issue', 'Report a QuMine Gateway vulnerability privately.'],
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
