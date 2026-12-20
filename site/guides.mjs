// Keep the Markdown readable on GitHub. Only these sources ship to Pages.
import { readFile } from 'node:fs/promises';
import { posix as path } from 'node:path';
import { docSlug } from './url.mjs';

const repo = 'https://github.com/qumine/gateway';
const pages = {
  'docs/quickstart.md': ['quickstart', 'Quickstart'],
  'docs/helm.md': ['helm', 'Helm installation'],
  'docs/routing.md': ['routing', 'Route multiple servers'],
  'docs/hold.md': ['hold', 'Java wake and transfer'],
  'docs/bedrock.md': ['bedrock', 'Bedrock and cross-play'],
  'docs/voice.md': ['voice', 'Simple Voice Chat'],
  'docs/monitoring.md': ['monitoring', 'Logs and metrics'],
  'docs/troubleshooting.md': ['troubleshooting', 'Troubleshooting'],
  'docs/reference.md': ['reference', 'Gateway reference'],
  'charts/gateway/values.yaml': ['values', 'Helm values'],
  'CHANGELOG.md': ['changelog', 'Changelog'],
  'CONTRIBUTING.md': ['contributing', 'Contributing'],
  'docs/ci.md': ['ci', 'CI and merge queue'],
  'docs/releases.md': ['releases', 'Releases'],
  'SECURITY.md': ['security', 'Report a security issue'],
};

export const assets = [
  'charts/gateway/values.yaml',
  'config/samples/shared-values.yaml',
  'config/samples/monitoring-policy.yaml',
  'docs/assets/logo.png',
  'docs/assets/portal-icon.png',
  'docs/images/hold-timeout.jpg',
  'docs/images/hold-transferred.jpg',
  'docs/images/hold-waiting.jpg',
];

function link(source, href) {
  if (/^(?:https?:|mailto:|#)/.test(href)) return href;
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
  for (const [source, [slug, label]] of Object.entries(pages)) {
    const filePath = '../' + source;
    const fileURL = new URL(filePath, config.root);
    const id = docSlug(slug);
    const text = await readFile(fileURL, 'utf8');
    const title = slug === 'values' ? label : text.match(/^# (.+)/)?.[1];
    if (!title) throw new Error('Missing top-level heading in ' + source);
    const body = slug === 'values'
      ? 'These defaults ship with the chart. [Download values.yaml](/downloads/values.yaml)\n\n```yaml\n' +
        text.trimEnd() + '\n```\n'
      : text.replace(/^# [^\n]+\n/, '')
        .replace(/\]\(([^)\s]+)\)/g, (_, href) => '](' + link(source, href) + ')')
        .replace(/^```promql$/gm, '```text'); // Expressive Code has no PromQL grammar.
    const data = await parseData({
      id,
      filePath,
      data: { title, editUrl: repo + '/edit/main/' + source, sidebar: { label } },
    });
    const rendered = await renderMarkdown(body, { fileURL });
    store.set({ id, body, data, rendered, filePath });
  }
}
