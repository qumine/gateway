// Keep the Markdown readable on GitHub. Only these sources ship to Pages.
import { copyFile, mkdir, readFile, writeFile } from 'node:fs/promises';
import { posix as path } from 'node:path';
import { docSlug } from './url.mjs';

const repo = 'https://github.com/qumine/gateway';
const pages = {
  'README.md': ['quickstart', 'Quickstart'],
  'charts/gateway/README.md': ['helm', 'Helm installation'],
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

const assets = [
  'charts/gateway/values.yaml',
  'config/samples/shared-values.yaml',
  'config/samples/monitoring-policy.yaml',
  'docs/assets/logo.png',
  'docs/images/hold-timeout.jpg',
  'docs/images/hold-transferred.jpg',
  'docs/images/hold-waiting.jpg',
];
const target = 'src/content/docs';
await mkdir(target, { recursive: true });
for (const source of assets) {
  const dir = source.startsWith('docs/') ? 'images' : 'downloads';
  await mkdir('public/' + dir, { recursive: true });
  await copyFile('../' + source, 'public/' + dir + '/' + path.basename(source));
}

function link(source, href) {
  if (href === repo + '#quickstart') return '/docs/';
  if (/^(?:https?:|mailto:|#)/.test(href)) return href;
  const [file, fragment] = href.split('#');
  const name = path.normalize(path.join(path.dirname(source), file));
  const hash = fragment && fragment !== 'quickstart' ? '#' + fragment : '';
  if (pages[name]) return '/' + docSlug(pages[name][0]) + '/' + hash;
  if (assets.includes(name)) {
    return (name.startsWith('docs/') ? '/images/' : '/downloads/') + path.basename(name);
  }
  return repo + '/blob/main/' + name + hash;
}

for (const [source, [slug, title]] of Object.entries(pages)) {
  let text = await readFile('../' + source, 'utf8');
  if (slug === 'quickstart') {
    // Omit the GitHub-only header, badges and logo.
    const start = text.indexOf('## Quickstart\n');
    if (start < 0) throw new Error('Missing README quickstart');
    text = text.slice(start + '## Quickstart\n'.length);
  } else if (slug === 'values') {
    text = 'These defaults ship with the chart. [Download values.yaml](/downloads/values.yaml)\n\n```yaml\n' +
      text.trimEnd() + '\n```\n';
  } else {
    text = text.replace(/^# [^\n]+\n/, '');
  }
  if (slug !== 'values') {
    text = text.replace(/\]\(([^)\s]+)\)/g, (_, href) => '](' + link(source, href) + ')');
  }
  // Expressive Code has no PromQL grammar. Keep query examples copyable.
  text = text.replace(/^```promql$/gm, '```text');
  const frontmatter = ['---', 'title: ' + title, 'slug: ' + docSlug(slug),
    'editUrl: ' + repo + '/edit/main/' + source, '---'];
  await writeFile(target + '/' + slug + '.md', frontmatter.join('\n') + '\n\n' + text.trim() + '\n');
}
