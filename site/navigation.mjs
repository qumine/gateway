import { docSlug } from './url.mjs';

// The first page in each section is also the tab destination.
export const sections = [
  { label: 'Guides', items: ['quickstart', 'helm', 'routing', 'hold', 'bedrock', 'voice'] },
  { label: 'Operations', items: ['monitoring', 'troubleshooting', 'upgrades'] },
  { label: 'Reference', items: ['reference', 'values', 'routes', 'status', 'connections', 'flags', 'manifests'] },
  { label: 'Project', items: ['changelog', 'releases', 'security', 'contributing', 'ci'] },
].map(({ label, items }) => ({ label, items: items.map(docSlug) }));
